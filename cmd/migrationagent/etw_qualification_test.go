package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProjectETWCandidatesToPartition(t *testing.T) {
	const block = int64(1 << 20)
	m := etwQualificationMap{BlockSize: block, DiskSize: 5 * block, Writes: []etwBlockRange{
		{Offset: 0, Length: block}, {Offset: block, Length: block}, {Offset: 3 * block, Length: block},
	}}
	got, err := projectETWCandidatesToPartition(m, block/2, 3*block)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []int64{0, block, 2 * block}) {
		t.Fatalf("partition-relative blocks = %v", got)
	}
	if _, err := projectETWCandidatesToPartition(m, 4*block, 2*block); err == nil {
		t.Fatal("accepted partition outside disk")
	}
}

func TestETWPartitionComparisonIsLabOnly(t *testing.T) {
	const block = 1 << 20
	dir := t.TempDir()
	base, current, mapPath := filepath.Join(dir, "base.raw"), filepath.Join(dir, "current.raw"), filepath.Join(dir, "map.json")
	if err := os.WriteFile(base, make([]byte, block), 0600); err != nil {
		t.Fatal(err)
	}
	image := make([]byte, block)
	image[0] = 1
	if err := os.WriteFile(current, image, 0600); err != nil {
		t.Fatal(err)
	}
	m := validETWMap()
	m.IdentityVerified, m.Complete = false, false
	encoded, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mapPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-base", base, "-current", current, "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot, "-partition-offset", "524288", "-partition-size", "1048576"}
	var out, stderr bytes.Buffer
	if code := runETWQualification(context.Background(), args, &out, &stderr); code != 2 {
		t.Fatalf("partition comparison without lab mode returned %d", code)
	}
	out.Reset()
	stderr.Reset()
	args = append(args, "-lab-compare")
	if code := runETWQualification(context.Background(), args, &out, &stderr); code != 0 {
		t.Fatalf("lab comparison returned %d: %s %s", code, &out, &stderr)
	}
	var report etwQualificationReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Qualified || report.LabMatch == nil || !*report.LabMatch || report.Scope != "partition" || report.Result.MissedBlocks != 0 {
		t.Fatalf("unexpected result: %+v", report)
	}
	if len(report.QualificationBlockers) != 3 {
		t.Fatalf("missing identity, continuity or scope blockers: %v", report.QualificationBlockers)
	}
	if report.Geometry == nil || report.Geometry.DiskOffset != block/2 || report.Geometry.Size != block {
		t.Fatalf("missing comparison origin and size: %+v", report.Geometry)
	}
}

func TestETWSelfDeclaredCompletenessCannotQualify(t *testing.T) {
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "map.json")
	m := validETWMap() // Claims complete, identity verified and zero losses.
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mapPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-base", filepath.Join(dir, "missing-base.raw"), "-current", filepath.Join(dir, "missing-final.raw"), "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot}
	var out, stderr bytes.Buffer
	if code := runETWQualification(context.Background(), args, &out, &stderr); code != 1 {
		t.Fatalf("self-declared ETW map returned %d: %s %s", code, &out, &stderr)
	}
	var report etwQualificationReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Qualified || report.LabMatch != nil || !strings.Contains(report.Reason, "not independently established") || report.Result.BaseBytesRead != 0 || report.Result.CurrentBytesRead != 0 {
		t.Fatalf("unproven ETW map qualified or images were read: %+v", report)
	}
	base := make([]byte, m.DiskSize)
	if err := os.WriteFile(args[1], base, 0600); err != nil {
		t.Fatal(err)
	}
	base[0] = 1
	if err := os.WriteFile(args[3], base, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	if code := runETWQualification(context.Background(), append(args, "-lab-compare"), &out, &stderr); code != 0 {
		t.Fatalf("lab comparison returned %d: %s %s", code, &out, &stderr)
	}
	report = etwQualificationReport{}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	blockers := strings.Join(report.QualificationBlockers, "; ")
	if report.Qualified || report.LabMatch == nil || !*report.LabMatch || !strings.Contains(blockers, "identity was not verified") || !strings.Contains(blockers, "not independently established") {
		t.Fatalf("lab result lost its qualification blocker: %+v", report)
	}
}

