package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"migrationagent-windows/internal/replication"
)

func waitLabCaptureInterruption(ctx context.Context, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("lab capture progress probe timed out without interruption")
	}
}

// labProgressWriter signals the first MiB actually accepted by the image
// writer. The exclusive marker belongs to this lab run and is not removed on
// interruption, so an external supervisor can distinguish progress from a
// merely created zero-length temporary file.
type labProgressWriter struct {
	writer    io.Writer
	marker    string
	bytes     int64
	marked    bool
	afterMark func() error
}

func (w *labProgressWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	if err != nil {
		return n, err
	}
	if n != len(p) {
		return n, io.ErrShortWrite
	}
	w.bytes += int64(n)
	if !w.marked && w.bytes >= 1<<20 {
		if err := os.Mkdir(w.marker, 0700); err != nil {
			return n, fmt.Errorf("create lab progress marker: %w", err)
		}
		w.marked = true
		if w.afterMark != nil {
			if err := w.afterMark(); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// labDiskView reads every disk byte. Only the NTFS partition is frozen by VSS;
// gaps, GPT and other partitions come from the physical handle. This composite
// is a lab reference, not an atomic VSS snapshot of an entire disk.
type labDiskView struct {
	disk, snapshot replication.Image
	offset, size   int64
}

func (v labDiskView) Size() int64 { return v.disk.Size() }

func (v labDiskView) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errors.New("negative lab disk offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if offset >= v.Size() {
		return 0, io.EOF
	}
	total := 0
	for len(p) > 0 && offset < v.Size() {
		source, sourceOffset, end := v.disk, offset, v.Size()
		if offset < v.offset {
			end = v.offset
		} else if offset < v.offset+v.size {
			source, sourceOffset, end = v.snapshot, offset-v.offset, v.offset+v.size
		}
		length := min(int64(len(p)), end-offset)
		n, err := source.ReadAt(p[:length], sourceOffset)
		total += n
		if n != int(length) {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return total, err
		}
		if err != nil && err != io.EOF {
			return total, err
		}
		p, offset = p[length:], offset+length
	}
	if len(p) != 0 {
		return total, io.EOF
	}
	return total, nil
}

func hashLabDiskOutside(ctx context.Context, disk replication.Image, offset, size int64) (string, error) {
	if offset < 0 || size <= 0 || offset > disk.Size() || size > disk.Size()-offset {
		return "", errors.New("lab partition lies outside disk")
	}
	hash := sha256.New()
	buffer := make([]byte, 4<<20)
	for _, region := range [][2]int64{{0, offset}, {offset + size, disk.Size()}} {
		for position := region[0]; position < region[1]; {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			length := min(int64(len(buffer)), region[1]-position)
			n, err := disk.ReadAt(buffer[:length], position)
			if n != int(length) {
				return "", fmt.Errorf("short read outside lab partition: %w", io.ErrUnexpectedEOF)
			}
			if err != nil && err != io.EOF {
				return "", err
			}
			hash.Write(buffer[:length])
			position += length
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
