#!/usr/bin/python3
"""Run the controller's precopy workflow on offline, whole-disk GPT images."""

import fcntl
import hashlib
import json
import os
import re
import shutil
import signal
import stat
import struct
import subprocess
import sys
import tempfile
from pathlib import Path

CONFIG = Path(__file__).with_suffix(".json")
PHASES = {"preflight", "capture", "transfer", "apply", "verify"}


def absolute_path(value):
    path = Path(value)
    if not path.is_absolute():
        raise ValueError("configuration paths must be absolute")
    return path.resolve(strict=True)


def job_id(value):
    if not isinstance(value, str) or not re.fullmatch(r"[a-zA-Z0-9_-]{1,100}", value):
        raise ValueError("invalid job identifier")
    return value


def digest(value):
    if not isinstance(value, str) or not re.fullmatch(r"[a-f0-9]{64}", value):
        raise ValueError("invalid SHA-256")
    return value


def file_digest(path):
    if not path.is_file() or path.is_symlink():
        raise ValueError("expected a regular file")
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def sync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def transfer(source, destination):
    with tempfile.NamedTemporaryFile(dir=destination.parent) as temp:
        with source.open("rb") as stream:
            shutil.copyfileobj(stream, temp, length=1024 * 1024)
        temp.flush()
        os.fsync(temp.fileno())
        if file_digest(Path(temp.name)) != file_digest(source):
            raise ValueError("transferred delta differs from capture")
        if not destination.exists():
            os.link(temp.name, destination)
            sync_directory(destination.parent)
        elif file_digest(destination) != file_digest(source):
            raise ValueError("existing transfer differs from capture")
    return destination.stat().st_size


def run_command(*args, timeout=6900):
    with subprocess.Popen(args, stdout=subprocess.PIPE, text=True) as process:
        try:
            stdout, _ = process.communicate(timeout=timeout)
        except (InterruptedError, subprocess.TimeoutExpired):
            process.kill()
            process.wait()
            raise
        if process.returncode:
            raise ValueError(f"{Path(args[0]).name} rejected the operation")
    return stdout


def run_agent(agent, *args, timeout=6900):
    return json.loads(run_command(agent, *args, timeout=timeout))


def verify_delta(path, size, base_sha, final_sha):
    if not path.is_file() or path.is_symlink():
        raise ValueError("expected a regular delta file")
    with path.open("rb") as stream:
        header = stream.read(80)
    if (header[:8] != b"MAWDLT02" or int.from_bytes(header[8:16], "little") != size
            or header[16:48].hex() != base_sha or header[48:80].hex() != final_sha):
        raise ValueError("delta header differs from the configured disk generation")


def scan_offsets(path, size):
    block_size = 1024 * 1024
    offsets = set()
    length = path.stat().st_size
    with path.open("rb") as stream:
        stream.seek(80)
        previous = -1
        while stream.tell() < length:
            header = stream.read(12)
            if len(header) != 12:
                raise ValueError("truncated scan delta block")
            offset, compressed = struct.unpack("<qI", header)
            if not previous < offset < size or offset % block_size:
                raise ValueError("invalid scan delta offset")
            block_length = min(block_size, size - offset)
            if compressed >= block_length or stream.seek(compressed or block_length, os.SEEK_CUR) > length:
                raise ValueError("invalid scan delta block length")
            offsets.add(offset)
            previous = offset
    return offsets


def validate_mft(agent, base, current, sector, scanned, size, changed_blocks):
    actual = scan_offsets(scanned, size)
    if len(actual) != changed_blocks:
        raise ValueError("scan delta offsets differ from the scan report")
    result = {"mode": "validation", "deltaSource": "full_scan", "actualBlocks": len(actual)}
    try:
        report = run_agent(agent, "mft-diff-offline", "-candidates-only", "-base", str(base),
                           "-current", str(current), "-sector-size", str(sector), timeout=120)
        offsets = report["candidateBlockOffsets"]
        if (report["provider"] != "ntfs-mft-offline"
                or type(report["diskBytes"]) is not int or report["diskBytes"] != size
                or type(report["sectorSize"]) is not int or report["sectorSize"] != sector or not isinstance(offsets, list)
                or type(report["candidateBlockCount"]) is not int
                or len(offsets) != report["candidateBlockCount"]
                or any(type(offset) is not int or not 0 <= offset < size
                       or offset % (1024 * 1024) for offset in offsets)):
            raise ValueError("invalid MFT validation report")
        candidates = set(offsets)
        if len(candidates) != len(offsets):
            raise ValueError("duplicate MFT candidates")
    except InterruptedError:
        raise
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError):
        return dict(result, status="unavailable")
    missed = actual - candidates
    extra = candidates - actual
    return dict(result, status="mismatch" if missed or extra else "matched",
                candidateBlocks=len(candidates), missedBlocks=len(missed),
                falsePositiveBlocks=len(extra), missedOffsets=sorted(missed)[:64],
                falsePositiveOffsets=sorted(extra)[:64])


