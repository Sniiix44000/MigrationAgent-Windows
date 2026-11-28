package systemdisk

import (
	"bytes"
	"testing"
)

func TestComparePreservedRegions(t *testing.T) {
	base := bytes.NewReader(fixture(t, 512))
	layout, err := ReadLayout(base, 512)
	if err != nil {
		t.Fatal(err)
	}
	revised := make([]byte, base.Size())
	if _, err := base.ReadAt(revised, 0); err != nil {
		t.Fatal(err)
	}
	revised[layout.Partitions[2].Offset+512] ^= 1
	if err := ComparePreservedRegions(t.Context(), base, layout, bytes.NewReader(revised), layout, 3); err != nil {
		t.Fatal(err)
	}
	revised[layout.Partitions[0].Offset] ^= 1
	if err := ComparePreservedRegions(t.Context(), base, layout, bytes.NewReader(revised), layout, 3); err == nil {
		t.Fatal("accepted different EFI partition content")
	}
}
