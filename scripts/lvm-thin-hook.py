#!/usr/bin/python3
"""Controller adapter for isolated V2V on one Proxmox LVM-thin pool."""

import argparse
from datetime import datetime, timedelta
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import struct
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

CONFIG = Path(__file__).with_suffix(".json")
PRECOPY = {"preflight", "capture", "transfer", "apply", "verify"}
REHEARSAL = {"prepare_rehearsal", "rehearse_delta", "boot_rehearsal", "stop_rehearsal"}
CUTOVER = {"check_cutover", "capture_final", "transfer_final", "apply_final", "verify_final", "boot_target"}
ROLLBACK = {"isolate_target"}
LOCK_DIRECTORY = Path("/run/lock")
IO_SIZE = 1024 * 1024


def require(condition, message):
    if not condition:
        raise ValueError(message)


def run(*args, timeout=60):
    return subprocess.check_output(args, text=True, timeout=timeout).strip()


def pve_get(path, *options):
    return json.loads(run("/usr/bin/pvesh", "get", path, *options, "--output-format", "json"))


def identifier(value):
    require(isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9_-]{1,60}", value), "invalid identifier")
    return value


def manifest_digest(size, hashes):
    require(len(hashes) == (size + IO_SIZE - 1) // IO_SIZE, "invalid manifest size")
    root = hashlib.sha256(b"migrationagent-lvm-thin-manifest-v1\0" + struct.pack(">QQ", size, IO_SIZE))
    for value in hashes:
        require(re.fullmatch(r"[a-f0-9]{64}", value), "invalid block digest")
        root.update(bytes.fromhex(value))
    return root.hexdigest()


def block_manifest(device, size):
    hashes = []
    with open(device, "rb") as stream:
        for index in range(0, size, IO_SIZE):
            count = min(IO_SIZE, size - index)
            block = stream.read(count)
            require(len(block) == count, "short baseline read")
            hashes.append(hashlib.sha256(block).hexdigest())
    return hashes


def validate_precopy_mft(agent, pool, baseline, current, size, hashes):
    block_count = (size + IO_SIZE - 1) // IO_SIZE
    require(len(baseline["blocks"]) == len(hashes) == block_count,
            "MFT validation requires complete disk manifests")
    actual = {index * IO_SIZE for index, (before, after) in enumerate(zip(baseline["blocks"], hashes))
              if before != after}
    result = {"mode": "validation", "generationSource": "full_scan", "actualBlocks": len(actual)}
    try:
        base_device = pool.device(baseline["volume"])
        current_device = pool.device(current)
        require(check_geometry(base_device, current_device) == size, "MFT device size changed")
        sector = int(run("/usr/sbin/blockdev", "--getss", str(current_device)))
        report = json.loads(run(str(agent), "mft-diff-offline", "-candidates-only", "-read-only-devices",
                                "-base", str(base_device), "-current", str(current_device),
                                "-sector-size", str(sector), timeout=120))
        offsets = report["candidateBlockOffsets"]
        require(report["provider"] == "ntfs-mft-offline"
                and type(report["diskBytes"]) is int and report["diskBytes"] == size
                and type(report["sectorSize"]) is int and report["sectorSize"] == sector and isinstance(offsets, list)
                and type(report["candidateBlockCount"]) is int
                and len(offsets) == report["candidateBlockCount"]
                and all(type(offset) is int and 0 <= offset < size and offset % IO_SIZE == 0
                        for offset in offsets), "invalid MFT validation report")
        candidates = set(offsets)
        require(len(candidates) == len(offsets), "duplicate MFT candidates")
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        return dict(result, status="unavailable")
    missed, extra = actual - candidates, candidates - actual
    return dict(result, status="mismatch" if missed or extra else "matched",
                candidateBlocks=len(candidates), missedBlocks=len(missed),
                falsePositiveBlocks=len(extra), missedOffsets=sorted(missed)[:64],
                falsePositiveOffsets=sorted(extra)[:64])


def verify_manifest(source, target, size, hashes, ranges):
    indices = set()
    for offset, length in ranges:
        indices.update(range(offset // IO_SIZE, (offset + length - 1) // IO_SIZE + 1))
    with open(source, "rb", buffering=0) as src, open(target, "rb", buffering=0) as dst:
        for index in sorted(indices):
            offset = index * IO_SIZE
            count = min(IO_SIZE, size - offset)
            data = os.pread(src.fileno(), count, offset)
            require(len(data) == count and data == os.pread(dst.fileno(), count, offset), "target block differs")
            hashes[index] = hashlib.sha256(data).hexdigest()
    return sum(min(IO_SIZE, size - index * IO_SIZE) for index in indices)


def publish(path, data):
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            json.dump(data, stream)
            stream.flush()
            os.fsync(stream.fileno())
            os.replace(temporary, path)
            descriptor = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(descriptor)
            finally:
                os.close(descriptor)
        finally:
            temporary.unlink(missing_ok=True)


class Pool:
    def __init__(self, storage, group, pool):
        self.storage = identifier(storage)
        self.group = identifier(group)
        self.pool = identifier(pool)
        query = pve_get(f"/storage/{storage}")
        require((query.get("type"), query.get("vgname"), query.get("thinpool")) ==
                ("lvmthin", group, pool), "Proxmox storage differs from configured pool")
        escaped = group.replace("-", "--") + "-" + pool.replace("-", "--")
        self.mapper = escaped + "-tpool"
        self.metadata = Path("/dev/mapper") / (escaped + "_tmeta")
        table = run("/usr/sbin/dmsetup", "table", self.mapper).split()
        require(len(table) >= 8 and table[2] == "thin-pool", "invalid thin pool")
        self.chunk = int(table[5]) * 512
        require(self.chunk > 0 and stat.S_ISBLK(self.metadata.stat().st_mode)
                and f"{os.major(self.metadata.stat().st_rdev)}:{os.minor(self.metadata.stat().st_rdev)}" == table[3],
                "unexpected thin metadata device")

    def lv(self, name):
        return f"{self.group}/{identifier(name)}"

    def info(self, name):
        data = json.loads(run("/usr/sbin/lvs", "--reportformat", "json", "-o",
                              "lv_name,lv_uuid,lv_attr,thin_id,pool_lv", self.group))
        for lv in data["report"][0]["lv"]:
            if lv["lv_name"] == name:
                require(lv["pool_lv"] == self.pool and str(lv["thin_id"]).isdigit(), "invalid thin volume")
                return {"name": name, "uuid": lv["lv_uuid"], "thin": str(lv["thin_id"]),
                        "readonly": lv["lv_attr"][1] == "r"}
        return None

    def device(self, volume):
        name = volume["name"]
        require(self.info(name) == volume, "thin volume identity changed")
        run("/usr/sbin/lvchange", "-ay", self.lv(name))
        device = Path("/dev") / self.lv(name)
        require(stat.S_ISBLK(device.stat().st_mode), "invalid thin block device")
        return device

    def clone(self, origin, name, readonly):
        require(self.info(name) is None, "volume already exists, reconcile before retry")
        require(self.info(origin["name"]) == origin, "snapshot origin changed")
        run("/usr/sbin/lvcreate", "--snapshot", "--name", name, "--addtag", "migration_controller",
            "--setactivationskip", "n", "--permission", "r" if readonly else "rw", self.lv(origin["name"]))
        volume = self.info(name)
        require(volume and volume["readonly"] == readonly, "new snapshot permissions differ")
        return volume

    def differences(self, source, target, size):
        require(source != target and self.info(source["name"]) == source
                and self.info(target["name"]) == target, "invalid mapping identities")
        status = run("/usr/sbin/dmsetup", "status", self.mapper).split()
        require(len(status) > 7 and status[6:8] == ["-", "rw"], "thin pool is unhealthy or metadata is reserved")
        run("/usr/sbin/dmsetup", "message", self.mapper, "0", "reserve_metadata_snap")
        try:
            xml = run("/usr/sbin/thin_delta", "-m", "--thin1", source["thin"],
                      "--thin2", target["thin"], str(self.metadata))
        finally:
            run("/usr/sbin/dmsetup", "message", self.mapper, "0", "release_metadata_snap")
        root = ET.fromstring(xml)
        require(root.tag == "superblock" and len(root) == 1
                and int(root.attrib["data_block_size"]) * 512 == self.chunk, "invalid thin map")
        diff = root[0]
        require(diff.tag == "diff" and diff.attrib == {"left": source["thin"], "right": target["thin"]},
                "thin map refers to other devices")
        ranges = []
        end = 0
        for item in diff:
            offset = int(item.attrib["begin"]) * self.chunk
            count = int(item.attrib["length"]) * self.chunk
            require(item.tag in {"same", "different", "left_only", "right_only"}
                    and end <= offset and count > 0 and offset + count <= size, "invalid thin map extent")
            end = offset + count
            if item.tag != "same":
                ranges.append((offset, count))
        return ranges


def vm(config, stopped=True):
    vmid = str(config["vmId"])
    require(re.fullmatch(r"[1-9][0-9]{2,8}", vmid), "invalid VM ID")
    values = {}
    for command in (("config", vmid, "--current", "1"), ("config", vmid)):
        lines = run("/usr/sbin/qm", *command).splitlines()
        view = dict(line.split(": ", 1) for line in lines if ": " in line)
        require(view.get("name") == config["name"] and view.get("onboot") == "0"
                and not any(re.fullmatch(r"net\d+", key) for key in view), "VM is not reserved and isolated")
        require(not values or values == view, "pending VM configuration changes")
        values = view
    if stopped:
        require(run("/usr/sbin/qm", "status", vmid) == "status: stopped", "VM must be stopped")
    return vmid, values


def binding(values):
    return values.get("scsi0", "").split(",", 1)[0]


def check_geometry(*devices):
    sizes = {int(run("/usr/sbin/blockdev", "--getsize64", str(device))) for device in devices}
    require(len(sizes) == 1 and min(sizes) > 0, "unequal disk geometry")
    return sizes.pop()


def use_ranges(source, target, ranges, write=False):
    with open(source, "rb", buffering=0) as src, open(target, "r+b" if write else "rb", buffering=0) as dst:
        for offset, length in ranges:
            for index in range(offset, offset + length, IO_SIZE):
                count = min(IO_SIZE, offset + length - index)
                data = os.pread(src.fileno(), count, index)
                require(len(data) == count, "short source read")
                if write:
                    require(os.pwrite(dst.fileno(), data, index) == count, "short target write")
                else:
                    require(data == os.pread(dst.fileno(), count, index), "target range differs")
        if write:
            os.fsync(dst.fileno())
    if write:
        run("/usr/sbin/blockdev", "--flushbufs", str(target))


def execute(config, operation):
    migration, phase, kind = operation["migration"], operation["phase"], operation["kind"]
    require(phase in {"precopy": PRECOPY, "rehearsal": REHEARSAL, "cutover": CUTOVER,
                      "rollback": ROLLBACK}.get(kind, set()),
            "unsupported thin adapter phase")
    require((migration["source"], migration["target"], migration["storage"]) ==
            (config["source"], config["target"], config["storage"])
            and not migration.get("proxmoxTarget") and not migration.get("productionOnTarget"),
            "migration differs from site configuration")
    source_vm, target_vm, rehearsal_vm = (config[key] for key in ("sourceVM", "targetVM", "rehearsalVM"))
    require(len({item["vmId"] for item in (source_vm, target_vm, rehearsal_vm)}) == 3, "VMs must be distinct")
    pool = Pool(config["storage"], config["volumeGroup"], config["thinPool"])
    directory = Path(config["stateDirectory"])
    require(directory.is_absolute() and directory.is_dir() and directory.stat().st_mode & 0o077 == 0,
            "state directory must be private")
    job = identifier(operation["jobId"])
    record = directory / (job + ".json")
    source_binding = pool.storage + ":" + identifier(config["sourceDisk"])

    def source(stopped):
        vmid, values = vm(source_vm, stopped)
        require(binding(values) == source_binding and config["sourceDisk"].startswith(f"vm-{vmid}-disk-"),
                "source disk binding changed")
        volume = pool.info(config["sourceDisk"])
        require(volume is not None, "source disk is absent")
        return volume

    def record_data():
        data = json.loads(record.read_text())
        require(data["migration"] == migration["id"] and data["kind"] == kind, "phase state belongs to another job")
        return data

    def verify_destination(item, data, stopped=True):
        vmid, values = vm(item, stopped)
        require(data["volume"]["name"] == f"vm-{vmid}-disk-{item['diskIndex']}"
                and binding(values) == pool.storage + ":" + data["volume"]["name"]
                and pool.info(data["volume"]["name"]) == data["volume"], "destination disk changed")
        return vmid

    def prepare(item, origin, data):
        if record.exists():
            existing = record_data()
            require(existing["origin"] == origin, "snapshot origin changed")
            verify_destination(item, existing)
            return
        vmid, values = vm(item)
        require(not any(re.fullmatch(r"(?:scsi|ide|sata|virtio|unused)\d+", key) for key in values),
                "destination already has a disk")
        volume = pool.clone(origin, f"vm-{vmid}-disk-{item['diskIndex']}", False)
        run("/usr/sbin/qm", "set", vmid, "--scsi0", pool.storage + ":" + volume["name"], "--boot", "order=scsi0")
        publish(record, {**data, "origin": origin, "volume": volume})
        verify_destination(item, record_data())

    with open(LOCK_DIRECTORY / (f"migration-{pool.mapper}.lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        common = {"migration": migration["id"], "kind": kind}
        if kind == "rollback":
            require(migration.get("sourceFenced") and not migration.get("productionOnTarget"),
                    "rollback requires fenced source and closed production")
            expected_volume = f"vm-{target_vm['vmId']}-disk-{target_vm['diskIndex']}"
            records = []
            for path in sorted(directory.glob("*.json")):
                if path.stem == job:
                    continue
                data = json.loads(path.read_text())
                if (isinstance(data, dict) and data.get("migration") == migration["id"]
                        and data.get("kind") == "cutover"
                        and (data.get("volume") or {}).get("name") == expected_volume):
                    records.append(data)
            require(len(records) == 1, "final cutover record missing or ambiguous")
            data = records[0]
            require(isinstance(data.get("size"), int) and data["size"] > 0 and data.get("blocks")
                    and data.get("manifest")
                    and manifest_digest(data["size"], data["blocks"]) == data["manifest"],
                    "final generation record mismatch")
            proof = data.get("proof")
            require(proof is not None and proof["readonly"] and pool.info(proof["name"]) == proof
                    and proof["name"] != data["volume"]["name"], "target proof missing or changed")
            source(True)
            vmid = verify_destination(target_vm, data, stopped=False)
            if run("/usr/sbin/qm", "status", vmid) == "status: running":
                run("/usr/sbin/qm", "shutdown", vmid, "--timeout", "90", "--forceStop", "0", timeout=110)
            require(run("/usr/sbin/qm", "status", vmid) == "status: stopped", "target did not stop")
            source(True)
            return {}
        if kind == "precopy":
            require(not migration.get("sourceFenced"), "precopy requires unfenced source")
            origin = source(False)
            mft_validation = config.get("mftValidation", False)
            require(type(mft_validation) is bool, "mftValidation must be a boolean")
            if phase == "preflight":
                if mft_validation:
                    agent = Path(config["agent"])
                    require(agent.is_absolute() and agent.is_file() and os.access(agent, os.X_OK),
                            "MFT validation agent must be executable")
                vm(target_vm)
                vm(rehearsal_vm)
                return {}
            if phase == "capture":
                if not record.exists():
                    publish(record, {**common, "origin": origin, "volume": pool.clone(origin, f"mthin-{job}", True)})
                return {}
            data = record_data()
            require(data["origin"] == origin and data["volume"]["readonly"], "invalid precopy origin")
            device = pool.device(data["volume"])
            if phase != "verify":
                return {}
            size = check_geometry(device)
            hashes = block_manifest(device, size)
            checksum = manifest_digest(size, hashes)
            verified = {**data, "manifest": checksum, "size": size, "blocks": hashes}
            metrics = {"diskManifestSha256": checksum, "bytesRead": size}
            previous = migration.get("generation")
            if mft_validation and previous is not None:
                baseline = json.loads((directory / (identifier(previous["jobId"]) + ".json")).read_text())
                require(not previous["final"] and baseline["migration"] == migration["id"]
                        and baseline["kind"] == "precopy" and baseline["origin"] == origin
                        and baseline["volume"]["readonly"] and baseline["volume"] != data["volume"]
                        and baseline["size"] == size
                        and manifest_digest(size, baseline["blocks"]) == baseline["manifest"]
                        and baseline["manifest"] == previous["metrics"]["diskManifestSha256"],
                        "MFT validation baseline differs from the verified generation")
                verified["mftValidation"] = validate_precopy_mft(
                    Path(config["agent"]), pool, baseline, data["volume"], size, hashes)
                metrics["mftValidation"] = {key: value for key, value in verified["mftValidation"].items()
                                            if key not in ("mode", "missedOffsets", "falsePositiveOffsets")}
            publish(record, verified)
            return metrics

        generation = migration["generation"]
        baseline = json.loads((directory / (identifier(generation["jobId"]) + ".json")).read_text())
        require(not generation["final"] and baseline["migration"] == migration["id"] and baseline["kind"] == "precopy"
                and baseline["manifest"] == generation["metrics"]["diskManifestSha256"]
                and pool.info(baseline["volume"]["name"]) == baseline["volume"], "verified baseline mismatch")
        if kind == "rehearsal":
            require(not migration.get("sourceFenced"), "rehearsal requires unfenced source")
            if phase == "prepare_rehearsal":
                prepare(rehearsal_vm, baseline["volume"], common)
                return {}
            data = record_data()
            vmid = verify_destination(rehearsal_vm, data, stopped=phase == "rehearse_delta")
            if phase == "rehearse_delta":
                size = check_geometry(pool.device(data["volume"]), pool.device(baseline["volume"]))
                require(not pool.differences(baseline["volume"], data["volume"], size), "rehearsal clone differs")
            elif phase == "boot_rehearsal":
                if run("/usr/sbin/qm", "status", vmid) == "status: stopped":
                    run("/usr/sbin/qm", "start", vmid, timeout=120)
            elif run("/usr/sbin/qm", "status", vmid) == "status: running":
                run("/usr/sbin/qm", "shutdown", vmid, "--timeout", "90", "--forceStop", "0", timeout=110)
            if phase == "stop_rehearsal":
                vm(rehearsal_vm)
            return {}

        if phase == "check_cutover":
            origin = source(False)
            require(not migration.get("sourceFenced") and origin == baseline["origin"], "source changed")
            estimate = int(migration["lastRehearsal"]["seconds"] * 1000) + 60_000
            if estimate > migration["budgetSeconds"] * 1000:
                return {"estimatedDowntimeMillis": estimate}
            if record.exists():
                data = record_data()
                require(data["generation"] == generation["jobId"], "candidate base changed")
                verify_destination(target_vm, data)
            else:
                # The original base can age during rehearsal. Refresh its
                # manifest while the source is still serving transactions.
                fresh = pool.clone(origin, f"mthin-ready-{job}", True)
                device = pool.device(fresh)
                size = check_geometry(device)
                require(baseline["size"] == size
                        and manifest_digest(size, baseline["blocks"]) == baseline["manifest"],
                        "baseline manifest does not match the verified generation")
                ranges = pool.differences(baseline["volume"], fresh, size)
                hashes = baseline["blocks"].copy()
                verify_manifest(device, device, size, hashes, ranges)
                prepare(target_vm, fresh, {**common, "generation": generation["jobId"], "baseSize": size,
                                           "baseManifest": manifest_digest(size, hashes), "baseBlocks": hashes})
            return {"estimatedDowntimeMillis": estimate}
        require(migration.get("sourceFenced") and source(True) == baseline["origin"], "source must be stopped and fenced")
        data = record_data()
        require(data["generation"] == generation["jobId"] and data["origin"]["readonly"]
                and pool.info(data["origin"]["name"]) == data["origin"], "candidate base changed")
        vmid = verify_destination(target_vm, data, stopped=phase != "boot_target")
        if phase == "boot_target":
            require(data.get("manifest") and data["manifest"] == operation["metrics"].get("diskManifestSha256"),
                    "missing whole-disk verification")
            if run("/usr/sbin/qm", "status", vmid) == "status: stopped":
                require(not data.get("bootRequested"), "boot already requested; reconcile before restarting")
                proof = data["proof"]
                require(proof["readonly"] and not pool.differences(proof, data["volume"], data["size"]),
                        "target changed after verification")
                publish(record, {**data, "bootRequested": True})
                run("/usr/sbin/qm", "start", vmid, timeout=120)
            require(run("/usr/sbin/qm", "status", vmid) == "status: running", "target did not start")
            return {}
        origin = baseline["origin"]
        source_device, target_device = pool.device(origin), pool.device(data["volume"])
        size = check_geometry(source_device, target_device)
        ranges = pool.differences(origin, data["volume"], size)
        changed = sum(length for _, length in ranges)
        if phase == "capture_final":
            return {"bytesChanged": changed}
        if phase == "transfer_final":
            return {}  # Both volumes are local. The apply phase copies the ranges.
        if phase == "apply_final":
            use_ranges(source_device, target_device, ranges, write=True)
            return {"bytesWritten": changed}
        require(data["baseSize"] == size and manifest_digest(size, data["baseBlocks"]) == data["baseManifest"],
                "refreshed manifest does not match the prepared generation")
        # A block outside both difference sets is identical to the immutable
        # baseline via shared mappings or common holes. Read both sides of
        # every other block and replace its digest in the verified manifest.
        changes_since_baseline = pool.differences(origin, data["origin"], size)
        hashes = data["baseBlocks"].copy()
        read = verify_manifest(source_device, target_device, size, hashes, ranges + changes_since_baseline)
        checksum = manifest_digest(size, hashes)
        require(source(True) == origin, "source changed during verification")
        verify_destination(target_vm, data)
        proof = data.get("proof")
        if proof is None:
            proof = pool.clone(data["volume"], f"mthin-final-{job}", True)
        require(proof["readonly"] and not pool.differences(proof, data["volume"], size),
                "verification snapshot differs from the target")
        publish(record, {**data, "manifest": checksum, "size": size, "blocks": hashes, "proof": proof})
        return {"diskManifestSha256": checksum, "bytesRead": 2 * read}


def elapsed_ms(start, end):
    if not start or not end:
        return None
    elapsed = datetime.fromisoformat(end) - datetime.fromisoformat(start)
    milliseconds = elapsed // timedelta(milliseconds=1)
    return milliseconds if milliseconds >= 0 else None


def migration_status(dashboard, job_id):
    job = next((row for row in dashboard["jobs"] if row["id"] == job_id), None)
    require(job is not None, "job absent du tableau de bord")
    migration = next((row for row in dashboard["migrations"] if row["id"] == job["migrationId"]), {})
    events = job.get("events") or []
    failure = next((event for event in events if event["action"] == "failed"), {})
    verification_start = None
    verified = None
    before_boot = None
    for event in events:
        action, step = event["action"], event["step"]
        if step == "verify_final" and action == "started":
            verification_start, verified = event["at"], None
        if step == "verify_final" and action == "verified":
            verified = {"at": event["at"], "durationMs": elapsed_ms(verification_start, event["at"])}
        if step == "boot_target" and action == "started":
            before_boot = bool(verified and elapsed_ms(verified["at"], event["at"]) is not None)
    if verified is not None:
        verified["beforeBoot"] = before_boot
    metrics = job.get("metrics") or {}
    source, target = job.get("sourceLastSuccess"), job.get("targetFirstSuccess")
    return {
        "jobId": job_id, "migrationId": job["migrationId"], "kind": job["kind"], "state": job["state"],
        "phase": next((event["step"] for event in reversed(events) if event["step"]), None),
        "source": migration.get("source"), "target": migration.get("target"),
        "storage": migration.get("storage"), "simulation": dashboard.get("simulation"),
        "downtimeMs": elapsed_ms(source, target), "verification": verified,
        "diskManifestSha256": metrics.get("diskManifestSha256"),
        "etwCbtEnabled": migration.get("etwCbtEnabled"),
        **({"mftValidation": metrics["mftValidation"]} if metrics.get("mftValidation") is not None else {}),
        "failure": {
            "phase": failure.get("step"),
            "code": failure.get("code") or job.get("failureCode"),
            "message": (failure.get("message") or job.get("failure") or "")[:240],
        } if failure or job.get("failure") or job.get("failureCode") else None,
    }


def lab_inventory(node, storage, vmids, snapshots):
    node, storage = identifier(node), identifier(storage)
    base = f"/nodes/{node}"
    status = pve_get(f"{base}/storage/{storage}/status")
    require(status.get("type") == "lvmthin" and status.get("active"), "stockage LVM-thin inactif ou absent")
    vms = {row["vmid"]: row for row in pve_get(f"{base}/qemu")}
    machines = []
    for vmid in dict.fromkeys(vmids):
        if vmid not in vms:
            machines.append({"vmId": vmid, "present": False})
            continue
        config = pve_get(f"{base}/qemu/{vmid}/config", "--current", "1")
        disks = {}
        for slot, setting in sorted(config.items()):
            if not re.fullmatch(r"(?:scsi|sata|virtio|ide|unused)\d+|efidisk0|tpmstate0", slot):
                continue
            volume, *options = setting.split(",")
            volume = volume.removeprefix("file=")
            if volume.startswith(storage + ":") and "media=cdrom" not in options:
                disks[slot] = volume
        machines.append({"vmId": vmid, "present": True, "name": vms[vmid].get("name"),
                         "state": vms[vmid]["status"], "disks": disks})
    proofs = []
    if snapshots:
        config = pve_get(f"/storage/{storage}")
        report = json.loads(run("/usr/sbin/lvs", "--reportformat", "json", "-o",
                                "lv_name,lv_uuid,lv_attr,pool_lv", identifier(config["vgname"])))
        volumes = {lv["lv_name"]: lv for lv in report["report"][0]["lv"]
                   if lv["pool_lv"] == config["thinpool"]}
        for name in dict.fromkeys(snapshots):
            identifier(name)
            lv = volumes.get(name)
            proof = {"name": name, "present": lv is not None}
            if lv:
                proof.update(uuid=lv["lv_uuid"], readOnly=lv["lv_attr"][1] == "r")
            proofs.append(proof)
    return {"node": node, "storage": storage, "freeBytes": status["avail"],
            "totalBytes": status["total"], "vms": machines, "snapshots": proofs}


def summary(arguments):
    parser = argparse.ArgumentParser(description="Résumés JSON en lecture seule du banc")
    commands = parser.add_subparsers(dest="command", required=True)
    status = commands.add_parser("migration-status")
    status.add_argument("dashboard", help="export JSON du tableau de bord, ou - pour stdin")
    status.add_argument("job_id")
    status.add_argument("--proof", action="append", default=[], help="chemin d'une preuve à référencer")
    inventory = commands.add_parser("lab-inventory")
    inventory.add_argument("--node", default=os.uname().nodename.split(".")[0])
    inventory.add_argument("--storage", default="F-SSD02")
    inventory.add_argument("--vm", type=int, action="append", default=[])
    inventory.add_argument("--snapshot", action="append", default=[])
    args = parser.parse_args(arguments)
    if args.command == "migration-status":
        if args.dashboard == "-":
            dashboard = json.load(sys.stdin)
        else:
            with open(args.dashboard, encoding="utf-8") as stream:
                dashboard = json.load(stream)
        result = migration_status(dashboard, args.job_id)
        result["proofs"] = args.proof
    else:
        require(all(100 <= vmid <= 999999999 for vmid in args.vm), "VMID invalide")
        result = lab_inventory(args.node, args.storage, args.vm, args.snapshot)
    print(json.dumps(result, ensure_ascii=False, separators=(",", ":"), allow_nan=False))
    return 0


def main():
    try:
        if len(sys.argv) > 1:
            return summary(sys.argv[1:])
        raw = sys.stdin.buffer.read(65537)
        require(len(raw) <= 65536, "operation too large")
        print(json.dumps(execute(json.loads(CONFIG.read_text()), json.loads(raw))))
        return 0
    except (OSError, ValueError, TypeError, KeyError, IndexError, subprocess.SubprocessError, ET.ParseError) as error:
        print(f"LVM-thin hook: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
