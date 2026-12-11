package main

import (
	"errors"
	"fmt"
	"time"
)

// etwTraceMetadata is read from the finalized ETL by the Windows API. It
// describes the session, not the event timestamp conversion performed by XML
// exporters, nor the continuity of the disk identity during that session.
type etwTraceMetadata struct {
	Source         string `json:"source"`
	StartUTC       string `json:"startUtc"`
	EndUTC         string `json:"endUtc"`
	EventsLost     uint64 `json:"eventsLost"`
	BuffersLost    uint64 `json:"buffersLost"`
	BuffersWritten uint32 `json:"buffersWritten"`
	LogFileMode    uint32 `json:"logFileMode"`
	BufferSize     uint32 `json:"bufferSize,omitempty"`
	FileSize       int64  `json:"fileSize,omitempty"`
}

func validateETWTraceMetadata(m etwTraceMetadata) error {
	start, e1 := time.Parse(time.RFC3339Nano, m.StartUTC)
	end, e2 := time.Parse(time.RFC3339Nano, m.EndUTC)
	if m.Source != "OpenTraceW/TRACE_LOGFILE_HEADER" || e1 != nil || e2 != nil || !start.Before(end) || m.BuffersWritten == 0 {
		return errors.New("ETL header does not describe a finalized session with written buffers")
	}
	// Legacy maps omit these fields. Do not retroactively claim that their
	// physical trace length was checked.
	if m.BufferSize != 0 || m.FileSize != 0 {
		return validateETWTraceFileSize(m.BufferSize, m.BuffersWritten, m.LogFileMode, m.FileSize)
	}
	return nil
}

func validateETWTraceFileSize(bufferSize, buffersWritten, mode uint32, size int64) error {
	// Only a single sequential file has the buffer-count/length relationship
	// used here. Circular, appended, rotated, memory and relogged traces need
	// separate continuity proofs. Mode NONE (0) is sequential without a limit.
	if mode&(0x2|0x4|0x8|0x400|0x10000) != 0 {
		return errors.New("ETL length verification requires a single sequential trace")
	}
	expected := uint64(bufferSize) * uint64(buffersWritten)
	if bufferSize == 0 || buffersWritten == 0 || size <= 0 || uint64(size) != expected {
		return fmt.Errorf("ETL file size %d does not match %d written buffers of %d bytes (expected %d); trace may be truncated or contain trailing data", size, buffersWritten, bufferSize, expected)
	}
	return nil
}
