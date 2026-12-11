//go:build windows && (amd64 || arm64)

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"
)

func TestETWNativeHeaderLayout(t *testing.T) {
	var log etwNativeLogfile
	var header etwNativeLogHeader
	if unsafe.Sizeof(log) != 448 || unsafe.Offsetof(log.Header) != 120 || unsafe.Offsetof(log.BufferCallback) != 400 ||
		unsafe.Sizeof(header) != 280 || unsafe.Offsetof(header.EventsLost) != 48 ||
		unsafe.Offsetof(header.StartTime) != 264 || unsafe.Offsetof(header.BuffersLost) != 276 {
		t.Fatalf("Windows SDK layout mismatch: logfile=%d header=%d", unsafe.Sizeof(log), unsafe.Sizeof(header))
	}
}

func TestETWNativeHeaderRejectsInvalidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-trace.etl")
	if err := os.WriteFile(path, []byte("not an ETL"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readETWTraceMetadata(path); err == nil {
		t.Fatal("accepted an invalid ETL as finalized with zero losses")
	}
}

// Opt-in integration check against a preserved, finalized laboratory trace.
// This only reads the ETL; it never creates or stops an ETW session.
func TestETWNativeHeaderCapturedTrace(t *testing.T) {
	path := os.Getenv("MIGRATION_ETW_TEST_TRACE")
	if path == "" {
		t.Skip("set MIGRATION_ETW_TEST_TRACE to a finalized ETL")
	}
	m, err := readETWTraceMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("finalized ETL: %+v", m)
}

// Some truncated ETLs still export successfully through Get-WinEvent. Require
// rejection before map publication, including removal of a complete buffer.
func TestETWTruncatedTraceCannotPublishCandidates(t *testing.T) {
	path := os.Getenv("MIGRATION_ETW_TEST_TRACE")
	if path == "" {
		t.Skip("set MIGRATION_ETW_TEST_TRACE to a finalized ETL")
	}
	m, err := readETWTraceMetadata(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{1, int(m.BufferSize)} {
		t.Run(fmt.Sprintf("remove-%d", cut), func(t *testing.T) {
			if len(data) <= cut {
				t.Fatal("fixture needs at least two buffers")
			}
			dir := t.TempDir()
			trace, output := filepath.Join(dir, "truncated.etl"), filepath.Join(dir, "map.json")
			if err := os.WriteFile(trace, data[:len(data)-cut], 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readETWTraceMetadata(trace); err == nil || !strings.Contains(err.Error(), "ETL file size") {
				t.Fatalf("truncated ETL accepted or wrong rejection: %v", err)
			}
			manifest := filepath.Join(filepath.Dir(path), "disk.json")
			if err := buildETWMap(context.Background(), trace, manifest, output); err == nil || !strings.Contains(err.Error(), "ETL file size") {
				t.Fatalf("candidate export accepted or wrong rejection: %v", err)
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("candidate map published: %v", err)
			}
		})
	}
}
