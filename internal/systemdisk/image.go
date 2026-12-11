package systemdisk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"migrationagent-windows/internal/replication"
)

// CompareDiskIdentity allows GPT changes on the same disk without accepting
// a replacement disk or geometry that is incompatible with the verified base.
func CompareDiskIdentity(base, source Layout) error {
	if base.DiskBytes != source.DiskBytes || base.SectorSize != source.SectorSize {
		return errors.New("source disk geometry differs from the verified base")
	}
	if base.diskGUID == ([16]byte{}) || base.diskGUID != source.diskGUID {
		return errors.New("source GPT disk identity differs from the verified base")
	}
	return nil
}

// ComparePreservedRegions rejects a partition delta that would leave older GPT
// or boot partition content in the reconstructed disk.
func ComparePreservedRegions(ctx context.Context, base Image, baseLayout Layout, disk Image, layout Layout, number int) error {
	if baseLayout.SectorSize != layout.SectorSize || baseLayout.DiskBytes != layout.DiskBytes ||
		!slices.Equal(baseLayout.metadata, layout.metadata) || !slices.Equal(baseLayout.Partitions, layout.Partitions) {
		return errors.New("system disk layout changed; capture a new base")
	}
	regions := slices.Clone(layout.metadata)
	for _, partition := range layout.Partitions {
		if partition.Number != number {
			regions = append(regions, region{offset: partition.Offset, size: partition.Size})
		}
	}
	left, right := make([]byte, 4<<20), make([]byte, 4<<20)
	for _, region := range regions {
		for offset, remaining := region.offset, region.size; remaining > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			size := min(int64(len(left)), remaining)
			if err := readAt(base, left[:size], offset); err != nil {
				return err
			}
			if err := readAt(disk, right[:size], offset); err != nil {
				return err
			}
			if !bytes.Equal(left[:size], right[:size]) {
				return fmt.Errorf("system disk data outside the Windows partition changed at byte %d; capture a new base", offset)
			}
			offset += size
			remaining -= size
		}
	}
	return ctx.Err()
}

func Extract(ctx context.Context, dst *os.File, disk Image, layout Layout, number int) error {
	partition, err := layout.Partition(number)
	if err != nil {
		return err
	}
	copier := newCopier()
	if err := copier.copy(ctx, dst, 0, disk, partition.Offset, partition.Size); err != nil {
		return err
	}
	return dst.Truncate(partition.Size)
}

func PartitionSHA256(ctx context.Context, disk Image, layout Layout, number int) ([sha256.Size]byte, error) {
	partition, err := layout.Partition(number)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return hashPartition(ctx, disk, partition, make([]byte, 4<<20))
}

func hashPartition(ctx context.Context, disk Image, partition Partition, buffer []byte) ([sha256.Size]byte, error) {
	hash := sha256.New()
	for offset, end := partition.Offset, partition.Offset+partition.Size; offset < end; {
		if err := ctx.Err(); err != nil {
			return [sha256.Size]byte{}, err
		}
		size := min(int64(len(buffer)), end-offset)
		if err := readAt(disk, buffer[:size], offset); err != nil {
			return [sha256.Size]byte{}, err
		}
		hash.Write(buffer[:size])
		offset += size
	}
	return [sha256.Size]byte(hash.Sum(nil)), ctx.Err()
}

func Assemble(ctx context.Context, dst *os.File, disk Image, layout Layout, number int, replacement Image) error {
	partition, _, err := replacementBase(disk, layout, number, replacement)
	if err != nil {
		return err
	}
	return rebuild(ctx, dst, disk, layout, partition, func(c copier) error {
		return c.copy(ctx, dst, partition.Offset, replacement, 0, partition.Size)
	})
}

func Delta(ctx context.Context, dst io.WriteSeeker, disk Image, layout Layout, number int, replacement Image) (replication.DeltaStats, error) {
	partition, base, err := replacementBase(disk, layout, number, replacement)
	if err != nil {
		return replication.DeltaStats{}, err
	}
	return replication.Delta(ctx, dst, base, io.NewSectionReader(replacement, 0, partition.Size))
}

func Apply(ctx context.Context, dst *os.File, disk Image, layout Layout, number int, delta io.Reader) error {
	partition, err := windowsPartition(layout, number)
	if err != nil {
		return err
	}
	serial, err := ntfsSerial(disk, partition.Offset, layout.SectorSize)
	if err != nil {
		return fmt.Errorf("template partition: %w", err)
	}
	original := io.NewSectionReader(disk, partition.Offset, partition.Size)
	err = rebuild(ctx, dst, disk, layout, partition, func(c copier) error {
		target := &sparseWriter{file: dst, offset: partition.Offset, zero: c.zero}
		return replication.Apply(ctx, target, original, delta)
	})
	if err != nil {
		return err
	}
	replaced, err := ntfsSerial(dst, partition.Offset, layout.SectorSize)
	if err != nil {
		return fmt.Errorf("reconstructed partition: %w", err)
	}
	if serial != replaced {
		return errors.New("delta changed the NTFS volume serial")
	}
	return nil
}

