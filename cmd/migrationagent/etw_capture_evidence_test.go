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
)

func validETWCaptureEvidence() (etwCaptureEvidence, etwQualificationMap, etwComparisonGeometry) {
	m := validETWMap()
	m.IdentityVerified, m.Complete = false, false
	m.TraceHeader = &etwTraceMetadata{Source: "OpenTraceW/TRACE_LOGFILE_HEADER", StartUTC: "2026-12-03T10:00:01Z", EndUTC: "2026-12-03T10:00:10Z", BuffersWritten: 5}
	m.StartUTC, m.EndUTC = "2026-12-03T10:00:01Z", "2026-12-03T10:00:10Z"
	g := etwComparisonGeometry{DiskOffset: 1 << 20, Size: 1 << 20}
	e := etwCaptureEvidence{SchemaVersion: 1, ComputerName: "LAB", SessionName: "lab-session", Phase: "comparison-completed",
		BaseStartedUTC: "2026-12-03T10:00:03Z", BaseCompletedUTC: "2026-12-03T10:00:04Z",
		FinalStartedUTC: "2026-12-03T10:00:07Z", FinalCompletedUTC: "2026-12-03T10:00:08Z", TraceStoppedUTC: "2026-12-03T10:00:11Z"}
	e.BaseCapture.Size, e.BaseCapture.SnapshotID = g.Size, m.BaseSnapshot
	e.FinalCapture.Size, e.FinalCapture.SnapshotID = g.Size, m.FinalSnapshot
	diskNumber := int64(1)
	stages := []string{"before-trace", "before-base-capture", "after-base-capture", "before-final-capture", "after-final-capture", "after-trace"}
	seconds := []int{0, 2, 5, 6, 9, 12}
	for i, stage := range stages {
		e.Observations = append(e.Observations, etwCaptureObservation{
			Stage: stage, ObservedUTC: fmt.Sprintf("2026-12-03T10:00:%02dZ", seconds[i]),
			DiskID: m.DiskID, DiskNumber: &diskNumber, DiskSize: m.DiskSize, SectorSize: 512,
			PartitionOffset: g.DiskOffset, PartitionSize: g.Size, PartitionNumber: 2,
			PartitionGUID: "partition-guid", VolumeID: "volume-guid", FileSystem: "NTFS", AllocationUnitSize: 4096,
		})
	}
	return e, m, g
}