func validETWMap() etwQualificationMap {
	return etwQualificationMap{
		Version: 1, Provider: "windows-etw-diskio", DiskID: "disk-guid-001",
		BaseSnapshot: "base-vss", FinalSnapshot: "final-vss",
		StartUTC: "2026-12-03T10:00:00Z", EndUTC: "2026-12-03T10:05:00Z",
		LossCountersAvailable: true, IdentityVerified: true,
		Complete: true, BlockSize: 1 << 20, DiskSize: 2 << 20,
		TraceHeader: &etwTraceMetadata{Source: "OpenTraceW/TRACE_LOGFILE_HEADER", StartUTC: "2026-12-03T10:00:00Z", EndUTC: "2026-12-03T10:05:00Z", BuffersWritten: 8, BufferSize: 65536, FileSize: 8 * 65536},
		Writes:      []etwBlockRange{{Offset: 0, Length: 1 << 20}},
	}
}

func TestPublishETWMapPreservesExistingEvidence(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "candidate.json")
	m := validETWMap()
	if err := publishETWMap(output, m); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var decoded etwQualificationMap
	if err := json.Unmarshal(original, &decoded); err != nil || decoded.DiskID != m.DiskID {
		t.Fatalf("published map is invalid: %+v, %v", decoded, err)
	}
	m.DiskID = "other-disk"
	if err := publishETWMap(output, m); err == nil {
		t.Fatal("existing map was overwritten")
	}
	after, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("existing map changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected temporary outputs: %v, %v", entries, err)
	}
}

func TestBuildETWMapRejectsExistingOutputBeforeExport(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "candidate.json")
	if err := os.WriteFile(output, []byte("previous evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	err := buildETWMap(context.Background(), filepath.Join(dir, "absent.etl"), filepath.Join(dir, "absent.json"), output)
	if err == nil || !strings.Contains(err.Error(), "output already exists") {
		t.Fatalf("expected existing output rejection before input reads, got %v", err)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "previous evidence" {
		t.Fatalf("previous evidence changed: %q, %v", data, err)
	}
}

func TestETWProviderAndFieldNormalization(t *testing.T) {
	for _, name := range []string{"Microsoft-Windows-Kernel-Disk", "microsoft-windows-kernel-diskio", " Microsoft-Windows-Kernel-Disk-I/O "} {
		if !isKernelDiskProvider(name) {
			t.Errorf("provider %q was not recognized", name)
		}
	}
	if isKernelDiskProvider("Microsoft-Windows-Kernel-File") {
		t.Fatal("accepted an unrelated provider")
	}
	if isDiskMutation(10, 0, nil) {
		t.Fatal("classified the documented read event as a write")
	}
	if !isDiskMutation(11, 0, nil) {
		t.Fatal("did not classify the documented write event")
	}
	if !isDiskMutation(11, 0, map[string]string{"operation": "read"}) {
		t.Fatal("operation label suppressed the documented write event")
	}
	if isDiskMutation(10, 11, nil) {
		t.Fatal("classified a read as a write based on an opcode value")
	}
	fields := map[string]string{normalizeETWField("Disk Number"): "4", normalizeETWField("Byte_Offset"): "1048576"}
	disk, err := parseEventUint(fields, "disknumber", "disk number")
	if err != nil || disk != 4 {
		t.Fatalf("disk number = %d, %v", disk, err)
	}
	offset, err := parseEventUint(fields, "byteoffset", "byte offset")
	if err != nil || offset != 1048576 {
		t.Fatalf("byte offset = %d, %v", offset, err)
	}
}

func TestETWNumericAliasesMustAgree(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields map[string]string
		valid  bool
	}{
		{"same value", map[string]string{"byteoffset": "1048576", "offset": "0x100000"}, true},
		{"conflicting values", map[string]string{"byteoffset": "1048576", "offset": "0"}, false},
		{"invalid alias", map[string]string{"byteoffset": "1048576", "offset": "invalid"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			value, err := parseEventUint(test.fields, "byteoffset", "offset")
			if test.valid && (err != nil || value != 1048576) {
				t.Fatalf("valid aliases rejected: %d, %v", value, err)
			}
			if !test.valid && err == nil {
				t.Fatal("ambiguous aliases accepted")
			}
		})
	}
}

func TestETWConflictingNormalizedFieldsAreRejected(t *testing.T) {
	const input = `<Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData><Data Name="Disk Number">1</Data><Data Name="Disk_Number">2</Data><Data Name="ByteOffset">0</Data><Data Name="TransferSize">4096</Data></EventData></Event>`
	manifest := etwDiskManifest{DiskNumber: 1, DiskSize: 1 << 20}
	if _, _, _, _, _, err := collectETWCandidates(strings.NewReader(input), manifest); err == nil || !strings.Contains(err.Error(), "conflicting ETW field disknumber") {
		t.Fatalf("conflicting disk identifiers were not rejected: %v", err)
	}
}

func TestCollectETWRejectsAmbiguousMutationRanges(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields string
	}{
		{"offset aliases disagree", `<Data Name="ByteOffset">1048576</Data><Data Name="Offset">0</Data><Data Name="TransferSize">512</Data>`},
		{"length alias invalid", `<Data Name="ByteOffset">0</Data><Data Name="TransferSize">512</Data><Data Name="Size">invalid</Data>`},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := `<Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData><Data Name="DiskNumber">1</Data>` + test.fields + `</EventData></Event>`
			if _, _, _, _, _, err := collectETWCandidates(strings.NewReader(input), etwDiskManifest{DiskNumber: 1, DiskSize: 2 << 20}); err == nil {
				t.Fatal("ambiguous write produced a candidate map")
			}
		})
	}
}

