// Package replication copies volume images and creates and applies block deltas.
package replication

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const blockSize = 1 << 20

var deltaMagic = [8]byte{'M', 'A', 'W', 'D', 'L', 'T', '0', '1'}

type Image interface {
	io.ReaderAt
	Size() int64
}

type DeltaStats struct {
	Size          int64 `json:"size"`
	ChangedBlocks int64 `json:"changedBlocks"`
	ChangedBytes  int64 `json:"changedBytes"`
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
	size := base.Size()
	if size <= 0 || size != current.Size() {
		return DeltaStats{}, errors.New("base and current images must have the same positive size")
	}
	header := deltaHeader{Magic: deltaMagic, Size: size}
	if err := binary.Write(dst, binary.LittleEndian, header); err != nil {
		return DeltaStats{}, err
	}

	stats := DeltaStats{Size: size}
	baseHash, finalHash := sha256.New(), sha256.New()
	currentData := make([]byte, blockSize)
	err := scan(ctx, base, func(offset int64, original []byte) error {
		revised := currentData[:len(original)]
		if err := readBlock(current, revised, offset); err != nil {
			return err
		}
		baseHash.Write(original)
		finalHash.Write(revised)
		if bytes.Equal(original, revised) {
			return nil
		}
		if err := binary.Write(dst, binary.LittleEndian, offset); err != nil {
			return err
		}
		if _, err := dst.Write(revised); err != nil {
			return err
		}
		stats.ChangedBlocks++
		stats.ChangedBytes += int64(len(revised))
		return nil
	})
	if err != nil {
		return DeltaStats{}, err
	}

	copy(header.Base[:], baseHash.Sum(nil))
	copy(header.Final[:], finalHash.Sum(nil))
	if _, err := dst.Seek(0, io.SeekStart); err != nil {
		return DeltaStats{}, err
	}
	return stats, binary.Write(dst, binary.LittleEndian, header)
}

func Apply(ctx context.Context, dst io.Writer, base Image, delta io.Reader) error {
	var header deltaHeader
	if err := binary.Read(delta, binary.LittleEndian, &header); err != nil {
		return fmt.Errorf("read delta header: %w", err)
	}
	if header.Magic != deltaMagic || header.Size <= 0 || header.Size != base.Size() {
		return errors.New("invalid delta format or incompatible base size")
	}

	next, err := readOffset(delta, -1, header.Size)
	if err != nil {
		return err
	}
	baseHash, finalHash := sha256.New(), sha256.New()
	err = scan(ctx, base, func(offset int64, data []byte) error {
		baseHash.Write(data)
		if offset == next {
			if _, err := io.ReadFull(delta, data); err != nil {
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
		return err
	}
	if !bytes.Equal(header.Base[:], baseHash.Sum(nil)) {
		return errors.New("base image SHA-256 does not match the delta")
	}
	if !bytes.Equal(header.Final[:], finalHash.Sum(nil)) {
		return errors.New("final image SHA-256 does not match the delta")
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