func TestETWCaptureEvidenceChecks(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*etwCaptureEvidence, *etwQualificationMap, *etwComparisonGeometry)
	}{
		{"schema", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) { e.SchemaVersion++ }},
		{"failed collection", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Phase = "trace-stop-failed"
		}},
		{"missing observation", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations = e.Observations[:5]
		}},
		{"wrong stage", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[1].Stage = "after-base-capture"
		}},
		{"disk identity", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].DiskID = "other"
		}},
		{"trace computer differs", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) {
			m.ComputerName = "OTHER-HOST"
		}},
		{"trace disk number differs", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) {
			n := uint32(2)
			m.DiskNumber = &n
		}},
		{"disk number", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			n := int64(2)
			e.Observations[2].DiskNumber = &n
		}},
		{"missing disk number", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[0].DiskNumber = nil
		}},
		{"disk size", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].DiskSize++
		}},
		{"sector size", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].SectorSize = 4096
		}},
		{"partition offset", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].PartitionOffset++
		}},
		{"partition size", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].PartitionSize++
		}},
		{"partition number", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].PartitionNumber++
		}},
		{"partition GUID", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].PartitionGUID = "other"
		}},
		{"volume identity", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].VolumeID = "other"
		}},
		{"filesystem", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].FileSystem = "ReFS"
		}},
		{"clusters", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[2].AllocationUnitSize *= 2
		}},
		{"snapshot", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.FinalCapture.SnapshotID = e.BaseCapture.SnapshotID
		}},
		{"image size", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) { e.BaseCapture.Size-- }},
		{"observation time", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[1].ObservedUTC = "invalid"
		}},
		{"capture time", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.BaseStartedUTC = "invalid"
		}},
		{"capture chronology", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.FinalStartedUTC = e.BaseStartedUTC
		}},
		{"observation chronology", func(e *etwCaptureEvidence, _ *etwQualificationMap, _ *etwComparisonGeometry) {
			e.Observations[3].ObservedUTC = e.Observations[0].ObservedUTC
		}},
		{"missing native header", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) { m.TraceHeader = nil }},
		{"unfinalized header", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) {
			m.TraceHeader.BuffersWritten = 0
		}},
		{"trace starts too late", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) {
			m.TraceHeader.StartUTC = "2026-12-03T10:00:04Z"
		}},
		{"trace ends too early", func(_ *etwCaptureEvidence, m *etwQualificationMap, _ *etwComparisonGeometry) {
			m.TraceHeader.EndUTC = "2026-12-03T10:00:07Z"
		}},
		{"wrong geometry", func(_ *etwCaptureEvidence, _ *etwQualificationMap, g *etwComparisonGeometry) { g.DiskOffset++ }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e, m, g := validETWCaptureEvidence()
			test.mutate(&e, &m, &g)
			got, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
			if err == nil || got.Valid || len(got.Issues) == 0 {
				t.Fatalf("invalid evidence accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestETWCaptureEvidenceAcceptsMatchingTraceIdentity(t *testing.T) {
	e, m, g := validETWCaptureEvidence()
	n := uint32(1)
	m.DiskNumber = &n
	m.ComputerName = "lab"
	got, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
	if err != nil || !got.Valid {
		t.Fatalf("matching trace identity rejected: %+v, %v", got, err)
	}
}

func TestETWCaptureEvidenceRemainsLabOnly(t *testing.T) {
	e, m, g := validETWCaptureEvidence()
	// An XML clock offset must not be used to reject native capture timing or
	// silently discard writes. Keep it as a diagnostic warning.
	m.EndUTC = "2026-12-03T10:01:10Z"
	dir := t.TempDir()
	evidencePath, mapPath := filepath.Join(dir, "evidence.json"), filepath.Join(dir, "map.json")
	data, _ := json.Marshal(e)
	if err := os.WriteFile(evidencePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	assessment, err := assessETWCaptureEvidence(evidencePath, m, g)
	if err != nil || !assessment.Valid || !assessment.EndpointIdentityStable || !assessment.CaptureCallsWithinTrace || !assessment.SnapshotsMatch || len(assessment.Warnings) != 1 || assessment.ContinuousIdentity || assessment.VSSBoundaryVerified || assessment.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatalf("unexpected assessment: %+v, %v", assessment, err)
	}
	// Exercise actual image comparison and reject corrupted evidence even if
	// every modified block would otherwise be covered.
	m.Writes = []etwBlockRange{{Offset: 1 << 20, Length: 1 << 20}}
	encoded, _ := json.Marshal(m)
	if err := os.WriteFile(mapPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	base, current := filepath.Join(dir, "base.raw"), filepath.Join(dir, "current.raw")
	image := make([]byte, g.Size)
	if err := os.WriteFile(base, image, 0600); err != nil {
		t.Fatal(err)
	}
	image[0] = 1
	if err := os.WriteFile(current, image, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-lab-compare", "-base", base, "-current", current, "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot,
		"-partition-offset", "1048576", "-partition-size", "1048576", "-capture-evidence", evidencePath}
	for _, valid := range []bool{true, false} {
		if !valid {
			e.FinalCapture.SnapshotID = "wrong"
			data, _ = json.Marshal(e)
			if err := os.WriteFile(evidencePath, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		code := runETWQualification(context.Background(), args, &stdout, &stderr)
		var report etwQualificationReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("%v: %s %s", err, &stdout, &stderr)
		}
		if report.Qualified || report.CaptureEvidence == nil || report.CaptureEvidence.Valid != valid {
			t.Fatalf("evidence changed qualification: %+v", report)
		}
		if valid && (code != 0 || report.LabMatch == nil || !*report.LabMatch || len(report.QualificationBlockers) != 3) {
			t.Fatalf("valid replay failed: %d %+v", code, report)
		}
		if !valid && (code != 1 || report.Reason == "" || report.LabMatch != nil || report.Result.BaseBytesRead != 0) {
			t.Fatalf("invalid evidence did not prevent comparison: %d %+v", code, report)
		}
	}
}

func TestETWCaptureEvidenceModeAndJSON(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := runETWQualification(context.Background(), []string{"-capture-evidence", "unused"}, &out, &stderr); code != 2 {
		t.Fatalf("evidence accepted outside a lab partition comparison: %d", code)
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{} {}"), 0600); err != nil {
		t.Fatal(err)
	}
	_, m, g := validETWCaptureEvidence()
	if _, err := assessETWCaptureEvidence(path, m, g); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}

// Replaying a collector's persisted intermediate phase must fail before any
// RAW file is opened, even if stale fields from an earlier run are present.
func TestETWInterruptedCollectorPhasesRejectBeforeImageRead(t *testing.T) {
	for _, phase := range []string{"prepared", "tracing", "captures-completed", "capture-failed", "trace-stop-failed", "identity-watch-failed", "comparison-failed"} {
		t.Run(phase, func(t *testing.T) {
			e, m, g := validETWIdentityEvidence()
			e.Phase = phase
			m.Writes = []etwBlockRange{{Offset: g.DiskOffset, Length: g.Size}}
			dir := t.TempDir()
			mapPath, evidencePath := filepath.Join(dir, "map.json"), filepath.Join(dir, "evidence.json")
			mapData, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			evidenceData, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mapPath, mapData, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(evidencePath, evidenceData, 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-lab-compare", "-base", filepath.Join(dir, "absent-base.raw"), "-current", filepath.Join(dir, "absent-current.raw"), "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot, "-partition-offset", "1048576", "-partition-size", "1048576", "-capture-evidence", evidencePath}
			var out, stderr bytes.Buffer
			code := runETWQualification(context.Background(), args, &out, &stderr)
			var report etwQualificationReport
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatalf("decode: %v; stdout=%s stderr=%s", err, &out, &stderr)
			}
			if code != 1 || report.Qualified || report.LabMatch != nil || report.CaptureEvidence == nil || report.CaptureEvidence.Valid || report.CaptureEvidence.ContinuousIdentity || report.Result.BaseBytesRead != 0 || report.Result.CurrentBytesRead != 0 || !strings.Contains(report.Reason, "collector has not completed") {
				t.Fatalf("interrupted collector accepted: code=%d report=%+v stderr=%s", code, report, &stderr)
			}
		})
	}
}