func TestCollectETWDoesNotIgnoreWriteWithReadLabel(t *testing.T) {
	input := `<Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData><Data Name="Operation">read</Data></EventData></Event>`
	if _, _, _, _, _, err := collectETWCandidates(strings.NewReader(input), etwDiskManifest{DiskNumber: 1, DiskSize: 1 << 20}); err == nil || !strings.Contains(err.Error(), "no usable disk number") {
		t.Fatalf("contradictory write label suppressed mutation: %v", err)
	}
}

func TestTracerptXMLStreamsKernelDiskEvents(t *testing.T) {
	const input = `<Events><Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><Opcode>0</Opcode><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData><Data Name="Disk Number">2</Data><Data Name="Byte_Offset">1048576</Data><Data Name="Transfer Size">4096</Data></EventData></Event></Events>`
	decoder := xml.NewDecoder(strings.NewReader(input))
	for {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Event" {
			continue
		}
		var event tracerptEvent
		if err := decoder.DecodeElement(&event, &start); err != nil {
			t.Fatal(err)
		}
		if !isKernelDiskProvider(event.System.Provider.Name) || !isDiskMutation(event.System.EventID, event.System.Opcode, nil) {
			t.Fatal("Kernel-Disk write event was not recognized")
		}
		fields := make(map[string]string)
		for _, field := range event.EventData.Data {
			fields[normalizeETWField(field.Name)] = field.Value
		}
		if got, err := parseEventUint(fields, "disknumber", "disk number"); err != nil || got != 2 {
			t.Fatalf("disk number = %d, %v", got, err)
		}
		if got, err := parseEventUint(fields, "byteoffset", "offset"); err != nil || got != 1048576 {
			t.Fatalf("offset = %d, %v", got, err)
		}
		if got, err := parseEventUint(fields, "transfercount", "size", "transfer size"); err != nil || got != 4096 {
			t.Fatalf("transfer size = %d, %v", got, err)
		}
		return
	}
}

func TestETWEventWithoutDiskNumberIsRejected(t *testing.T) {
	const input = `<Events><Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>10</EventID><Opcode>0</Opcode><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData/></Event></Events>`
	decoder := xml.NewDecoder(strings.NewReader(input))
	for {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Event" {
			continue
		}
		var event tracerptEvent
		if err := decoder.DecodeElement(&event, &start); err != nil {
			t.Fatal(err)
		}
		fields := make(map[string]string)
		if _, err := parseEventUint(fields, "disknumber", "disk number"); err == nil {
			t.Fatal("accepted event without disk number")
		}
		return
	}
}

func TestCollectETWCandidatesSkipsNonMutationWithoutDiskNumber(t *testing.T) {
	input := `<Events>` +
		`<Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>14</EventID><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData/></Event>` +
		`<Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>14</EventID><TimeCreated SystemTime="2026-12-03T10:00:01Z"/></System><EventData/></Event>` +
		`</Events>`
	manifest := etwDiskManifest{DiskNumber: 2, DiskSize: 2 << 20}
	ranges, first, last, seen, ignored, err := collectETWCandidates(strings.NewReader(input), manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranges) != 0 || seen != 2 || ignored != 0 || first.IsZero() || !first.Before(last) {
		t.Fatalf("unexpected result: ranges=%v first=%v last=%v seen=%d ignored=%d", ranges, first, last, seen, ignored)
	}
}

