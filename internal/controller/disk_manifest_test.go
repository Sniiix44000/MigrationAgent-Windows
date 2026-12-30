package controller

import (
	"strings"
	"testing"
)

func TestDiskManifestVerificationMetrics(t *testing.T) {
	checksum := strings.Repeat("a", 64)
	wholeDisk := Metrics{SHA256: checksum}
	manifest := Metrics{DiskManifestSHA256: checksum}

	for _, phase := range []string{"verify", "verify_final"} {
		if err := checkMetrics(phase, wholeDisk); err != nil {
			t.Fatal(err)
		}
		if err := checkMetrics(phase, manifest); err != nil {
			t.Fatal(err)
		}
		if checkMetrics(phase, Metrics{SHA256: checksum, DiskManifestSHA256: checksum}) == nil {
			t.Fatal("accepted ambiguous disk verification")
		}
	}
	if checkMetrics("apply_final", manifest) == nil {
		t.Fatal("accepted disk manifest before verification")
	}
	mergeMetrics(&wholeDisk, manifest)
	if wholeDisk.SHA256 != "" || wholeDisk.DiskManifestSHA256 != checksum {
		t.Fatalf("disk manifest was conflated with a full-disk digest: %+v", wholeDisk)
	}
}
