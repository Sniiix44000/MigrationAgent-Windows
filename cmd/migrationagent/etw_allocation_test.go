package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func allocationFixture(t *testing.T) (etwAllocationMap, etwAllocationMap, etwQualificationMap) {
	t.Helper()
	m := validETWMap()
	m.DiskSize = 8 << 20
	base := etwAllocationMap{Version: 1, Provider: "ntfs-allocation-bitmap", DiskID: m.DiskID, SnapshotID: m.BaseSnapshot, PartitionOffset: (1 << 20) + 512, PartitionSize: 2 << 20, BytesPerCluster: 4096, ClusterCount: 512, Bits: make([]byte, 64)}
	current := base
	current.SnapshotID = m.FinalSnapshot
	current.Bits = make([]byte, 64)
	base.Bits[31] = 128  // free cluster 255, straddling a physical 1 MiB boundary
	current.Bits[32] = 1 // allocate cluster 256
	return base, current, m
}

func writeAllocationFixture(t *testing.T, a etwAllocationMap, name string) string {
	t.Helper()
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestETWAllocationCandidatesUseSnapshotClustersAndImageOrigin(t *testing.T) {
	base, current, m := allocationFixture(t)
	basePath, currentPath := writeAllocationFixture(t, base, "base.json"), writeAllocationFixture(t, current, "current.json")
	for _, partition := range []bool{false, true} {
		g := etwComparisonGeometry{Size: m.DiskSize}
		want := []int64{1 << 20, 2 << 20}
		if partition {
			g = etwComparisonGeometry{DiskOffset: base.PartitionOffset, Size: base.PartitionSize}
			want = []int64{0, 1 << 20}
		}
		got, summary, err := collectETWAllocationCandidates(basePath, currentPath, m, g, partition)
		if err != nil || !reflect.DeepEqual(got, want) || summary.FreedClusters != 1 || summary.AllocatedClusters != 1 || summary.BaseSHA256 == "" || summary.CurrentSHA256 == "" {
			t.Fatalf("partition=%v offsets=%v summary=%+v err=%v", partition, got, summary, err)
		}
	}
	if got := mergeETWCandidateOffsets([]int64{0, 2 << 20}, []int64{1 << 20, 2 << 20}); !reflect.DeepEqual(got, []int64{0, 1 << 20, 2 << 20}) {
		t.Fatalf("union=%v", got)
	}
}

func TestETWAllocationMapsRejectWrongGenerationsAndIncompleteGeometry(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*etwAllocationMap)
	}{
		{"version", func(a *etwAllocationMap) { a.Version++ }},
		{"disk", func(a *etwAllocationMap) { a.DiskID = "other" }},
		{"snapshot", func(a *etwAllocationMap) { a.SnapshotID = "other" }},
		{"partition outside disk", func(a *etwAllocationMap) { a.PartitionOffset = 8 << 20 }},
		{"cluster size", func(a *etwAllocationMap) { a.BytesPerCluster = 3072 }},
		{"cluster count truncated", func(a *etwAllocationMap) { a.ClusterCount /= 2; a.Bits = a.Bits[:32] }},
		{"short bitmap", func(a *etwAllocationMap) { a.Bits = a.Bits[:63] }},
		{"long bitmap", func(a *etwAllocationMap) { a.Bits = append(a.Bits, 0) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, _, m := allocationFixture(t)
			test.mutate(&base)
			if err := validateETWAllocationMap(base, m, m.BaseSnapshot); err == nil {
				t.Fatal("invalid allocation map accepted")
			}
		})
	}
	base, current, m := allocationFixture(t)
	current.PartitionOffset += 512
	if _, _, err := collectETWAllocationCandidates(writeAllocationFixture(t, base, "base.json"), writeAllocationFixture(t, current, "current.json"), m, etwComparisonGeometry{Size: m.DiskSize}, false); err == nil {
		t.Fatal("changed geometry accepted")
	}
}

