#!/usr/bin/python3
"""Controller hook for an existing, offline Proxmox LVM candidate."""

import json
import math
import os
import re
import signal
import stat
import subprocess
import sys
from pathlib import Path

CONFIG = Path("/etc/migrationcontroller/proxmox-disks.json")
QM = "/usr/sbin/qm"
PVESM = "/usr/sbin/pvesm"
HA_RESOURCES = Path("/etc/pve/ha/resources.cfg")
LOCAL_NODE = Path("/etc/pve/local")
UNEXPECTED_TARGET_SHA256_EXIT = 3
PHASES = {
    ("precopy", "apply"): False,
    ("precopy", "verify"): True,
    ("cutover", "apply_final"): False,
    ("cutover", "verify_final"): True,
}
VM_PHASES = {
    ("precopy", "preflight"), ("cutover", "check_cutover"),
    ("cutover", "boot_target"), ("rollback", "isolate_target"),
}
REHEARSAL_PHASES = {"prepare_rehearsal", "rehearse_delta", "boot_rehearsal", "stop_rehearsal"}


class HookFailure(ValueError):
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code


def run(*args, timeout=30):
    return subprocess.run(
        args, check=True, capture_output=True, text=True, timeout=timeout
    ).stdout


def absolute_path(value):
    path = Path(value)
    if not path.is_absolute():
        raise ValueError("absolute path required")
    return path.resolve(strict=True)


def artifact(directory, name):
    if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,159}", name):
        raise ValueError("invalid artifact name")
    result = (directory / name).resolve(strict=True)
    if result.parent != directory or not result.is_file():
        raise ValueError("artifact outside the job directory")
    return result


def vm_disk(config, storage):
    vmid = str(config["vmid"])
    slot = config["slot"]
    volume = config["volume"]
    if not re.fullmatch(r"[1-9][0-9]{2,8}", vmid):
        raise ValueError("invalid VMID")
    if not re.fullmatch(r"(sata|scsi|virtio)[0-9]+", slot):
        raise ValueError("invalid disk slot")
    if not re.fullmatch(r"[A-Za-z0-9_.-]+:vm-" + vmid + r"-disk-[0-9]+", volume):
        raise ValueError("volume must be a disk owned by the configured VM")
    if volume.split(":", 1)[0] != storage:
        raise ValueError("migration storage differs from the configured disk")
    options = dict(
        line.split(": ", 1)
        for line in run(QM, "config", vmid, "--current", "1").splitlines()
        if ": " in line
    )
    slot_settings = options.get(slot, "").split(",")
    if "lock" in options or slot_settings[0] != volume or "media=cdrom" in slot_settings[1:]:
        raise HookFailure("disk_binding", "VM is locked or its disk binding changed")
    return vmid, volume, options


def target_device(config, storage):
    vmid, volume, options = vm_disk(config, storage)
    require_network_isolation(vmid, options, config)
    resolved = resolve_device(volume)
    if run(QM, "status", vmid).strip() != "status: stopped":
        raise HookFailure("target_not_stopped", "target VM must be stopped")
    return resolved


def resolve_device(volume):
    resolved = absolute_path(run(PVESM, "path", volume).strip())
    if not resolved.is_relative_to("/dev") or not stat.S_ISBLK(resolved.stat().st_mode):
        raise ValueError("storage path is not a Linux block device")
    return resolved


def require_network_isolation(vmid, options, config):
    proposed = dict(
        line.split(": ", 1)
        for line in run(QM, "config", vmid).splitlines()
        if ": " in line
    )
    if options != proposed or options.get("onboot") == "1" or any(
        re.fullmatch(r"(hostpci|usb|virtiofs|serial|parallel)[0-9]+", key)
        or key in {"args", "hookscript", "template", "ivshmem"}
        for key in options
    ):
        raise HookFailure("network_isolation", "VM has pending configuration, automatic boot, or an unmanaged device")
    if HA_RESOURCES.exists() and re.search(
        rf"(?m)^\s*vm\s*:\s*{re.escape(vmid)}\s*$",
        HA_RESOURCES.read_text(encoding="utf-8"),
    ):
        raise HookFailure("network_isolation", "VM is managed by Proxmox HA")
    allowed = config.get("isolatedNetworks", [])
    for key, value in options.items():
        if not re.fullmatch(r"net[0-9]+", key):
            continue
        properties = dict(item.split("=", 1) for item in value.split(",") if "=" in item)
        if properties.get("link_down") == "1":
            continue
        network = {"bridge": properties.get("bridge"), "tag": properties.get("tag")}
        if not network["bridge"] or network not in allowed or "trunks" in properties:
            raise HookFailure("network_isolation", "VM has a connected interface outside the isolated network")


