//go:build !windows

package main

import (
	"context"
	"errors"
)

func exportETWEvents(ctx context.Context, etlPath, xmlPath string) error {
	return errors.New("ETL event export requires Windows")
}
