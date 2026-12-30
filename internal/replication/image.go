// Package replication copies volume images and creates and applies block deltas.
package replication

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	BlockSize = 1 << 20
	blockSize = BlockSize
)

var (
	deltaMagicV1 = [8]byte{'M', 'A', 'W', 'D', 'L', 'T', '0', '1'}
	deltaMagicV2 = [8]byte{'M', 'A', 'W', 'D', 'L', 'T', '0', '2'}
)

type Image interface {
	io.ReaderAt
	Size() int64
}

type DeltaStats struct {
	StoredBytes      int64 `json:"storedBytes"`
	Size             int64 `json:"size"`
	ChangedBlocks    int64 `json:"changedBlocks"`
	ChangedBytes     int64 `json:"changedBytes"`
	BaseBytesRead    int64 `json:"baseBytesRead"`
	CurrentBytesRead int64 `json:"currentBytesRead"`
	ScanMilliseconds int64 `json:"scanMilliseconds"`
}

type VerifiedDelta struct {
	DeltaStats
	FinalSHA256 string `json:"finalSha256"`
}

type CBTStats struct {
	Size                   int64   `json:"size"`
	CandidateBlocks        int64   `json:"candidateBlocks"`
	ActualBlocks           int64   `json:"actualBlocks"`
	MatchedBlocks          int64   `json:"matchedBlocks"`
	MissedBlocks           int64   `json:"missedBlocks"`
	MissedBlockOffsets     []int64 `json:"missedBlockOffsets,omitempty"`
	MissedOffsetsTruncated bool    `json:"missedBlockOffsetsTruncated,omitempty"`
	FalsePositive          int64   `json:"falsePositiveBlocks"`
	BaseBytesRead          int64   `json:"baseBytesRead"`
	CurrentBytesRead       int64   `json:"currentBytesRead"`
	Matched                bool    `json:"matched"`
}

func validateCandidateBlocks(base, current Image, candidates []int64) (int64, error) {
	size := base.Size()
	if size <= 0 || size != current.Size() {
		return 0, errors.New("base and current images must have the same positive size")
	}
	for i, offset := range candidates {
		if offset < 0 || offset >= size || offset%blockSize != 0 ||
			(i > 0 && offset <= candidates[i-1]) {
			return 0, fmt.Errorf("invalid or unordered candidate block offset %d", offset)
		}
	}
	return size, nil
}

// FilterChangedCandidates returns candidates whose bytes differ and the bytes
// read from each image. It checks only the supplied offsets, so callers must
// audit coverage separately if the input candidates are unqualified.
func FilterChangedCandidates(ctx context.Context, base, current Image, candidates []int64) ([]int64, int64, error) {
	size, err := validateCandidateBlocks(base, current, candidates)
	if err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	changed := make([]int64, 0, len(candidates))
	var bytesRead int64
	baseData, currentData := make([]byte, blockSize), make([]byte, blockSize)
	for _, offset := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		length := min(int64(blockSize), size-offset)
		original, revised := baseData[:length], currentData[:length]
		if err := readBlock(base, original, offset); err != nil {
			return nil, 0, fmt.Errorf("read base candidate at %d: %w", offset, err)
		}
		if err := readBlock(current, revised, offset); err != nil {
			return nil, 0, fmt.Errorf("read current candidate at %d: %w", offset, err)
		}
		bytesRead += length
		if !bytes.Equal(original, revised) {
			changed = append(changed, offset)
		}
	}
	return changed, bytesRead, nil
}

// CompareChangedBlocks checks whether candidate block offsets cover every
// changed block in a complete image scan. Candidate offsets must be sorted,
// unique, aligned to the replication block size, and within the image.
func CompareChangedBlocks(ctx context.Context, base, current Image, candidates []int64) (CBTStats, error) {
	size, err := validateCandidateBlocks(base, current, candidates)
	if err != nil {
		return CBTStats{}, err
	}
	stats := CBTStats{Size: size, CandidateBlocks: int64(len(candidates))}
	candidateIndex := 0
	currentData := make([]byte, blockSize)
	err = scan(ctx, base, func(offset int64, original []byte) error {
		revised := currentData[:len(original)]
		if err := readBlock(current, revised, offset); err != nil {
			return err
		}
		stats.BaseBytesRead += int64(len(original))
		stats.CurrentBytesRead += int64(len(revised))
		candidate := candidateIndex < len(candidates) && candidates[candidateIndex] == offset
		if candidate {
			candidateIndex++
		}
		if bytes.Equal(original, revised) {
			if candidate {
				stats.FalsePositive++
			}
			return nil
		}
		stats.ActualBlocks++
		if candidate {
			stats.MatchedBlocks++
		} else {
			stats.MissedBlocks++
			// Bound diagnostic memory independently of disk size while retaining
			// the full missed count. Offsets are relative to the compared images.
			if len(stats.MissedBlockOffsets) < 1024 {
				stats.MissedBlockOffsets = append(stats.MissedBlockOffsets, offset)
			} else {
				stats.MissedOffsetsTruncated = true
			}
		}
		return nil
	})
	if err != nil {
		return CBTStats{}, err
	}
	stats.Matched = stats.MissedBlocks == 0
	return stats, nil
}

