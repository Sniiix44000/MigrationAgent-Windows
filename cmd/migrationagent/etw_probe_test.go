package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestETWProbeReportCLI(t *testing.T) {
	var capture etwProbeCapture
	disk, stopped := uint32(1), 0
	capture.SchemaVersion, capture.ComputerName = 1, "LAB"
	capture.LabDisk.Number, capture.LabDisk.Size = &disk, 1<<20
	capture.LabPartition.DiskNumber, capture.LabPartition.Offset, capture.LabPartition.Size = &disk, 16384, 1<<19
	capture.Capture.StopExitCode = &stopped
	probe := &capture.Capture.FixtureProbe
	probe.Phase, probe.StableExtents = "writes-completed", true
	probe.Bytes, probe.BytesPerCluster = 8192, 4096
	probe.ExtentCSV = []string{"VCN,Clusters,LCN,TierClass", "0x0,0x1,0x4", "0x1,0x1,0x1"}
	start := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	probe.Writes = []etwProbeWrite{{Offset: 2048, Length: 4096, StartedUTC: start, CompletedUTC: start.Add(time.Second)}}

	event := func(disk, offset, length int, timestamp time.Time) string {
		return fmt.Sprintf(`<Event xmlns="http://schemas.microsoft.com/win/2004/08/events/event"><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><Computer>lab</Computer><TimeCreated SystemTime="%s"/></System><EventData><Data Name="DiskNumber">%d</Data><Data Name="ByteOffset">%d</Data><Data Name="TransferSize">%d</Data></EventData></Event>`, timestamp.Format(time.RFC3339Nano), disk, offset, length)
	}
	partOne := event(1, 34816, 2048, start)
	partTwo := event(1, 20480, 2048, start.Add(time.Second))
	otherDisk := event(2, 20480, 2048, start)
	late := event(1, 20480, 2048, start.Add(2*time.Second))
	for _, test := range []struct {
		name    string
		partTwo string
		badHash bool
		want    int64
	}{
		{name: "full fragmented write", partTwo: partTwo, want: 4096},
		{name: "missing part", want: 2048},
		{name: "unrelated XML", partTwo: partTwo, badHash: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trace := "<Events>" + partOne + partOne + otherDisk + late + test.partTwo + "</Events>"
			capture.Capture.WritesXMLSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(trace)))
			if test.badHash {
				capture.Capture.WritesXMLSHA256 = strings.Repeat("0", 64)
			}
			data, err := json.Marshal(capture)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			report := filepath.Join(dir, "report.json")
			if err := os.WriteFile(report, append([]byte("\xef\xbb\xbf"), data...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, etwProbeXML), []byte(trace), 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := runETWQualification(context.Background(), []string{"-probe-report", report}, &stdout, &stderr)
			if test.badHash {
				if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "SHA-256") {
					t.Fatalf("code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
				}
				return
			}
			matched := test.want == probe.Writes[0].Length
			var result etwProbeResult
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("decode result: %v (stderr: %s)", err, &stderr)
			}
			if (code == 0) != matched || result.ProbeMatched != matched || len(result.Writes) != 1 || result.Writes[0].MatchedBytes != test.want {
				t.Fatalf("code=%d result=%+v stderr=%s", code, result, &stderr)
			}
		})
	}
}
