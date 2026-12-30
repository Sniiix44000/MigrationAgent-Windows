#!/usr/bin/env python3
"""Compare the three offline delta paths on generated GPT files only.

The changed-block map is deliberately supplied by the fixture. No Windows
tracker, real device, volume, mount, partitioning utility or privilege is used.
"""
import argparse
import hashlib
import json
import shutil
import struct
import subprocess
import tempfile
import zlib
from pathlib import Path


BLOCK = 1 << 20
SIZE = 64 * BLOCK + 128 * 1024  # Exercise the partial final block.
GUID = bytes.fromhex("01000000000000000000000000000000")
# GPT types in on-disk byte order. Ranges are half-open, in MiB.
PARTITIONS = (
    ("28732ac11ff8d211ba4b00a0c93ec93b", 1, 3),    # EFI
    ("16e3c9e35c0bb84d817df92df00215ae", 3, 5),    # MSR
    ("a2a0d0ebe5b9334487c068b6b72699c7", 6, 55),   # Basic data
    ("a4bb94ded106404da16abfd50179d6ac", 56, 61),  # Recovery
)


def check(valid, message):
    if not valid:
        raise RuntimeError(message)


def digest(path):
    value = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(BLOCK), b""):
            value.update(chunk)
    return value.hexdigest()


def make_images(base, current, sector):
    total = SIZE // sector
    table = bytearray(128 * 128)
    table_sectors = len(table) // sector
    for i, (kind, first, end) in enumerate(PARTITIONS):
        struct.pack_into("<16s16sQQ", table, 128 * i, bytes.fromhex(kind),
                         bytes([i + 1]) * 16, first * BLOCK // sector, end * BLOCK // sector - 1)

    mbr = bytearray(sector)
    mbr[450] = 0xee
    mbr[510:512] = b"\x55\xaa"
    struct.pack_into("<II", mbr, 454, 1, total - 1)
    with base.open("xb") as disk:
        disk.truncate(SIZE)
        disk.write(mbr)
        for head, other, entries in [(1, total - 1, 2), (total - 1, 1, total - 1 - table_sectors)]:
            header = bytearray(sector)
            struct.pack_into("<8sIIIIQQQQ16sQIII", header, 0, b"EFI PART", 0x10000, 92,
                             0, 0, head, other, 2 + table_sectors, total - 2 - table_sectors,
                             GUID, entries, 128, 128, zlib.crc32(table))
            struct.pack_into("<I", header, 16, zlib.crc32(header[:92]))
            disk.seek(head * sector)
            disk.write(header)
            disk.seek(entries * sector)
            disk.write(table)
        disk.seek(30 * BLOCK)
        disk.write(b"X" * BLOCK)

    shutil.copyfile(base, current)
    # Include a gap between partitions, a write straddling a block boundary,
    # an explicit zero overwrite and data beyond the last partition.
    with current.open("r+b") as disk:
        for offset, data in [(BLOCK, b"E" * 4096), (5 * BLOCK, b"G" * 4096),
                             (11 * BLOCK - 2048, b"D" * 4096), (30 * BLOCK, bytes(BLOCK)),
                             (56 * BLOCK, b"R" * 4096), (64 * BLOCK, b"T" * 4096)]:
            disk.seek(offset)
            disk.write(data)


def compare(agent, root, sector):
    def run(command, args, output, rejection=None):
        proc = subprocess.run([agent, command, *args, "-output", output],
                              cwd=root, capture_output=True, text=True, timeout=120)
        if rejection:
            check(proc.returncode == 1 and rejection in proc.stderr and not (root / output).exists(),
                  f"Expected refusal without publication for {output}: {proc.stderr}")
            return
        check(proc.returncode == 0, f"{command}: {proc.stderr}")
        return json.loads(proc.stdout)

    base, current = root / "base.raw", root / "current.raw"
    make_images(base, current, sector)
    parent, final = digest(base), digest(current)
    geometry = ["-sector-size", str(sector)]
    identity = ["-base-sha256", parent]
    inputs = ["-source-image", current.name, *identity]
    report = run("gpt-block-manifest", ["-base", base.name, *geometry, *identity], "base.blocks")
    manifest = root / "base.blocks"
    expected = digest(manifest)
    check(report["manifestSha256"] == expected, "Manifest digest mismatch")
    manifest_args = ["-manifest", manifest.name, "-manifest-sha256", expected]

    stats = {}
    for mode, extra in [("raw", ["-base", base.name]), ("manifest", manifest_args)]:
        stats[mode] = run("gpt-delta-offline", [*inputs, *geometry, *extra], mode + ".delta")

    def cbt_args(blocks):
        changed = [{"offset": i * BLOCK, "length": min(BLOCK, SIZE - i * BLOCK)} for i in blocks]
        fixture = {
            "version": 1, "provider": "windows-storage-filter", "diskId": GUID.hex(),
            "size": SIZE, "sectorSize": sector, "baseSha256": parent,
            "windows": {"baseCheckpoint": "A", "finalCheckpoint": "B",
                        "continuous": True, "cleanShutdown": True},
            "pages": [{"offset": 0, "length": SIZE, "changed": changed}],
        }
        path = root / "synthetic.json"
        path.write_text(json.dumps(fixture), encoding="utf-8")
        return [*inputs, "-base", base.name, "-base-checkpoint", "A", "-final-checkpoint", "B",
                "-cbt-map", path.name, "-cbt-map-sha256", digest(path), "-expected-source-sha256", final]

    markers = [1, 5, 10, 11, 30, 56, 64]
    stats["synthetic"] = run("gpt-delta-cbt", cbt_args(markers), "synthetic.delta")
    for mode, result in stats.items():
        check(result["finalSha256"] == final and result["changedBlocks"] == len(markers),
              f"Unexpected changes in {mode}")
        delta = mode + ".delta"
        check((root / delta).read_bytes() == (root / "raw.delta").read_bytes(),
              f"Different delta for {mode}")
        out = mode + ".raw"
        run("gpt-apply-offline", ["-base", base.name, "-delta", delta, *geometry,
                                  "-expected-sha256", final], out)
        # Read the stored result independently of the digest calculated while applying.
        with (root / out).open("rb") as rebuilt, current.open("rb") as reference:
            for offset in range(0, SIZE, BLOCK):
                check(rebuilt.read(BLOCK) == reference.read(BLOCK), f"{mode}: mismatch at {offset}")
            check(not rebuilt.read(1), f"{mode}: trailing data")

    markers.remove(5)
    run("gpt-delta-cbt", cbt_args(markers), "missing.delta", "differs from the independent source")
    damaged = bytearray(manifest.read_bytes())
    damaged[-1] ^= 1
    manifest.write_bytes(damaged)
    run("gpt-delta-offline", [*inputs, *geometry, *manifest_args],
        "corrupt.delta", "manifest SHA-256 does not match")
    return {"sectorSize": sector, "manifestBytes": len(damaged), "results": stats,
            "reconstructedIdentically": True, "missingBlockRejected": True, "badManifestRejected": True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", required=True, type=Path, help="Local migrationagent executable")
    agent = parser.parse_args().agent.resolve(strict=True)
    results = []
    for sector in (512, 4096):
        with tempfile.TemporaryDirectory(prefix="cbt-synthetic-") as directory:
            results.append(compare(agent, Path(directory), sector))
    print(json.dumps(results, indent=2))


if __name__ == "__main__":
    main()
