// Package blockreader defines read-only access to a block address space.
package blockreader

import (
	"context"
	"io"
)

// Reader follows io.ReaderAt semantics, including parallel calls and short reads.
// Size and offsets are in bytes. Alignment is the required multiple for offsets
// and buffer lengths (1 for unrestricted reads). Close follows all active reads.
type Reader interface {
	io.ReaderAt
	io.Closer
	Size() int64
	Alignment() uint32
}

// Opener opens a snapshot device path for reading. The caller keeps the owning
// snapshot set alive until the reader is closed.
type Opener interface {
	Open(ctx context.Context, snapshotDevicePath string) (Reader, error)
}
