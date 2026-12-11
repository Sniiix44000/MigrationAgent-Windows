package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testETWDiskGUID = "{DA7486BA-6F12-45D5-B41C-2887A7D8B234}"

func validETWIdentityEvidence() (etwCaptureEvidence, etwQualificationMap, etwComparisonGeometry) {
	e, m, g := validETWCaptureEvidence()
	number := uint32(1)
	m.DiskNumber = &number
	m.ComputerName = e.ComputerName
	for i := range e.Observations {
		e.Observations[i].DiskGUID = testETWDiskGUID
	}
	identity := etwDeviceIdentity{DeviceType: 7, DiskNumber: 1, DiskSize: m.DiskSize, DiskGUID: testETWDiskGUID}
	e.IdentityWatch = &etwIdentityWatchReport{Version: 1, Source: etwIdentitySource, Phase: "completed", DiskID: m.DiskID, ComputerName: e.ComputerName,
		StartedUTC: "2026-12-03T10:00:00Z", CompletedUTC: "2026-12-03T10:00:12Z", Initial: identity, Final: identity, Unregistered: true}
	return e, m, g
}

func TestETWIdentityEvidenceBindsOneObservedDeviceLifetime(t *testing.T) {
	e, m, g := validETWIdentityEvidence()
	got, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
	if err != nil || !got.Valid || !got.ContinuousIdentity || got.IdentityScope == "" || got.VSSBoundaryVerified {
		t.Fatalf("assessment=%+v err=%v", got, err)
	}
	// Legacy endpoint-only evidence remains usable for lab coverage but cannot
	// acquire the stronger device lifetime guarantee retroactively.
	e.IdentityWatch = nil
	got, err = validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
	if err != nil || got.ContinuousIdentity {
		t.Fatalf("legacy endpoints upgraded: %+v %v", got, err)
	}
}

func TestETWIdentityEvidenceRejectsGapsChangesAndNotifications(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*etwCaptureEvidence, *etwQualificationMap)
	}{
		{"observer version", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Version++ }},
		{"wrong source", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Source = "polling" }},
		{"observer still running", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Phase = "watching" }},
		{"observer error", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Error = "device removed" }},
		{"not unregistered", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Unregistered = false }},
		{"PnP notification", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Notifications = 1 }},
		{"unaccounted callback", func(e *etwCaptureEvidence, _ *etwQualificationMap) {
			e.IdentityWatch.Events = []etwIdentityNotification{{Action: 2}}
		}},
		{"host mismatch", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.ComputerName = "OTHER" }},
		{"missing exported host", func(_ *etwCaptureEvidence, m *etwQualificationMap) { m.ComputerName = "" }},
		{"missing exported disk number", func(_ *etwCaptureEvidence, m *etwQualificationMap) { m.DiskNumber = nil }},
		{"disk number changed", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Final.DiskNumber++ }},
		{"disk size changed", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Final.DiskSize++ }},
		{"GUID changed", func(e *etwCaptureEvidence, _ *etwQualificationMap) {
			e.IdentityWatch.Final.DiskGUID = "{DA7486BA-6F12-45D5-B41C-2887A7D8B235}"
		}},
		{"wrong device type", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.Initial.DeviceType = 2 }},
		{"inventory GUID mismatch", func(e *etwCaptureEvidence, _ *etwQualificationMap) {
			e.Observations[3].DiskGUID = "{DA7486BA-6F12-45D5-B41C-2887A7D8B235}"
		}},
		{"started late", func(e *etwCaptureEvidence, _ *etwQualificationMap) {
			e.IdentityWatch.StartedUTC = "2026-12-03T10:00:02Z"
		}},
		{"stopped early", func(e *etwCaptureEvidence, _ *etwQualificationMap) {
			e.IdentityWatch.CompletedUTC = "2026-12-03T10:00:09Z"
		}},
		{"invalid observer time", func(e *etwCaptureEvidence, _ *etwQualificationMap) { e.IdentityWatch.CompletedUTC = "not UTC" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, m, g := validETWIdentityEvidence()
			test.mutate(&e, &m)
			got, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
			if err == nil || got.Valid || got.ContinuousIdentity {
				t.Fatalf("invalid identity accepted: %+v %v", got, err)
			}
		})
	}
}

func TestETWIdentityGUIDAndStopProtocol(t *testing.T) {
	for _, value := range []string{"", "00000000-0000-0000-0000-000000000000", "{{DA7486BA-6F12-45D5-B41C-2887A7D8B234}}", "DA7486BA-6F12-45D5-B41C-2887A7D8B23z"} {
		if _, err := canonicalETWDiskGUID(value); err == nil {
			t.Fatalf("GUID accepted: %s", value)
		}
	}
	path := filepath.Join(t.TempDir(), "stop")
	if err := os.WriteFile(path, []byte("done"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitETWIdentityStop(context.Background(), path, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := waitETWIdentityStop(context.Background(), filepath.Dir(path), time.Second); err == nil {
		t.Fatal("directory accepted as stop file")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitETWIdentityStop(ctx, path, time.Second); err == nil {
		t.Fatal("cancellation ignored")
	}
	if err := waitETWIdentityStop(context.Background(), path+"missing", time.Millisecond); err == nil {
		t.Fatal("timeout ignored")
	}
}

func TestETWIdentityLabGrantKeepsOriginalMapAndProductionBlocker(t *testing.T) {
	e, m, g := validETWIdentityEvidence()
	m.Writes = []etwBlockRange{{Offset: g.DiskOffset, Length: g.Size}}
	dir := t.TempDir()
	mapPath, evidencePath := filepath.Join(dir, "map.json"), filepath.Join(dir, "evidence.json")
	base, current := filepath.Join(dir, "base.raw"), filepath.Join(dir, "current.raw")
	data, _ := json.Marshal(m)
	originalHash := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := os.WriteFile(mapPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, make([]byte, g.Size), 0600); err != nil {
		t.Fatal(err)
	}
	image := make([]byte, g.Size)
	image[0] = 1
	if err := os.WriteFile(current, image, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-lab-compare", "-base", base, "-current", current, "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot, "-partition-offset", "1048576", "-partition-size", "1048576", "-capture-evidence", evidencePath}
	for _, valid := range []bool{true, false} {
		if !valid {
			e.IdentityWatch.Notifications = 1
		}
		data, _ = json.Marshal(e)
		if err := os.WriteFile(evidencePath, data, 0600); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := runETWQualification(context.Background(), args, &out, &stderr)
		var report etwQualificationReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("%v: %s %s", err, &out, &stderr)
		}
		if report.Qualified || report.Map.IdentityVerified || report.MapSHA256 != originalHash {
			t.Fatalf("source map or production guarantee changed: %+v", report)
		}
		if valid && (code != 0 || !report.CaptureEvidence.ContinuousIdentity || len(report.QualificationBlockers) != 2) {
			t.Fatalf("valid observer not considered: %+v, code=%d", report, code)
		}
		if !valid && (code != 1 || report.CaptureEvidence.Valid || report.Result.BaseBytesRead != 0) {
			t.Fatalf("notified device accepted: %+v, code=%d", report, code)
		}
	}
}
