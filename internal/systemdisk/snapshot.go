package systemdisk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ValidateSnapshotBoot checks that a complete NTFS partition is available in VSS.
func ValidateSnapshotBoot(snapshot Image, partitionBytes int64, sector uint32) error {
	if (sector != 512 && sector != 4096) || snapshot.Size() != partitionBytes ||
		partitionBytes < 2*int64(sector) || partitionBytes%int64(sector) != 0 {
		return errors.New("VSS snapshot does not expose the full GPT partition")
	}
	primary := make([]byte, sector)
	if err := readAt(snapshot, primary, 0); err != nil {
		return err
	}
	if string(primary[3:11]) != "NTFS    " || primary[510] != 0x55 || primary[511] != 0xaa ||
		uint32(binary.LittleEndian.Uint16(primary[11:13])) != sector ||
		binary.LittleEndian.Uint64(primary[40:48]) != uint64(partitionBytes/int64(sector)-1) {
		return errors.New("NTFS boot sector does not match the GPT partition geometry")
	}
	backup := make([]byte, sector)
	if err := readAt(snapshot, backup, partitionBytes-int64(sector)); err != nil {
		return fmt.Errorf("read VSS backup boot sector: %w", err)
	}
	if !bytes.Equal(primary, backup) {
		return errors.New("VSS NTFS backup boot sector differs from the primary sector")
	}
	return nil
}

// CompleteNTFSSnapshot expands a filesystem view to the size of its reference
// GPT partition when the only omitted cluster contains padding and the NTFS
// backup boot sector. base starts at the partition, not the physical disk.
func CompleteNTFSSnapshot(base, snapshot Image, sector uint32) (Image, error) {
	if base.Size() == snapshot.Size() {
		return snapshot, nil
	}
	if (sector != 512 && sector != 4096) || snapshot.Size() < int64(sector) || base.Size() <= snapshot.Size() {
		return nil, errors.New("invalid NTFS snapshot or partition size")
	}
	primary := make([]byte, sector)
	reference := make([]byte, sector)
	if err := readAt(base, reference, 0); err != nil {
		return nil, fmt.Errorf("read reference NTFS boot sector: %w", err)
	}
	if err := readAt(snapshot, primary, 0); err != nil {
		return nil, fmt.Errorf("read snapshot NTFS boot sector: %w", err)
	}
	referenceSerial, err := ntfsSerial(bytes.NewReader(reference), 0, sector)
	if err != nil {
		return nil, fmt.Errorf("reference: %w", err)
	}
	snapshotSerial, err := ntfsSerial(bytes.NewReader(primary), 0, sector)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if referenceSerial != snapshotSerial {
		return nil, errors.New("snapshot NTFS volume differs from the reference")
	}

	// NTFS reports a count excluding the last, backup boot sector. The
	// filesystem view ends at the last complete allocation cluster.
	sectors := binary.LittleEndian.Uint64(primary[40:48])
	perCluster := uint64(primary[13])
	if perCluster == 0 || perCluster > 128 || perCluster&(perCluster-1) != 0 ||
		reference[13] != primary[13] || binary.LittleEndian.Uint64(reference[40:48]) != sectors ||
		base.Size()%int64(sector) != 0 || sectors != uint64(base.Size()/int64(sector)-1) ||
		snapshot.Size() != int64((sectors-sectors%perCluster)*uint64(sector)) ||
		base.Size()-snapshot.Size() != int64(perCluster*uint64(sector)) {
		return nil, errors.New("unsupported NTFS geometry at the end of the snapshot")
	}
	tail := make([]byte, base.Size()-snapshot.Size())
	if err := readAt(base, tail, snapshot.Size()); err != nil {
		return nil, fmt.Errorf("read reference partition tail: %w", err)
	}
	padding := tail[:len(tail)-int(sector)]
	backup := tail[len(padding):]
	if len(bytes.Trim(padding, "\x00")) != 0 || !bytes.Equal(backup, reference) {
		return nil, errors.New("reference tail does not contain zero padding and an exact NTFS backup boot sector")
	}

	// Preserve the tail layout and mirror the snapshot boot sector, so the
	// two copies represent the same point in time without reading the live disk.
	copy(backup, primary)
	return &completedSnapshot{head: snapshot, tail: tail}, nil
}

type completedSnapshot struct {
	head Image
	tail []byte
}

func (s *completedSnapshot) Size() int64 {
	return s.head.Size() + int64(len(s.tail))
}

func (s *completedSnapshot) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errors.New("negative snapshot read offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if offset >= s.Size() {
		return 0, io.EOF
	}
	n := 0
	if offset < s.head.Size() {
		length := min(int64(len(p)), s.head.Size()-offset)
		if err := readAt(s.head, p[:length], offset); err != nil {
			return 0, err
		}
		n = int(length)
		offset += length
	}
	if n < len(p) {
		n += copy(p[n:], s.tail[offset-s.head.Size():])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
