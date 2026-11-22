#!/usr/bin/python3
"""Publish the completed receiver blobs as an offline Proxmox disk job."""

import json
import os
import re
import sys
import tempfile
from pathlib import Path


def stage(receiver, staging, operation, receipt):
    job = operation["jobId"]
    kind = operation["kind"]
    if not re.fullmatch(r"[A-Z2-7]{26}", job) or (kind, operation["phase"]) not in {
        ("precopy", "transfer"), ("cutover", "transfer_final")
    }:
        raise ValueError("invalid transfer operation")
    if receipt["jobId"] != job or receipt["kind"] != kind:
        raise ValueError("receipt belongs to another operation")
    for key in ("baseSHA256", "deltaSHA256", "sha256"):
        if not re.fullmatch(r"[a-f0-9]{64}", receipt[key]):
            raise ValueError("invalid SHA-256")
    if type(receipt["bytesSent"]) is not int or receipt["bytesSent"] < 0:
        raise ValueError("invalid wire metrics")

    receiver = receiver.resolve(strict=True)
    staging = staging.resolve(strict=True)
    generation = operation["migration"].get("generation")
    preceding_job = receipt.get("baseGenerationJobId")
    if generation is None:
        if preceding_job is not None or not re.fullmatch(r"[a-f0-9]{64}", receipt["referenceSHA256"]):
            raise ValueError("initial disk reference is invalid")
        reference = receiver / (receipt["referenceSHA256"] + ".blob")
    else:
        if (generation["final"] or not isinstance(preceding_job, str)
                or not re.fullmatch(r"[A-Z2-7]{26}", preceding_job)
                or preceding_job == job or generation["jobId"] != preceding_job
                or generation["metrics"]["sha256"] != receipt["baseSHA256"]):
            raise ValueError("receipt does not reference the verified generation")
        previous = staging / preceding_job
        previous_manifest = previous / "disk.json"
        if previous.is_symlink() or previous_manifest.is_symlink():
            raise ValueError("invalid preceding manifest path")
        manifest = json.loads(previous_manifest.read_text(encoding="utf-8"))
        if manifest["jobId"] != preceding_job or manifest["kind"] != "precopy" or manifest["sha256"] != receipt["baseSHA256"]:
            raise ValueError("preceding manifest does not match the verified generation")
        reference = previous / "generation.raw"
    blobs = {"reference.raw": reference, "windows.delta": receiver / (receipt["deltaSHA256"] + ".blob")}
    if any(path.is_symlink() or not path.is_file() for path in blobs.values()):
        raise ValueError("receiver has not published both artifacts")
    with blobs["windows.delta"].open("rb") as stream:
        header = stream.read(80)
    if (header[:8] not in (b"MAWDLT01", b"MAWDLT02")
            or header[16:48].hex() != receipt["baseSHA256"] or header[48:].hex() != receipt["sha256"]):
        raise ValueError("delta hashes do not match the receipt")
    directory = staging / job
    directory.mkdir(mode=0o750, exist_ok=True)
    if directory.is_symlink() or not directory.is_dir():
        raise ValueError("invalid job staging directory")
    for name, blob in blobs.items():
        placed = directory / name
        try:
            os.link(blob, placed, follow_symlinks=False)
        except FileExistsError:
            if placed.is_symlink() or not placed.samefile(blob):
                raise ValueError("staging already contains a different artifact")

    manifest = {
        "jobId": job, "kind": kind, "reference": "reference.raw",
        "delta": "windows.delta", "sha256": receipt["sha256"],
        "baseSHA256": receipt["baseSHA256"], "baseGenerationJobId": preceding_job,
    }
    destination = directory / "disk.json"
    # A same-directory temporary file keeps the manifest atomic and retryable.
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=directory, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            json.dump(manifest, stream)
            stream.flush()
            os.fsync(stream.fileno())
        except BaseException:
            temporary.unlink(missing_ok=True)
            raise
    try:
        try:
            os.link(temporary, destination)
        except FileExistsError:
            if destination.is_symlink() or json.loads(destination.read_text(encoding="utf-8")) != manifest:
                raise ValueError("existing manifest does not match the receipt")
    finally:
        temporary.unlink()
    if os.name == "posix":
        for path in (directory, staging):
            descriptor = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(descriptor)
            finally:
                os.close(descriptor)
    return {"bytesSent": receipt["bytesSent"]}


def main():
    try:
        if len(sys.argv) != 3:
            raise ValueError("receiver and staging directories are required")
        data = sys.stdin.buffer.read(65537)
        if len(data) > 65536:
            raise ValueError("transfer input exceeds size limit")
        message = json.loads(data)
        print(json.dumps(stage(Path(sys.argv[1]), Path(sys.argv[2]), message["operation"], message["receipt"])))
    except (OSError, ValueError, TypeError, KeyError):
        print("Staging refused or failed the transfer receipt.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
