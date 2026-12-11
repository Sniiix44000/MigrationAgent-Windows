package main

import (
	"bytes"
	"context"
	"io"
	"testing"
)

type labTestImage []byte

func (i labTestImage) Size() int64 { return int64(len(i)) }
func (i labTestImage) ReadAt(p []byte, offset int64) (int, error) {
	return bytes.NewReader(i).ReadAt(p, offset)
}

func TestLabDiskViewPreservesEveryOutsideByte(t *testing.T) {
	disk := labTestImage("0123456789ABCDEF")
	frozen := labTestImage("wxyz")
	view := labDiskView{disk: disk, snapshot: frozen, offset: 5, size: 4}
	want := []byte("01234wxyz9ABCDEF")
	for offset := int64(0); offset < view.Size(); offset++ {
		for length := 1; length <= len(want)+1; length++ {
			buffer := make([]byte, length)
			n, err := view.ReadAt(buffer, offset)
			expected := want[offset:min(int64(len(want)), offset+int64(length))]
			if n != len(expected) || !bytes.Equal(buffer[:n], expected) || (err == io.EOF) != (len(expected) < length) {
				t.Fatalf("offset=%d length=%d n=%d err=%v bytes=%q", offset, length, n, err, buffer[:n])
			}
		}
	}
	if _, err := view.ReadAt(make([]byte, 1), -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	if n, err := view.ReadAt(make([]byte, 1), view.Size()); n != 0 || err != io.EOF {
		t.Fatalf("EOF: %d %v", n, err)
	}
	if _, err := (labDiskView{disk: disk, snapshot: labTestImage("x"), offset: 5, size: 4}).ReadAt(make([]byte, 16), 0); err == nil {
		t.Fatal("short VSS source accepted")
	}
}

func TestLabDiskOutsideHashCoversGapsAndTail(t *testing.T) {
	disk := labTestImage("0123456789ABCDEF")
	before, err := hashLabDiskOutside(context.Background(), disk, 5, 4)
	if err != nil {
		t.Fatal(err)
	}
	disk[6] = 'X'
	inside, err := hashLabDiskOutside(context.Background(), disk, 5, 4)
	if err != nil || inside != before {
		t.Fatal("NTFS bytes affected outside hash")
	}
	for _, offset := range []int{0, 4, 9, 15} {
		disk[offset] ^= 1
		after, err := hashLabDiskOutside(context.Background(), disk, 5, 4)
		if err != nil || after == before {
			t.Fatalf("outside change at %d not detected: %v", offset, err)
		}
		disk[offset] ^= 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashLabDiskOutside(ctx, disk, 5, 4); err == nil {
		t.Fatal("cancellation ignored")
	}
	if _, err := hashLabDiskOutside(context.Background(), disk, 15, 4); err == nil {
		t.Fatal("out-of-disk geometry accepted")
	}
}

func TestETWWholeDiskCaptureEvidence(t *testing.T) {
	e, m, g := validETWCaptureEvidence()
	e.ImageScope = "disk"
	g.DiskOffset, g.Size = 0, m.DiskSize
	e.BaseCapture.Size, e.FinalCapture.Size = m.DiskSize, m.DiskSize
	e.BaseCapture.PartitionOffset, e.FinalCapture.PartitionOffset = 1<<20, 1<<20
	e.BaseCapture.PartitionSize, e.FinalCapture.PartitionSize = 1<<20, 1<<20
	e.BaseCapture.OutsideSHA256, e.FinalCapture.OutsideSHA256 = string(bytes.Repeat([]byte("a"), 64)), string(bytes.Repeat([]byte("b"), 64))
	got, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{})
	if err != nil || !got.Valid || !got.EndpointIdentityStable || len(got.Warnings) != 1 || got.ContinuousIdentity || got.VSSBoundaryVerified {
		t.Fatalf("%+v %v", got, err)
	}
	e.FinalCapture.OutsideSHA256 = ""
	if _, err := validateETWCaptureEvidence(e, m, g, etwCaptureAssessment{}); err == nil {
		t.Fatal("unverified outside bytes accepted")
	}
}
