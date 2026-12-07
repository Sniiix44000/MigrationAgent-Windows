//go:build !windows

package replication

import (
	"context"
	"errors"
)

func ReadNTFSJournal(context.Context, string, *USNCheckpoint, int64) (USNReport, error) {
	return USNReport{}, errors.New("NTFS USN journal tracking is supported only on Windows")
}

func ReadNTFSFileExtents(context.Context, string, uint64) (FileExtentReport, error) {
	return FileExtentReport{}, errors.New("NTFS file extents are supported only on Windows")
}
