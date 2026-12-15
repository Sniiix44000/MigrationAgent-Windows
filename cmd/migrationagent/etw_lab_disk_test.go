package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLabProgressMarkerFollowsFirstMiB(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "base.raw.progress")
	w := &labProgressWriter{writer: io.Discard, marker: marker}
	chunk := make([]byte, 512<<10)
	if _, err := w.Write(chunk); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker appeared before one MiB: %v", err)
	}
	if _, err := w.Write(chunk); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(marker); err != nil || !info.IsDir() {
		t.Fatalf("marker missing after one MiB: %v", err)
	}
	if _, err := w.Write(chunk); err != nil {
		t.Fatalf("second write retried marker creation: %v", err)
	}
	duplicate := &labProgressWriter{writer: io.Discard, marker: marker}
	if _, err := duplicate.Write(make([]byte, 1<<20)); err == nil {
		t.Fatal("existing progress marker was reused")
	}
}

func TestLabInterruptionWaitTimesOutOrCancels(t *testing.T) {
	if err := waitLabCaptureInterruption(context.Background(), time.Millisecond); err == nil {
		t.Fatal("probe wait did not time out")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitLabCaptureInterruption(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("probe wait did not honor cancellation: %v", err)
	}
}

func TestLabProgressMarkerRequiresWholeDisk(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCopy(context.Background(), []string{"capture", "-volume", "F", "-output", filepath.Join(t.TempDir(), "image.raw"), "-lab-progress-marker"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("progress marker without whole-disk probe returned %d: %s", code, &stderr)
	}
}

func TestLabProgressWriterStopsWhenProbeEnds(t *testing.T) {
	stop := errors.New("probe ended")
	dir := t.TempDir()
	output, marker := filepath.Join(dir, "base.raw"), filepath.Join(dir, "marker")
	var w *labProgressWriter
	err := publishFile(output, func(file *os.File) error {
		w = &labProgressWriter{writer: file, marker: marker, afterMark: func() error { return stop }}
		_, err := w.Write(make([]byte, 1<<20))
		return err
	})
	if !errors.Is(err, stop) {
		t.Fatalf("probe end was not propagated: %v", err)
	}
	if w.bytes != 1<<20 || !w.marked {
		t.Fatalf("unexpected probe state: %d bytes, marked=%v", w.bytes, w.marked)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("probe published a complete image: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "marker" {
		t.Fatalf("probe left unexpected output files: %v, %v", entries, err)
	}
}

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
