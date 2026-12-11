package main

import (
	"errors"
	"time"
)

// Correctly decoded events must lie within the finalized session. Do not repair
// an unexplained clock offset by subtracting a constant or filtering out writes.
func validateETWEventWindow(first, last time.Time, header etwTraceMetadata) error {
	if err := validateETWTraceMetadata(header); err != nil {
		return err
	}
	start, _ := time.Parse(time.RFC3339Nano, header.StartUTC)
	end, _ := time.Parse(time.RFC3339Nano, header.EndUTC)
	if first.IsZero() || last.IsZero() || last.Before(first) || first.Before(start) || last.After(end) {
		return errors.New("decoded Kernel-Disk event timestamps lie outside the finalized native ETL session; no candidate map was emitted")
	}
	return nil
}