def job_manifest(config, operation):
    job_id = operation["jobId"]
    if not re.fullmatch(r"[A-Z2-7]{26}", job_id):
        raise ValueError("invalid job identifier")
    root = absolute_path(config["staging"])
    directory = (root / job_id).resolve(strict=True)
    if directory.parent != root or not directory.is_dir():
        raise ValueError("invalid staging directory")
    manifest = json.loads(artifact(directory, "disk.json").read_text(encoding="utf-8"))
    if manifest["jobId"] != job_id or manifest["kind"] != operation["kind"]:
        raise ValueError("manifest belongs to another controller operation")
    return directory, manifest


def vm_action(config, operation, agent_path):
    migration = operation["migration"]
    vmid, volume, options = vm_disk(config, migration["storage"])
    require_network_isolation(vmid, options, config)
    status = run(QM, "status", vmid).strip()
    phase = operation["phase"]
    if phase in {"preflight", "check_cutover"}:
        if status != "status: stopped":
            raise HookFailure("target_not_stopped", "preflight requires the target stopped")
        if migration.get("sourceFenced"):
            raise ValueError("preflight requires the source still available")
        device = resolve_device(volume)
        try:
            agent = absolute_path(agent_path)
            if not agent.is_file() or not os.access(agent, os.X_OK):
                raise ValueError("disk agent must be executable")
        except (OSError, TypeError, ValueError) as failure:
            raise HookFailure("target_agent", "Proxmox disk agent is unavailable") from failure
        try:
            if not absolute_path(config.get("staging")).is_dir():
                raise ValueError("staging path must be a directory")
        except (OSError, TypeError, ValueError) as failure:
            raise HookFailure("target_staging", "Proxmox staging directory is unavailable") from failure
        if (migration.get("proxmoxTarget") or {}).get("disk"):
            check_prepared_disk(agent, device, config.get("partition"), migration)
        if phase == "preflight":
            return {}
        rehearsal = migration["lastRehearsal"]["seconds"]
        source_millis = migration["generation"]["captureAndTransferMillis"]
        floor = config["cutoverMinimumSeconds"]
        if (type(floor) is not int or not 1 <= floor <= 86400 or type(rehearsal) not in (int, float)
                or not math.isfinite(rehearsal) or rehearsal <= 0 or type(source_millis) is not int or source_millis <= 0):
            raise ValueError("verified and configured cutover estimates are required")
        return {"estimatedDowntimeMillis": max(math.ceil(rehearsal * 1000) + source_millis, floor * 1000)}

    if not migration.get("sourceFenced") or migration.get("productionOnTarget"):
        raise ValueError("VM action requires a fenced source and unopened production traffic")
    if phase == "boot_target":
        if status not in {"status: stopped", "status: running"}:
            raise ValueError("unexpected target VM status")
        _, manifest = job_manifest(config, operation)
        digest = operation.get("metrics", {}).get("sha256")
        if not isinstance(digest, str) or not re.fullmatch(r"[a-f0-9]{64}", digest) or digest != manifest["sha256"]:
            raise HookFailure("final_hash", "verified final SHA-256 is required before boot")
        if status == "status: stopped":
            run(QM, "start", vmid, timeout=120)
        if run(QM, "status", vmid).strip() != "status: running":
            raise ValueError("target VM did not start")
        return {}

    if status == "status: running":
        run(QM, "shutdown", vmid, "--timeout", "90", "--forceStop", "0", timeout=110)
    if run(QM, "status", vmid).strip() != "status: stopped":
        raise ValueError("target VM did not shut down cleanly")
    return {}


def check_prepared_disk(agent, device, partition, migration):
    try:
        layout = json.loads(run(str(agent), "gpt-info", "-target", str(device)))
        if type(partition) is not int or not any(
            item["number"] == partition and item["kind"] == "basic-data" for item in layout["partitions"]
        ):
            raise ValueError("configured system partition is absent")
        source_size = (migration.get("inventory") or {}).get("diskBytes")
        if type(source_size) is not int or source_size <= 0:
            raise HookFailure("source_disk_size_missing", "source disk size is unavailable")
        target_size = layout["diskBytes"]
        if type(target_size) is not int or target_size <= 0:
            raise ValueError("target disk size is invalid")
        if target_size != source_size:
            raise HookFailure("disk_size_mismatch", "target disk size differs from source disk size")
    except HookFailure:
        raise
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as failure:
        raise HookFailure("disk_unprepared", "target GPT or system partition is not prepared") from failure