def stopped_vm(vmid, name):
    qm = "/usr/sbin/qm"
    if run_command(qm, "status", vmid).strip() != "status: stopped":
        raise ValueError("Proxmox target must be stopped")
    vm = dict(line.split(": ", 1) for line in run_command(qm, "config", vmid).splitlines()
              if ": " in line)
    if (vm.get("name") != name or vm.get("description") != "MigrationAgent offline target"
            or vm.get("onboot") != "0"
            or any(re.fullmatch(r"net[0-9]+", key) for key in vm)):
        raise ValueError("Proxmox target must be reserved for migration and isolated")
    return vm


def importable_disks(vm):
    return {key: value.split(",", 1)[0] for key, value in vm.items()
            if re.fullmatch(r"(?:scsi|sata|virtio|ide|unused)[0-9]+", key)}


def import_proxmox(config, candidate, size, expected):
    vmid = str(config["vmId"])
    name = config["name"]
    storage = config["storage"]
    if not re.fullmatch(r"[1-9][0-9]{2,8}", vmid) or storage != "F-SSD02":
        raise ValueError("invalid Proxmox target or storage")
    qm = "/usr/sbin/qm"
    vm = stopped_vm(vmid, name)
    disks = importable_disks(vm)
    if not disks:
        run_command(qm, "disk", "import", vmid, str(candidate), storage)
        vm = stopped_vm(vmid, name)
        disks = importable_disks(vm)
    if len(disks) != 1:
        raise ValueError("Proxmox target must have exactly one imported disk")
    slot, volume = next(iter(disks.items()))
    if ((slot != "scsi0" and not re.fullmatch(r"unused[0-9]+", slot))
            or not re.fullmatch(rf"{storage}:vm-{vmid}-disk-[0-9]+", volume)):
        raise ValueError("unexpected Proxmox disk binding")
    device = Path(run_command("/usr/sbin/pvesm", "path", volume).strip())
    if (not device.is_absolute() or not stat.S_ISBLK(device.stat().st_mode)
            or int(run_command("/usr/sbin/blockdev", "--getsize64", str(device))) != size):
        raise ValueError("invalid imported block device geometry")
    with device.open("rb") as stream:
        if hashlib.file_digest(stream, "sha256").hexdigest() != expected:
            raise ValueError("imported Proxmox volume differs from the verified source")
    if slot != "scsi0":
        vm = stopped_vm(vmid, name)
        if vm.get(slot, "").split(",", 1)[0] != volume or "scsi0" in vm:
            raise ValueError("Proxmox disk binding changed during verification")
        run_command(qm, "set", vmid, "--scsi0", volume)
    vm = stopped_vm(vmid, name)
    if vm.get("scsi0", "").split(",", 1)[0] != volume:
        raise ValueError("Proxmox attachment did not persist")