type deltaHeader struct {
	Magic [8]byte
	Size  int64
	Base  [sha256.Size]byte
	Final [sha256.Size]byte
}

func Copy(ctx context.Context, dst io.Writer, src Image) error {
	if src.Size() <= 0 {
		return errors.New("empty source image")
	}
	return scan(ctx, src, func(_ int64, data []byte) error {
		_, err := dst.Write(data)
		return err
	})
}

func Delta(ctx context.Context, dst io.WriteSeeker, base, current Image) (DeltaStats, error) {
	result, err := delta(ctx, dst, base, current, nil)
	return result.DeltaStats, err
}

// DeltaVerifiedBase checks the trusted generation hash during the scan.
// The caller must discard the output if verification fails.
func DeltaVerifiedBase(ctx context.Context, dst io.WriteSeeker, base, current Image, expected [sha256.Size]byte) (VerifiedDelta, error) {
	return delta(ctx, dst, base, current, &expected)
}

func delta(ctx context.Context, dst io.WriteSeeker, base, current Image, expected *[sha256.Size]byte) (VerifiedDelta, error) {
	size := base.Size()
	if size <= 0 || size != current.Size() {
		return VerifiedDelta{}, errors.New("base and current images must have the same positive size")
	}
	baseHash := sha256.New()
	baseData := make([]byte, blockSize)
	return writeDelta(ctx, dst, current, func(offset int64, revised []byte) (bool, error) {
		original := baseData[:len(revised)]
		if err := readBlock(base, original, offset); err != nil {
			return false, err
		}
		baseHash.Write(original)
		return !bytes.Equal(original, revised), nil
	}, func() ([sha256.Size]byte, error) {
		digest := [sha256.Size]byte(baseHash.Sum(nil))
		if expected != nil && digest != *expected {
			return digest, errors.New("base image SHA-256 does not match the verified generation")
		}
		return digest, nil
	}, size)
}

func writeDelta(ctx context.Context, dst io.WriteSeeker, current Image, changed func(int64, []byte) (bool, error), baseDigest func() ([sha256.Size]byte, error), baseBytes int64) (VerifiedDelta, error) {
	size := current.Size()
	header := deltaHeader{Magic: deltaMagicV2, Size: size}
	if err := binary.Write(dst, binary.LittleEndian, header); err != nil {
		return VerifiedDelta{}, err
	}

	stats := DeltaStats{Size: size, StoredBytes: int64(binary.Size(header)), BaseBytesRead: baseBytes}
	var compressed bytes.Buffer
	encoder, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return VerifiedDelta{}, err
	}
	finalHash := sha256.New()
	scanStarted := time.Now()
	err = scan(ctx, current, func(offset int64, revised []byte) error {
		different, err := changed(offset, revised)
		if err != nil {
			return err
		}
		stats.CurrentBytesRead += int64(len(revised))
		finalHash.Write(revised)
		if !different {
			return nil
		}
		if err := binary.Write(dst, binary.LittleEndian, offset); err != nil {
			return err
		}
		compressed.Reset()
		encoder.Reset(&compressed)
		_, writeErr := encoder.Write(revised)
		if err := errors.Join(writeErr, encoder.Close()); err != nil {
			return err
		}
		payload := revised
		var compressedLength uint32
		// A zero length marks an uncompressed block of the expected image length.
		if compressed.Len() < len(revised) {
			payload = compressed.Bytes()
			compressedLength = uint32(len(payload))
		}
		if err := binary.Write(dst, binary.LittleEndian, compressedLength); err != nil {
			return err
		}
		if _, err := dst.Write(payload); err != nil {
			return err
		}
		stats.StoredBytes += 8 + 4 + int64(len(payload))
		stats.ChangedBlocks++
		stats.ChangedBytes += int64(len(revised))
		return nil
	})
	if err != nil {
		return VerifiedDelta{}, err
	}
	stats.ScanMilliseconds = time.Since(scanStarted).Milliseconds()

	header.Base, err = baseDigest()
	if err != nil {
		return VerifiedDelta{}, err
	}
	copy(header.Final[:], finalHash.Sum(nil))
	if _, err := dst.Seek(0, io.SeekStart); err != nil {
		return VerifiedDelta{}, err
	}
	if err := binary.Write(dst, binary.LittleEndian, header); err != nil {
		return VerifiedDelta{}, err
	}
	return VerifiedDelta{DeltaStats: stats, FinalSHA256: hex.EncodeToString(header.Final[:])}, nil
}

