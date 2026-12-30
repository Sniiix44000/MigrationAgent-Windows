"""Generate offline GPT/NTFS pairs with visible and invisible changes for the MFT filter."""

from pathlib import Path
import shutil
import subprocess
import sys

MIB = 1024**2
VOLUME_SIZE = 64 * MIB
PARTITION_STARTS = (1 * MIB, 66 * MIB)
DATA = b"A" * (4 * MIB)
GAP_OFFSET = 65 * MIB + 64
GAP_DATA = b"outside NTFS"
RESIDENT_DATA = b"migration-mft-resident-before"


def run(*args, **kwargs):
    subprocess.run(args, check=True, **kwargs)


def volume(name, start, cluster_size, sector=512):
    with name.open("wb") as stream:
        stream.truncate(VOLUME_SIZE)
    run("mkntfs", "-F", "-Q", "-T", "-s", str(sector), "-c", str(cluster_size),
        "-p", str(start // sector), name)


def changed_copy(base, name, offset, data):
    shutil.copyfile(base, name)
    with name.open("r+b") as stream:
        stream.seek(offset)
        stream.write(data)


def resident_offset(volume_image):
    content = volume_image.read_bytes()
    offset = content.index(RESIDENT_DATA)
    if content.find(RESIDENT_DATA, offset + 1) != -1:
        raise ValueError("resident payload is ambiguous")
    return PARTITION_STARTS[0] + offset


def resident_pair(base, volume_image):
    # Change one byte in the resident stream without reallocating its record.
    resident = Path("resident-overwrite.raw")
    changed_copy(base, resident, resident_offset(volume_image), b"M")
    changed_copy(resident, Path("resident-and-gap.raw"), GAP_OFFSET, GAP_DATA)


def corrupt_mft_pair(base, volume_image):
    with volume_image.open("rb") as stream:
        boot = stream.read(512)
        cluster_size = int.from_bytes(boot[11:13], "little") * boot[13]
        mft_offset = int.from_bytes(boot[48:56], "little") * cluster_size
        stream.seek(mft_offset)
        if stream.read(4) != b"FILE":
            raise ValueError("expected an MFT file record")
    changed_copy(base, Path("corrupt-mft.raw"), PARTITION_STARTS[0] + mft_offset, b"BAD!")


def overwrite_nonresident(base, name, image, start):
    content = image.read_bytes()
    offset = content.index(DATA)
    if content.find(DATA, offset + 1) != -1:
        raise ValueError(f"{name}: payload extent is ambiguous")
    # Overwrite three aligned disk blocks inside the allocated stream.
    # The stream size, allocation, and metadata bytes stay identical.
    aligned = ((offset + MIB - 1) // MIB) * MIB
    if aligned + 3 * MIB > offset + len(DATA):
        raise ValueError(f"{name}: overwrite does not fit in the payload")
    changed_copy(base, Path(f"{name}.raw"), start + aligned, b"B" * (3 * MIB))


def native_4k_pair():
    sector = 4096
    start = PARTITION_STARTS[0]
    partition = Path("native-4k.ntfs")
    volume(partition, start, sector, sector)
    run("ntfscp", partition, "resident.txt", "/resident.txt")
    run("ntfscp", partition, "payload.bin", "/nonresident.bin")

    base = Path("base-4k.raw")
    with base.open("wb") as stream:
        stream.truncate(134 * MIB)
    table = ("label: gpt\nunit: sectors\n\n"
             f"start={start // sector}, size={VOLUME_SIZE // sector}, "
             "type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7\n")
    run("sfdisk", "--sector-size", str(sector), base, input=table, text=True)
    with base.open("r+b") as stream, partition.open("rb") as source:
        stream.seek(start)
        shutil.copyfileobj(source, stream)

    overwrite_nonresident(base, "nonresident-4k", partition, start)

    for name, payload in (("nonresident-extension-4k", DATA + b"B" * MIB),
                          ("nonresident-truncation-4k", DATA[:2 * MIB])):
        modified_partition = Path(f"{name}.ntfs")
        shutil.copyfile(partition, modified_partition)
        modified_payload = Path(f"{name}.bin")
        modified_payload.write_bytes(payload)
        run("ntfscp", modified_partition, modified_payload, "/nonresident.bin")
        final = Path(f"{name}.raw")
        shutil.copyfile(base, final)
        with final.open("r+b") as stream, modified_partition.open("rb") as source:
            stream.seek(start)
            shutil.copyfileobj(source, stream)

    resident = Path("resident-overwrite-4k.raw")
    changed_copy(base, resident, resident_offset(partition), b"M")
    changed_copy(resident, Path("resident-and-gap-4k.raw"), GAP_OFFSET, GAP_DATA)


    # Corrupt the first 512-byte trailer inside an otherwise intact 4 KiB record.
    with partition.open("rb") as stream:
        boot = stream.read(512)
        mft_offset = int.from_bytes(boot[48:56], "little") * sector * boot[13]
        stream.seek(mft_offset)
        record = stream.read(sector)
    usa_offset = int.from_bytes(record[4:6], "little")
    if record[:4] != b"FILE" or record[510:512] != record[usa_offset:usa_offset + 2]:
        raise ValueError("expected an intact update sequence in the first MFT record")
    changed_copy(base, Path("corrupt-usa-4k.raw"), start + mft_offset + 510,
                 bytes((record[510] ^ 1, record[511])))


def main():
    first, second = Path("first.ntfs"), Path("second.ntfs")
    volume(first, PARTITION_STARTS[0], 4096)
    volume(second, PARTITION_STARTS[1], 65536)
    Path("resident.txt").write_bytes(RESIDENT_DATA)
    Path("payload.bin").write_bytes(DATA)
    run("ntfscp", first, "resident.txt", "/resident.txt")
    run("ntfscp", "-N", "audit", first, "payload.bin", "/resident.txt")
    run("ntfscp", second, "payload.bin", "/other.bin")

    base = Path("base.raw")
    with base.open("wb") as stream:
        stream.truncate(134 * MIB)
    basic_data = "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7"
    table = "label: gpt\nunit: sectors\n\n"
    for start in PARTITION_STARTS:
        table += f"start={start // 512}, size={VOLUME_SIZE // 512}, type={basic_data}\n"
    run("sfdisk", base, input=table, text=True)

    streams = (("named-stream", first, PARTITION_STARTS[0]),
               ("nonresident-64k", second, PARTITION_STARTS[1]))
    with base.open("r+b") as stream:
        for _, image, start in streams:
            stream.seek(start)
            with image.open("rb") as partition:
                shutil.copyfileobj(partition, stream)

    resident_pair(base, first)
    corrupt_mft_pair(base, first)

    for name, image, start in streams:
        overwrite_nonresident(base, name, image, start)
    changed_copy(base, Path("partition-gap.raw"), GAP_OFFSET, GAP_DATA)


if __name__ == "__main__":
    if sys.argv[1:] == ["--native-4k"]:
        native_4k_pair()
    else:
        main()