def rehearsal_action(config, target, operation):
    migration = operation["migration"]
    candidate = target["rehearsal"]
    if str(candidate["vmid"]) == str(target["vmid"]) or candidate["volume"] == target["volume"]:
        raise ValueError("rehearsal requires a VM and disk distinct from the migration target")
    vmid, volume, options = vm_disk(candidate, candidate["storage"])
    require_network_isolation(vmid, options, candidate)
    status = run(QM, "status", vmid).strip()
    if status not in {"status: stopped", "status: running"}:
        raise ValueError("unexpected rehearsal VM status")

    phase = operation["phase"]
    generation = migration["generation"]
    directory, manifest = job_manifest(target, {"jobId": generation["jobId"], "kind": "precopy"})
    expected = generation["metrics"]["sha256"]
    start = manifest["baseSHA256"]
    if (generation["final"] or not re.fullmatch(r"[a-f0-9]{64}", expected)
            or manifest["sha256"] != expected or not re.fullmatch(r"[a-f0-9]{64}", start)):
        raise ValueError("a verified precopy with a source SHA-256 is required for replay")
    if start == expected:
        raise HookFailure("rehearsal_empty", "a precopy with changed sectors is required to measure replay")
    if phase == "prepare_rehearsal":
        if status != "status: stopped":
            raise ValueError("rehearsal VM must be stopped before replay")
        resolve_device(volume)
        return {}
    if phase == "rehearse_delta":
        if status != "status: stopped":
            raise ValueError("rehearsal VM must be stopped during replay")
        device = resolve_device(volume)
        reference = artifact(directory, manifest["reference"])
        delta = artifact(directory, manifest["delta"])
        agent = absolute_path(config["agent"])
        try:
            report = json.loads(run(
                str(agent), "gpt-apply-direct", "-disk", str(reference), "-delta", str(delta),
                "-partition", str(target["partition"]), "-expected-sha256", expected,
                "-expected-target-sha256", start, "-target", str(device), timeout=6900,
            ))
        except subprocess.CalledProcessError as failure:
            if failure.returncode == UNEXPECTED_TARGET_SHA256_EXIT:
                raise HookFailure("rehearsal_seed", "restore the starting generation before replay") from failure
            raise
        if report.get("verifiedSha256") != expected:
            raise HookFailure("final_hash", "rehearsal read-back SHA-256 differs from the manifest")
        written = report.get("writtenBytes")
        if type(written) is not int or written <= 0:
            raise ValueError("invalid rehearsal write metrics")
        return {"sha256": expected, "bytesWritten": written}
    if phase == "boot_rehearsal":
        if operation.get("metrics", {}).get("sha256") != expected:
            raise ValueError("rehearsal disk must be verified before boot")
        if status == "status: stopped":
            run(QM, "start", vmid, timeout=120)
        if run(QM, "status", vmid).strip() != "status: running":
            raise ValueError("rehearsal VM did not start")
        return {}
    if status == "status: running":
        run(QM, "shutdown", vmid, "--timeout", "90", "--forceStop", "0", timeout=110)
    if run(QM, "status", vmid).strip() != "status: stopped":
        raise ValueError("rehearsal VM did not shut down cleanly")
    return {}