func Apply(ctx context.Context, dst io.Writer, base Image, delta io.Reader) error {
	_, err := ApplyVerified(ctx, dst, base, delta)
	return err
}

// ApplyVerified reconstructs the image and returns its SHA-256 after validating
// the delta, the base image, and the reconstructed image.
// The writer may receive data before validation finishes.
func ApplyVerified(ctx context.Context, dst io.Writer, base Image, delta io.Reader) ([sha256.Size]byte, error) {
	var header deltaHeader
	if err := binary.Read(delta, binary.LittleEndian, &header); err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("read delta header: %w", err)
	}
	if (header.Magic != deltaMagicV1 && header.Magic != deltaMagicV2) || header.Size <= 0 || header.Size != base.Size() {
		return [sha256.Size]byte{}, errors.New("invalid delta format or incompatible base size")
	}

	next, err := readOffset(delta, -1, header.Size)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	baseHash, finalHash := sha256.New(), sha256.New()
	err = scan(ctx, base, func(offset int64, data []byte) error {
		baseHash.Write(data)
		if offset == next {
			if err := readDeltaBlock(delta, data, header.Magic == deltaMagicV2); err != nil {
				return fmt.Errorf("read delta block at %d: %w", offset, err)
			}
			next, err = readOffset(delta, offset, header.Size)
			if err != nil {
				return err
			}
		}
		finalHash.Write(data)
		_, err := dst.Write(data)
		return err
	})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	if !bytes.Equal(header.Base[:], baseHash.Sum(nil)) {
		return [sha256.Size]byte{}, errors.New("base image SHA-256 does not match the delta")
	}
	if !bytes.Equal(header.Final[:], finalHash.Sum(nil)) {
		return [sha256.Size]byte{}, errors.New("final image SHA-256 does not match the delta")
	}
	return header.Final, nil
}

func readDeltaBlock(delta io.Reader, data []byte, version2 bool) error {
	var compressedLength uint32
	if version2 {
		if err := binary.Read(delta, binary.LittleEndian, &compressedLength); err != nil {
			return err
		}
	}
	if compressedLength == 0 {
		_, err := io.ReadFull(delta, data)
		return err
	}
	if uint64(compressedLength) >= uint64(len(data)) {
		return errors.New("invalid compressed block length")
	}
	payload := make([]byte, compressedLength)
	if _, err := io.ReadFull(delta, payload); err != nil {
		return err
	}
	compressed := bytes.NewReader(payload)
	decoder, err := gzip.NewReader(compressed)
	if err != nil {
		return err
	}
	defer decoder.Close()
	decoder.Multistream(false)
	if _, err := io.ReadFull(decoder, data); err != nil {
		return err
	}
	// Read through the trailer to verify its checksum and require one member.
	var extra [1]byte
	if n, err := io.ReadFull(decoder, extra[:]); n != 0 || err != io.EOF || compressed.Len() != 0 {
		return errors.New("invalid compressed block size, checksum or trailer")
	}
	return nil
}

func readOffset(delta io.Reader, previous, size int64) (int64, error) {
	var offset int64
	err := binary.Read(delta, binary.LittleEndian, &offset)
	if errors.Is(err, io.EOF) {
		return -1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read delta offset: %w", err)
	}
	if offset <= previous || offset >= size || offset%blockSize != 0 {
		return 0, fmt.Errorf("invalid delta offset %d", offset)
	}
	return offset, nil
}

func scan(ctx context.Context, src Image, visit func(int64, []byte) error) error {
	buffer := make([]byte, blockSize)
	size := src.Size()
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		data := buffer[:min(int64(len(buffer)), size-offset)]
		if err := readBlock(src, data, offset); err != nil {
			return err
		}
		if err := visit(offset, data); err != nil {
			return err
		}
		offset += int64(len(data))
	}
	return ctx.Err()
}

func readBlock(src Image, data []byte, offset int64) error {
	n, err := src.ReadAt(data, offset)
	if n != len(data) {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("read image block at %d: %w", offset, err)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read image block at %d: %w", offset, err)
	}
	return nil
}
