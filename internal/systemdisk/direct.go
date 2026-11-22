package systemdisk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"migrationagent-windows/internal/replication"
)

type DirectTarget interface {
	Image
	io.WriterAt
	Sync() error
}

// ApplyDirect requires an offline, exclusively opened target and stable reference
// and delta inputs. The target can already contain sectors from a previous attempt.
func ApplyDirect(ctx context.Context, target DirectTarget, disk Image, sector uint32, number int, delta Image) error {
	layout, err := ReadLayout(disk, sector)
	if err != nil {
		return err
	}
	if target.Size() != layout.DiskBytes {
		return errors.New("target and reference disk sizes differ")
	}
	partition, err := windowsPartition(layout, number)
	if err != nil {
		return err
	}
	serial, err := ntfsSerial(disk, partition.Offset, sector)
	if err != nil {
		return fmt.Errorf("reference partition: %w", err)
	}
	reference, current := make([]byte, 4<<20), make([]byte, 4<<20)
	checkRegion := func(offset, size int64) error {
		for end := offset + size; offset < end; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(int64(len(reference)), end-offset)
			if err := readAt(disk, reference[:n], offset); err != nil {
				return err
			}
			if err := readAt(target, current[:n], offset); err != nil {
				return err
			}
			if !bytes.Equal(reference[:n], current[:n]) {
				return fmt.Errorf("target differs from reference outside the selected partition at disk offset %d", offset)
			}
			offset += n
		}
		return nil
	}
	for _, metadata := range layout.metadata {
		if err := checkRegion(metadata.offset, metadata.size); err != nil {
			return err
		}
	}
	for _, entry := range layout.Partitions {
		if entry.Number != number {
			if err := checkRegion(entry.Offset, entry.Size); err != nil {
				return err
			}
		}
	}

	base := io.NewSectionReader(disk, partition.Offset, partition.Size)
	replay := func(visit func(int64, []byte) error) error {
		offset := partition.Offset
		return replication.Apply(ctx, writeFunc(func(data []byte) (int, error) {
			if err := visit(offset, data); err != nil {
				return 0, err
			}
			offset += int64(len(data))
			return len(data), nil
		}), base, io.NewSectionReader(delta, 0, delta.Size()))
	}
	err = replay(func(offset int64, data []byte) error {
		if offset == partition.Offset {
			finalSerial, err := ntfsSerial(bytes.NewReader(data), 0, sector)
			if err != nil || finalSerial != serial {
				return errors.New("delta changes the NTFS volume identity")
			}
		}
		before, actual := reference[:len(data)], current[:len(data)]
		if err := readAt(target, actual, offset); err != nil {
			return err
		}
		if bytes.Equal(actual, data) {
			return nil
		}
		if err := readAt(disk, before, offset); err != nil {
			return err
		}
		for start := 0; start < len(data); start += int(sector) {
			end := start + int(sector)
			if !bytes.Equal(actual[start:end], before[start:end]) && !bytes.Equal(actual[start:end], data[start:end]) {
				return fmt.Errorf("target sector matches neither reference nor final data at disk offset %d", offset+int64(start))
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("direct apply preflight: %w", err)
	}

	err = replay(func(offset int64, data []byte) error {
		actual := current[:len(data)]
		if err := readAt(target, actual, offset); err != nil {
			return err
		}
		if !bytes.Equal(actual, data) {
			n, err := target.WriteAt(data, offset)
			if err != nil {
				return err
			}
			if n != len(data) {
				return io.ErrShortWrite
			}
		}
		return nil
	})
	syncErr := target.Sync()
	if err := errors.Join(err, syncErr); err != nil {
		return fmt.Errorf("direct apply write or sync: %w", err)
	}
	return replay(func(offset int64, data []byte) error {
		actual := current[:len(data)]
		if err := readAt(target, actual, offset); err != nil {
			return err
		}
		if !bytes.Equal(actual, data) {
			return fmt.Errorf("target read-back differs at disk offset %d", offset)
		}
		return nil
	})
}

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(data []byte) (int, error) { return f(data) }
