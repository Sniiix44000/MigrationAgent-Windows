#!/usr/bin/python3
"""Run the controller's precopy workflow on offline, whole-disk GPT images."""

import hashlib
import json
import os
import re
import shutil
import signal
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


def run_agent(agent, *args):
    with subprocess.Popen([agent, *args], stdout=subprocess.PIPE, text=True) as process:
        try:
            stdout, _ = process.communicate(timeout=6900)
        except (InterruptedError, subprocess.TimeoutExpired):
            process.kill()
            process.wait()
            raise
        if process.returncode:
            raise ValueError("disk agent rejected the operation")
    return json.loads(stdout)


def verify_delta(path, size, base_sha, final_sha):
    if not path.is_file() or path.is_symlink():
        raise ValueError("expected a regular delta file")
    with path.open("rb") as stream:
        header = stream.read(80)
    if (header[:8] != b"MAWDLT02" or int.from_bytes(header[8:16], "little") != size
            or header[16:48].hex() != base_sha or header[48:80].hex() != final_sha):
        raise ValueError("delta header differs from the configured disk generation")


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

    if phase == "preflight":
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
            os.replace(scanned, captured)
            sync_directory(work_job)
        return {"bytesRead": 2 * size, "bytesChanged": report["changedBytes"]}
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