func TestETWAllocationPaddingAndHighDiskOffsets(t *testing.T) {
	base, current, m := allocationFixture(t)
	base.PartitionOffset = 0
	base.PartitionSize = 4096
	base.ClusterCount = 1
	base.Bits = []byte{0}
	current = base
	current.SnapshotID = m.FinalSnapshot
	current.Bits = []byte{128} // padding only
	got, summary, err := collectETWAllocationCandidates(writeAllocationFixture(t, base, "base.json"), writeAllocationFixture(t, current, "current.json"), m, etwComparisonGeometry{Size: m.DiskSize}, false)
	if err != nil || len(got) != 0 || summary.AllocatedClusters != 0 {
		t.Fatalf("padding treated as clusters: %v %+v %v", got, summary, err)
	}
	// Avoid an overflowing loop after recording the final physical block.
	m.DiskSize = 1<<63 - 1
	base.PartitionOffset = m.DiskSize - 8191
	base.PartitionSize = 4096
	current = base
	current.SnapshotID = m.FinalSnapshot
	current.Bits = []byte{1}
	got, _, err = collectETWAllocationCandidates(writeAllocationFixture(t, base, "base.json"), writeAllocationFixture(t, current, "current.json"), m, etwComparisonGeometry{Size: m.DiskSize}, false)
	if err != nil || len(got) != 1 || got[0] < 0 {
		t.Fatalf("high disk offset: %v %v", got, err)
	}
}

func TestETWAllocationUnionClosesFreedClusterOmissionOnlyInLab(t *testing.T) {
	m := validETWMap()
	m.DiskSize = 2 << 20
	m.IdentityVerified, m.Complete = false, false
	m.Writes = nil
	baseMap := etwAllocationMap{Version: 1, Provider: "ntfs-allocation-bitmap", DiskID: m.DiskID, SnapshotID: m.BaseSnapshot, PartitionSize: m.DiskSize, BytesPerCluster: 4096, ClusterCount: m.DiskSize / 4096, Bits: make([]byte, 64)}
	baseMap.Bits[0] = 1
	currentMap := baseMap
	currentMap.SnapshotID = m.FinalSnapshot
	currentMap.Bits = make([]byte, 64)
	dir := t.TempDir()
	base, current, mapPath := filepath.Join(dir, "base.raw"), filepath.Join(dir, "current.raw"), filepath.Join(dir, "map.json")
	image := make([]byte, m.DiskSize)
	image[0] = 42
	if err := os.WriteFile(base, image, 0600); err != nil {
		t.Fatal(err)
	}
	clear(image)
	if err := os.WriteFile(current, image, 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(m)
	if err := os.WriteFile(mapPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-lab-compare", "-base", base, "-current", current, "-map", mapPath, "-disk-id", m.DiskID, "-base-snapshot", m.BaseSnapshot, "-final-snapshot", m.FinalSnapshot}
	var out, stderr bytes.Buffer
	if code := runETWQualification(context.Background(), args, &out, &stderr); code != 1 {
		t.Fatalf("uncovered omission accepted: %d %s", code, &out)
	}
	args = append(args, "-base-allocation-map", writeAllocationFixture(t, baseMap, "base.json"), "-current-allocation-map", writeAllocationFixture(t, currentMap, "current.json"))
	out.Reset()
	stderr.Reset()
	if code := runETWQualification(context.Background(), args, &out, &stderr); code != 0 {
		t.Fatalf("union failed: %d %s %s", code, &out, &stderr)
	}
	var report etwQualificationReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Qualified || report.LabMatch == nil || !*report.LabMatch || report.AllocationChanges == nil || report.AllocationChanges.CombinedCandidateBlocks != 1 || report.Result.MissedBlocks != 0 {
		t.Fatalf("unexpected union report: %+v", report)
	}
	for _, invalid := range [][]string{{"-base-allocation-map", "unused"}, {"-base-allocation-map", "a", "-current-allocation-map", "b"}} {
		out.Reset()
		stderr.Reset()
		if code := runETWQualification(context.Background(), invalid, &out, &stderr); code != 2 {
			t.Fatalf("allocation maps accepted without paired lab mode: %d", code)
		}
	}
}
