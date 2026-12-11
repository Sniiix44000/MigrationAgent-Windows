//go:build !windows || (!amd64 && !arm64)

package main

import "errors"

func readETWTraceMetadata(path string) (etwTraceMetadata, error) {
	return etwTraceMetadata{}, errors.New("ETL header reading requires 64-bit Windows")
}