def execute(config, operation):
    phase = operation["phase"]
    migration = operation["migration"]
    if (operation["kind"] != "precopy" or phase not in PHASES
            or migration.get("proxmoxTarget") or migration.get("sourceFenced")
            or migration.get("productionOnTarget")):
        raise ValueError("hook requires an offline file target and a precopy job")
    target = config["targets"][migration["target"]]
    if (target["source"] != migration["source"] or target["storage"] != migration["storage"]):
        raise ValueError("source or storage does not match the configured target")

    agent = absolute_path(config["agent"])
    work = absolute_path(target["work"])
    destination = absolute_path(target["destination"])
    current = absolute_path(target["sourceImage"])
    sector = target["sectorSize"]
    final_sha = digest(target["sourceSHA256"])
    generation = migration.get("generation")
    if generation is None:
        base = absolute_path(target["baseImage"])
        base_sha = digest(target["baseSHA256"])
    else:
        if generation["final"]:
            raise ValueError("expected a precopy generation")
        base = destination / job_id(generation["jobId"]) / "candidate.raw"
        base_sha = digest(generation["metrics"]["sha256"])
    if (not agent.is_file() or not os.access(agent, os.X_OK)
            or not work.is_dir() or not destination.is_dir() or work == destination
            or not base.is_file() or base.is_symlink() or not current.is_file()
            or sector not in (512, 4096)):
        raise ValueError("invalid offline disk configuration")
    size = current.stat().st_size
    if size <= 0 or size != base.stat().st_size:
        raise ValueError("whole-disk image sizes differ")

    mft_validation = target.get("mftValidation", False)
    if type(mft_validation) is not bool:
        raise ValueError("mftValidation must be a boolean")

    proxmox = target.get("proxmoxImport")
    if proxmox is not None and proxmox["storage"] != migration["storage"]:
        raise ValueError("Proxmox storage differs from the migration")
    if phase == "preflight":
        if proxmox is not None:
            stopped_vm(str(proxmox["vmId"]), proxmox["name"])
        return {}

    identifier = job_id(operation["jobId"])
    work_job = work / identifier
    target_job = destination / identifier
    for directory in (work_job, target_job):
        directory.mkdir(mode=0o700, exist_ok=True)
        if directory.is_symlink() or not directory.is_dir():
            raise ValueError("invalid job directory")
        sync_directory(directory.parent)
    captured = work_job / "disk.delta"
    received = target_job / "disk.delta"
    candidate = target_job / "candidate.raw"

    if phase == "capture":
        with tempfile.TemporaryDirectory(dir=work_job) as scratch:
            scanned = Path(scratch) / "disk.delta"
            report = run_agent(agent, "gpt-delta-offline", "-base", str(base),
                               "-source-image", str(current), "-base-sha256", base_sha,
                               "-sector-size", str(sector), "-output", str(scanned))
            if (report["finalSha256"] != final_sha or report["currentBytesRead"] != size
                    or report["baseBytesRead"] != size):
                raise ValueError("scan did not verify both complete disk images")
            metrics = {"bytesRead": 2 * size, "bytesChanged": report["changedBytes"]}
            if mft_validation:
                verify_delta(scanned, size, base_sha, final_sha)
                validation = validate_mft(agent, base, current, sector, scanned, size,
                                          report["changedBlocks"])
                evidence = Path(scratch) / "mft-validation.json"
                with evidence.open("w", encoding="utf-8") as stream:
                    json.dump(validation, stream)
                    stream.write("\n")
                    stream.flush()
                    os.fsync(stream.fileno())
                os.replace(evidence, work_job / evidence.name)
                metrics["mftValidation"] = {
                    "status": validation["status"], "generationSource": validation["deltaSource"],
                    **{key: validation[key] for key in ("actualBlocks", "candidateBlocks",
                       "missedBlocks", "falsePositiveBlocks") if key in validation},
                }
            os.replace(scanned, captured)
            sync_directory(work_job)
        return metrics
    if phase == "transfer":
        verify_delta(captured, size, base_sha, final_sha)
        return {"bytesSent": transfer(captured, received)}
    verify_delta(received, size, base_sha, final_sha)
    if phase == "apply":
        if not candidate.exists():
            run_agent(agent, "gpt-apply-offline", "-base", str(base), "-delta", str(received),
                      "-expected-sha256", final_sha, "-sector-size", str(sector),
                      "-output", str(candidate))
            sync_directory(target_job)
        elif file_digest(candidate) != final_sha:
            raise ValueError("existing candidate does not match the configured source")
        return {"bytesWritten": size, "sha256": final_sha}
    if file_digest(candidate) != final_sha:
        print(json.dumps({"errorCode": "whole_disk_hash"}))
        raise ValueError("read-back SHA-256 differs from the configured whole-disk source")
    if proxmox is not None:
        lock_path = Path("/run/lock") / ("migration-offline-" + job_id(str(proxmox["vmId"])) + ".lock")
        with lock_path.open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            import_proxmox(proxmox, candidate, size, final_sha)
    return {"sha256": final_sha}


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
    except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as failure:
        print(str(failure), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
