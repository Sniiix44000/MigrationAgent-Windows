//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
)

func captureSystem(context.Context, io.Writer, io.Writer, string, string) error {
	return errors.New("system disk capture requires Windows")
}
