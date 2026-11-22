package systemdisk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"

	"migrationagent-windows/internal/replication"
)

type DirectTarget interface {
	Image
	io.WriterAt
	Sync() error
}

// ErrUnexpectedTargetSHA256 means the target partition did not have the required starting contents.
var ErrUnexpectedTargetSHA256 = errors.New("target partition SHA-256 differs from the expected starting SHA-256")

type DirectHashes struct {
	Final  *[sha256.Size]byte
	Target *[sha256.Size]byte
}

type DirectStats struct {
	PartitionBytes  int64  `json:"partitionBytes"`
	DeltaBytes      int64  `json:"deltaBytes"`
	PendingBytes    int64  `json:"pendingBytes"`
	WrittenBytes    int64  `json:"writtenBytes"`
	PreflightMillis int64  `json:"preflightMillis"`
	WriteMillis     int64  `json:"writeMillis"`
	SyncMillis      int64  `json:"syncMillis"`
	VerifyMillis    int64  `json:"verifyMillis"`
	VerifiedSHA256  string `json:"verifiedSha256,omitempty"`
}

// CheckDirect validates a candidate and estimates the bytes an apply would write.
func CheckDirect(ctx context.Context, target, disk Image, sector uint32, number int, delta Image, expected DirectHashes) (DirectStats, error) {
	var stats DirectStats
	err := processDirect(ctx, target, nil, disk, sector, number, delta, expected, &stats)
	return stats, err
}

// ApplyDirect requires an offline, exclusively opened target and stable reference
// and delta inputs. The target can already contain sectors from a previous attempt.
func ApplyDirect(ctx context.Context, target DirectTarget, disk Image, sector uint32, number int, delta Image, expected DirectHashes) (DirectStats, error) {
	var stats DirectStats
	err := processDirect(ctx, target, target, disk, sector, number, delta, expected, &stats)
	return stats, err
}

func processDirect(ctx context.Context, target Image, writer DirectTarget, disk Image, sector uint32, number int, delta Image, expected DirectHashes, stats *DirectStats) error {
	started := time.Now()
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
	stats.PartitionBytes = partition.Size
	stats.DeltaBytes = delta.Size()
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
	var plan directPlan
	defer plan.close()
	var startingHash hash.Hash
	if expected.Target != nil {
		startingHash = sha256.New()
	}
	inspect := func(offset int64, data []byte) error {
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
		if startingHash != nil {
			startingHash.Write(actual)
		}
		if bytes.Equal(actual, data) {
			return nil
		}
		if err := readAt(disk, before, offset); err != nil {
			return err
		}
		for start := 0; start < len(data); {
			end := start + int(sector)
			if bytes.Equal(actual[start:end], data[start:end]) {
				start = end
				continue
			}
			for pos := start; ; pos += int(sector) {
				if !bytes.Equal(actual[pos:end], before[pos:end]) {
					return fmt.Errorf("target sector matches neither reference nor final data at disk offset %d", offset+int64(pos))
				}
				next := end + int(sector)
				if end == len(data) || bytes.Equal(actual[end:next], data[end:next]) {
					break
				}
				end = next
			}
			stats.PendingBytes += int64(end - start)
			if writer != nil {
				if err := plan.add(offset+int64(start), data[start:end]); err != nil {
					return fmt.Errorf("stage sector range: %w", err)
				}
			}
			start = end
		}
		return nil
	}
	offset := partition.Offset
	expectedHash, err := replication.ApplyVerified(ctx, writeFunc(func(data []byte) (int, error) {
		if err := inspect(offset, data); err != nil {
			return 0, err
		}
		offset += int64(len(data))
		return len(data), nil
	}), base, io.NewSectionReader(delta, 0, delta.Size()))
	if err != nil {
		return fmt.Errorf("direct apply preflight: %w", err)
	}
	if expected.Final != nil && *expected.Final != expectedHash {
		return errors.New("validated delta SHA-256 differs from the expected partition SHA-256")
	}
	if startingHash != nil && !bytes.Equal(expected.Target[:], startingHash.Sum(nil)) {
		return ErrUnexpectedTargetSHA256
	}
	stats.PreflightMillis = time.Since(started).Milliseconds()
	if writer == nil {
		if stats.PendingBytes == 0 {
			stats.VerifiedSHA256 = fmt.Sprintf("%x", expectedHash)
		}
		return nil
	}

	started = time.Now()
	stats.WrittenBytes, err = plan.apply(ctx, writer, current)
	stats.WriteMillis = time.Since(started).Milliseconds()
	started = time.Now()
	syncErr := writer.Sync()
	stats.SyncMillis = time.Since(started).Milliseconds()
	if err := errors.Join(err, syncErr); err != nil {
		return fmt.Errorf("direct apply write or sync: %w", err)
	}
	started = time.Now()
	actual, err := hashPartition(ctx, target, partition, current)
	if err != nil {
		return err
	}
	if actual != expectedHash {
		return errors.New("target partition read-back SHA-256 does not match the delta")
	}
	stats.VerifyMillis = time.Since(started).Milliseconds()
	stats.VerifiedSHA256 = fmt.Sprintf("%x", actual)
	return nil
}

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(data []byte) (int, error) { return f(data) }
