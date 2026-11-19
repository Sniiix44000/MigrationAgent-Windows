//go:build !windows

package vss

import (
	"context"
	"errors"
	"io"
)

var errWindowsOnly = errors.New("VSS volume capture requires Windows")

type localProvider struct{}

func NewLocalProvider(io.Writer) Provider { return localProvider{} }

func VolumePathForDrive(string) (string, error) { return "", errWindowsOnly }

func VolumePathForDirectory(string) (string, error) { return "", errWindowsOnly }

func (localProvider) CreateSet(context.Context, []string) (SnapshotSet, error) {
	return nil, errWindowsOnly
}
