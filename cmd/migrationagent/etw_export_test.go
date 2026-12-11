package main

import (
	"testing"
	"time"
)

func TestETWEventWindowRejectsShiftAndTruncation(t *testing.T) {
	parse := func(value string) time.Time {
		result, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	header := etwTraceMetadata{Source: "OpenTraceW/TRACE_LOGFILE_HEADER", StartUTC: "2026-12-09T11:59:47Z", EndUTC: "2026-12-09T12:00:58Z", BuffersWritten: 191}
	start, end := parse(header.StartUTC), parse(header.EndUTC)
	for _, test := range []struct {
		name        string
		first, last time.Time
		valid       bool
	}{
		{"native UTC", start.Add(time.Second), end.Add(-time.Second), true},
		{"inclusive boundaries", start, end, true},
		{"tracerpt 60 second shift", start.Add(60 * time.Second), end.Add(60 * time.Second), false},
		{"before session", start.Add(-time.Nanosecond), end, false},
		{"after session", start, end.Add(time.Nanosecond), false},
		{"reversed", end, start, false},
		{"missing", time.Time{}, end, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateETWEventWindow(test.first, test.last, header); (err == nil) != test.valid {
				t.Fatalf("got %v, valid=%v", err, test.valid)
			}
		})
	}
}