func TestCollectETWCandidatesRejectsMutationWithoutDiskNumber(t *testing.T) {
	input := `<Events><Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>11</EventID><TimeCreated SystemTime="2026-12-03T10:00:00Z"/></System><EventData><Data Name="ByteOffset">0</Data><Data Name="TransferSize">512</Data></EventData></Event></Events>`
	_, _, _, _, _, err := collectETWCandidates(strings.NewReader(input), etwDiskManifest{DiskNumber: 2, DiskSize: 2 << 20})
	if err == nil || !strings.Contains(err.Error(), "no usable disk number") {
		t.Fatalf("expected ambiguous mutation error, got %v", err)
	}
}

func TestCollectETWCandidatesRejectsMalformedProviderTimestamp(t *testing.T) {
	input := `<Events><Event><System><Provider Name="Microsoft-Windows-Kernel-Disk"/><EventID>14</EventID><TimeCreated SystemTime="not-a-time"/></System><EventData/></Event></Events>`
	_, _, _, _, _, err := collectETWCandidates(strings.NewReader(input), etwDiskManifest{DiskNumber: 2, DiskSize: 2 << 20})
	if err == nil || !strings.Contains(err.Error(), "invalid timestamp") {
		t.Fatalf("expected invalid timestamp error, got %v", err)
	}
}

func TestValidateETWMap(t *testing.T) {
	t.Run("accepts internally consistent generation assertions", func(t *testing.T) {
		if reason := validateETWMap(validETWMap(), "disk-guid-001", "base-vss", "final-vss"); reason != "" {
			t.Fatal(reason)
		}
	})
	t.Run("rejects loss counters", func(t *testing.T) {
		m := validETWMap()
		m.EventsLost = 1
		if reason := validateETWMap(m, "disk-guid-001", "base-vss", "final-vss"); reason == "" {
			t.Fatal("accepted lost ETW events")
		}
	})
	t.Run("rejects unavailable loss counters even when zero", func(t *testing.T) {
		m := validETWMap()
		m.LossCountersAvailable = false
		if reason := validateETWMap(m, "disk-guid-001", "base-vss", "final-vss"); reason == "" {
			t.Fatal("accepted unknown ETW loss counters")
		}
	})
	t.Run("rejects unverified disk identity", func(t *testing.T) {
		m := validETWMap()
		m.IdentityVerified = false
		if reason := validateETWMap(m, "disk-guid-001", "base-vss", "final-vss"); reason == "" {
			t.Fatal("accepted disk identity copied from an unverified manifest")
		}
	})
	t.Run("rejects wrong disk", func(t *testing.T) {
		if reason := validateETWMap(validETWMap(), "other-disk", "base-vss", "final-vss"); reason == "" {
			t.Fatal("accepted another disk identity")
		}
	})
	t.Run("rejects unordered candidate blocks", func(t *testing.T) {
		m := validETWMap()
		m.Writes = append(m.Writes, etwBlockRange{Offset: 0, Length: 1 << 20})
		if reason := validateETWMap(m, "disk-guid-001", "base-vss", "final-vss"); reason == "" {
			t.Fatal("accepted duplicate blocks")
		}
	})
}

func TestRejectETWOutputCollision(t *testing.T) {
	dir := t.TempDir()
	etl := filepath.Join(dir, "trace.etl")
	manifest := filepath.Join(dir, "disk.json")
	output := filepath.Join(dir, "map.json")
	for _, path := range []string{etl, manifest} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := rejectETWOutputCollision(etl, manifest, output); err != nil {
		t.Fatalf("distinct output rejected: %v", err)
	}
	for _, input := range []string{etl, manifest} {
		if err := rejectETWOutputCollision(etl, manifest, input); err == nil {
			t.Errorf("allowed output to overwrite %s", input)
		}
	}
	alias := filepath.Join(dir, ".", "trace.etl")
	if err := rejectETWOutputCollision(etl, manifest, alias); err == nil {
		t.Fatal("allowed normalized path alias to overwrite ETL")
	}
}
