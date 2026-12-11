package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Replays a stopped, existing ETL. It never starts ETW, VSS, or source writes.
func TestETWExportExistingTraceUTC(t *testing.T) {
	trace := os.Getenv("MIGRATION_ETW_TEST_TRACE")
	if trace == "" {
		t.Skip("set MIGRATION_ETW_TEST_TRACE to replay a finalized ETL")
	}
	manifest := filepath.Join(filepath.Dir(trace), "disk.json")
	if _, err := os.Stat(manifest); err != nil {
		t.Skip("disk.json must accompany the trace for this integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// An apostrophe and wildcard characters in the input path exercise
	// literal PowerShell path handling without treating user paths as code.
	dir := t.TempDir()
	alias := filepath.Join(dir, "trace [$it's].etl")
	if err := os.Link(trace, alias); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "map.json")
	if err := buildETWMap(ctx, alias, manifest, output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var m etwQualificationMap
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.EventTimeSource != "Get-WinEvent/ETL/ToXml" || m.TraceHeader == nil || m.IdentityVerified || m.Complete || m.EventsSeen == 0 {
		t.Fatalf("unexpected replay: %+v", m)
	}
	first, _ := time.Parse(time.RFC3339Nano, m.StartUTC)
	last, _ := time.Parse(time.RFC3339Nano, m.EndUTC)
	if err := validateETWEventWindow(first, last, *m.TraceHeader); err != nil {
		t.Fatal(err)
	}
}