func windowsPartition(layout Layout, number int) (Partition, error) {
	partition, err := layout.Partition(number)
	if err != nil {
		return Partition{}, err
	}
	if partition.Kind != "basic-data" {
		return Partition{}, errors.New("select a GPT basic data partition")
	}
	efi := 0
	for _, entry := range layout.Partitions {
		if entry.Kind == "efi" {
			efi++
		}
	}
	if efi != 1 {
		return Partition{}, errors.New("a Windows UEFI image requires exactly one EFI system partition")
	}
	return partition, nil
}

func replacementBase(disk Image, layout Layout, number int, replacement Image) (Partition, *io.SectionReader, error) {
	partition, err := windowsPartition(layout, number)
	if err != nil {
		return Partition{}, nil, err
	}
	if partition.Size != replacement.Size() {
		return Partition{}, nil, errors.New("replacement image must match the template partition size")
	}
	original, err := ntfsSerial(disk, partition.Offset, layout.SectorSize)
	if err != nil {
		return Partition{}, nil, fmt.Errorf("template partition: %w", err)
	}
	replaced, err := ntfsSerial(replacement, 0, layout.SectorSize)
	if err != nil {
		return Partition{}, nil, fmt.Errorf("replacement: %w", err)
	}
	if original != replaced {
		return Partition{}, nil, errors.New("replacement NTFS volume serial does not match the template")
	}
	return partition, io.NewSectionReader(disk, partition.Offset, partition.Size), nil
}

func rebuild(ctx context.Context, dst *os.File, disk Image, layout Layout, partition Partition, replace func(copier) error) error {
	copier := newCopier()
	for _, meta := range layout.metadata {
		if err := copier.copy(ctx, dst, meta.offset, disk, meta.offset, meta.size); err != nil {
			return fmt.Errorf("copy GPT metadata: %w", err)
		}
	}
	for _, entry := range layout.Partitions {
		if entry.Number == partition.Number {
			if err := replace(copier); err != nil {
				return fmt.Errorf("replace partition %d: %w", entry.Number, err)
			}
			continue
		}
		if err := copier.copy(ctx, dst, entry.Offset, disk, entry.Offset, entry.Size); err != nil {
			return fmt.Errorf("copy partition %d: %w", entry.Number, err)
		}
	}
	return dst.Truncate(layout.DiskBytes)
}

type sparseWriter struct {
	file   *os.File
	offset int64
	zero   []byte
}

func (w *sparseWriter) Write(data []byte) (int, error) {
	if len(data) > len(w.zero) || !bytes.Equal(data, w.zero[:len(data)]) {
		n, err := w.file.WriteAt(data, w.offset)
		w.offset += int64(n)
		return n, err
	}
	w.offset += int64(len(data))
	return len(data), nil
}

func ntfsSerial(image io.ReaderAt, offset int64, sector uint32) ([8]byte, error) {
	boot := make([]byte, sector)
	if err := readAt(image, boot, offset); err != nil {
		return [8]byte{}, err
	}
	serial := [8]byte(boot[72:80])
	if string(boot[3:11]) != "NTFS    " || binary.LittleEndian.Uint16(boot[11:13]) != uint16(sector) ||
		boot[510] != 0x55 || boot[511] != 0xaa || serial == ([8]byte{}) {
		return [8]byte{}, errors.New("invalid NTFS boot sector or sector size")
	}
	return serial, nil
}

type copier struct {
	data []byte
	zero []byte
}

func newCopier() copier {
	const chunk = 4 << 20
	return copier{data: make([]byte, chunk), zero: make([]byte, chunk)}
}

func (c copier) copy(ctx context.Context, dst *os.File, dstOffset int64, src Image, srcOffset, size int64) error {
	for copied := int64(0); copied < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		length := min(int64(len(c.data)), size-copied)
		data := c.data[:length]
		if err := readAt(src, data, srcOffset+copied); err != nil {
			return err
		}
		if !bytes.Equal(data, c.zero[:length]) {
			if _, err := dst.WriteAt(data, dstOffset+copied); err != nil {
				return err
			}
		}
		copied += length
	}
	return ctx.Err()
}