def execute(config, operation):
    phase = (operation["kind"], operation["phase"])
    migration = operation["migration"]
    linked = migration.get("proxmoxTarget")
    target = config["targets"].get(migration["target"])
    if linked is not None:
        check_linked_target(linked, target)
    if target is None:
        raise ValueError("no configured target matches the migration")
    if target["source"] != migration["source"]:
        raise ValueError("source does not match the configured target")
    if phase in VM_PHASES:
        result = vm_action(target, operation, config.get("agent"))
        if linked and "disk" in linked and operation["phase"] in {"preflight", "check_cutover"}:
            result["verifiedTargetDisk"] = linked["disk"]
        return result
    if operation["kind"] == "rehearsal" and operation["phase"] in REHEARSAL_PHASES:
        return rehearsal_action(config, target, operation)
    if operation["kind"] == "cutover" and (
        not migration.get("sourceFenced") or migration.get("productionOnTarget")
    ):
        raise ValueError("final disk phase requires the source fenced and the target isolated")
    verify = PHASES[phase]
    directory, manifest = job_manifest(target, operation)
    expected = manifest["sha256"]
    if not re.fullmatch(r"[0-9a-f]{64}", expected):
        raise ValueError("invalid expected partition SHA-256")
    reference = artifact(directory, manifest["reference"])
    delta = artifact(directory, manifest["delta"])
    # Both supported headers end with the expected image SHA-256 at bytes 48–79.
    # The agent independently authenticates the reconstructed bytes before writes.
    with delta.open("rb") as stream:
        header = stream.read(80)
    if (header[:8] not in (b"MAWDLT01", b"MAWDLT02") or header[48:80].hex() != expected
            or header[16:48].hex() != manifest["baseSHA256"]):
        raise ValueError("delta header does not match the manifest")
    generation = migration.get("generation")
    preceding_job = manifest.get("baseGenerationJobId")
    if generation is None:
        if preceding_job is not None:
            raise ValueError("unexpected base generation")
    elif (generation["final"] or generation["jobId"] != preceding_job
          or generation["metrics"]["sha256"] != manifest["baseSHA256"]):
        raise ValueError("manifest does not reference the controller's verified generation")
    partition = target["partition"]
    if type(partition) is not int or not 1 <= partition <= 128:
        raise ValueError("invalid partition number")
    agent = absolute_path(config["agent"])
    device = target_device(target, migration["storage"])
    arguments = [
        str(agent), "gpt-apply-direct", "-disk", str(reference), "-partition",
        str(partition), "-delta", str(delta), "-expected-sha256", expected, "-target", str(device),
    ]
    if verify:
        if operation.get("metrics", {}).get("sha256") != expected:
            raise ValueError("no matching read-back SHA-256 from the apply phase")
        arguments.append("-check")
    report = json.loads(run(*arguments, timeout=6900))
    if verify:
        if report.get("pendingBytes") != 0 or report.get("verifiedSha256") != expected:
            raise HookFailure("final_hash", "target no longer matches the verified final image")
        if operation["kind"] == "precopy":
            generation_path = directory / "generation.raw"
            if generation_path.exists():
                saved = artifact(directory, generation_path.name)
                report = json.loads(run(str(agent), "gpt-partition-hash", "-disk", str(saved),
                                        "-partition", str(partition), timeout=6900))
                if report.get("sha256") != expected:
                    raise ValueError("existing generation does not match the verified partition")
            else:
                run(str(agent), "gpt-apply", "-disk", str(reference), "-delta", str(delta),
                    "-partition", str(partition), "-output", str(generation_path), timeout=6900)
            if os.name == "posix":
                directory_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    os.fsync(directory_fd)
                finally:
                    os.close(directory_fd)
        return {"sha256": expected}
    if report.get("verifiedSha256") != expected:
        raise HookFailure("final_hash", "target read-back SHA-256 differs from the manifest")
    written = report.get("writtenBytes")
    if type(written) is not int or written < 0:
        raise ValueError("invalid direct write metrics")
    return {"sha256": expected, "bytesWritten": written}


def check_linked_target(linked, target):
    if (target is None or not linked.get("connectionId")
            or target.get("connectionId") != linked["connectionId"]
            or str(target.get("vmid")) != str(linked.get("vmId"))
            or not re.fullmatch(r"[1-9][0-9]{2,8}", str(linked.get("vmId")))):
        raise HookFailure("target_binding", "adapter target does not match the linked VM")
    if "disk" in linked:
        disk = linked["disk"]
        if (not isinstance(disk, dict) or not disk.get("slot") or not disk.get("volume")
                or target.get("slot") != disk["slot"] or target.get("volume") != disk["volume"]):
            raise HookFailure("target_binding", "adapter disk does not match the linked system disk")
    try:
        local_node = LOCAL_NODE.resolve(strict=True)
    except (OSError, RuntimeError) as failure:
        raise HookFailure("target_binding", "cannot verify the adapter's local Proxmox node") from failure
    if local_node.parent != LOCAL_NODE.parent / "nodes" or local_node.name != linked.get("node"):
        raise HookFailure("target_binding", "adapter runs on a different Proxmox node")


def interrupt(signum, frame):
    raise InterruptedError("hook interrupted")


def main():
    signal.signal(signal.SIGTERM, interrupt)
    try:
        data = sys.stdin.buffer.read(65537)
        if len(data) > 65536:
            raise ValueError("controller operation exceeds size limit")
        config = json.loads(CONFIG.read_text(encoding="utf-8"))
        print(json.dumps(execute(config, json.loads(data))))
    except HookFailure as failure:
        print(json.dumps({"errorCode": failure.code}))
        return 1
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError):
        print("Proxmox disk hook refused or failed the phase", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
