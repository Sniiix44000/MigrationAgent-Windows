package main

import "testing"

func validETWTraceMetadata() etwTraceMetadata {
	return etwTraceMetadata{
		Source: "OpenTraceW/TRACE_LOGFILE_HEADER", BuffersWritten: 8, BufferSize: 65536, FileSize: 8 * 65536,
		StartUTC: "2026-12-09T11:04:00Z", EndUTC: "2026-12-09T11:06:00Z",
	}
}

func TestETWLegacyTraceCannotQualify(t *testing.T) {
	for _, missing := range []string{"header", "length"} {
		t.Run(missing, func(t *testing.T) {
			m := validETWMap()
			if missing == "header" {
				m.TraceHeader = nil
			} else {
				m.TraceHeader.BufferSize, m.TraceHeader.FileSize = 0, 0
			}
			if reason := validateETWMap(m, m.DiskID, m.BaseSnapshot, m.FinalSnapshot); reason == "" {
				t.Fatal("legacy trace qualified without physical length evidence")
			}
			if reason := validateETWMapStructure(m, m.DiskID, m.BaseSnapshot, m.FinalSnapshot); reason != "" {
				t.Fatalf("legacy laboratory replay rejected: %s", reason)
			}
		})
	}
}

func TestETWTraceMetadataRequiresFinalizedSession(t *testing.T) {
	for _, name := range []string{"valid", "missing-source", "missing-end", "reversed", "empty"} {
		t.Run(name, func(t *testing.T) {
			m := validETWTraceMetadata()
			switch name {
			case "missing-source":
				m.Source = ""
			case "missing-end":
				m.EndUTC = ""
			case "reversed":
				m.EndUTC = m.StartUTC
			case "empty":
				m.BuffersWritten = 0
			}
			if err := validateETWTraceMetadata(m); (err == nil) != (name == "valid") {
				t.Fatalf("metadata validation: %v", err)
			}
		})
	}
}

func TestETWHeaderLossCountersBlockQualification(t *testing.T) {
	for _, name := range []string{"no-loss", "lost-event", "lost-buffer", "inconsistent"} {
		t.Run(name, func(t *testing.T) {
			m := validETWMap()
			header := validETWTraceMetadata()
			switch name {
			case "lost-event":
				header.EventsLost, m.EventsLost = 3, 3
			case "lost-buffer":
				header.BuffersLost, m.BuffersLost = 1, 1
			case "inconsistent":
				header.EventsLost = 7
			}
			m.TraceHeader = &header
			reason := validateETWMap(m, m.DiskID, m.BaseSnapshot, m.FinalSnapshot)
			if (reason == "") != (name == "no-loss") {
				t.Fatalf("qualification reason: %q", reason)
			}
		})
	}
}

func TestETWTraceFileSizeRejectsTruncationAndUnsupportedModes(t *testing.T) {
	for _, test := range []struct {
		name                    string
		bufferSize, count, mode uint32
		size                    int64
		valid                   bool
	}{
		{"default sequential", 65536, 146, 0, 9568256, true},
		{"explicit sequential", 65536, 146, 1, 9568256, true},
		{"preallocated finalized", 65536, 146, 0x21, 9568256, true},
		{"one byte missing", 65536, 146, 0, 9568255, false},
		{"whole buffer missing", 65536, 146, 0, 9502720, false},
		{"trailing byte", 65536, 146, 0, 9568257, false},
		{"empty buffer size", 0, 146, 0, 9568256, false},
		{"empty count", 65536, 0, 0, 9568256, false},
		{"negative size", 65536, 146, 0, -1, false},
		{"uint32 product overflow", 65536, 65537, 0, 4295032832, true},
		{"product above int64", ^uint32(0), ^uint32(0), 0, 1, false},
		{"circular", 65536, 146, 2, 9568256, false},
		{"append", 65536, 146, 4, 9568256, false},
		{"rotated", 65536, 146, 8, 9568256, false},
		{"memory", 65536, 146, 0x400, 9568256, false},
		{"relogged", 65536, 146, 0x10000, 9568256, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateETWTraceFileSize(test.bufferSize, test.count, test.mode, test.size); (err == nil) != test.valid {
				t.Fatalf("file size validation: %v, valid=%v", err, test.valid)
			}
		})
	}
}

func TestETWTraceMetadataChecksRecordedFileSize(t *testing.T) {
	m := validETWTraceMetadata()
	m.BufferSize, m.FileSize = 65536, 8*65536
	if err := validateETWTraceMetadata(m); err != nil {
		t.Fatal(err)
	}
	m.FileSize--
	if err := validateETWTraceMetadata(m); err == nil {
		t.Fatal("accepted inconsistent physical trace length")
	}
}
