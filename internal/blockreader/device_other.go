//go:build !windows

package blockreader

import (
	"context"
	"errors"
)

type snapshotOpener struct{}

func NewSnapshotOpener() Opener { return snapshotOpener{} }

func (snapshotOpener) Open(context.Context, string) (Reader, error) {
	return nil, errors.New("opening VSS snapshot devices requires Windows")
}
