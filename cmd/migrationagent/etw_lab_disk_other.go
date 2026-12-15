//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
)

func captureLabWholeDisk(ctx context.Context, volume, output string, allocation, progress bool, stdout, stderr io.Writer) error {
	return errors.New("lab whole-disk capture requires Windows")
}
