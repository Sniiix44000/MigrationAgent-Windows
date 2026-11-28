package systemdisk

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

func snapshotFixture() ([]byte, []byte) {
	const logicalSector, cluster, exposed = 512, 4096, 4 * 4096
	base := make([]byte, exposed+cluster)
	boot := base[:logicalSector]
	copy(boot[3:11], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:13], logicalSector)
	boot[13] = cluster / logicalSector
	binary.LittleEndian.PutUint64(boot[40:48], uint64(len(base)/logicalSector-1))
	boot[72], boot[510], boot[511] = 42, 0x55, 0xaa
	copy(base[len(base)-logicalSector:], boot)
	snapshot := bytes.Clone(base[:exposed])
	snapshot[100] = 0x5a
	return base, snapshot
}

func TestCompleteNTFSSnapshotMirrorsBootSector(t *testing.T) {
	base, snapshot := snapshotFixture()
	complete, err := CompleteNTFSSnapshot(bytes.NewReader(base), bytes.NewReader(snapshot), 512)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, complete.Size())
	if n, err := complete.ReadAt(got, 0); err != nil || n != len(got) {
		t.Fatalf("ReadAt = %d, %v", n, err)
	}
	if !bytes.Equal(got[:len(snapshot)], snapshot) ||
		!bytes.Equal(got[len(snapshot):len(got)-512], base[len(snapshot):len(got)-512]) ||
		!bytes.Equal(got[len(got)-512:], snapshot[:512]) {
		t.Fatal("completed snapshot differs from snapshot data, padding, or its boot sector")
	}
	probe := make([]byte, 1024)
	if n, err := complete.ReadAt(probe, complete.Size()-512); err != io.EOF || n != 512 {
		t.Fatalf("short ReadAt = %d, %v", n, err)
	}
	if !bytes.Equal(probe[:512], snapshot[:512]) {
		t.Fatal("short read does not begin with the backup sector")
	}
}

func TestValidateSnapshotBoot(t *testing.T) {
	full, truncated := snapshotFixture()
	if err := ValidateSnapshotBoot(bytes.NewReader(full), int64(len(full)), 512); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSnapshotBoot(bytes.NewReader(truncated), int64(len(full)), 512); err == nil {
		t.Fatal("accepted a truncated snapshot")
	}
	full[len(full)-512+100] ^= 1
	if err := ValidateSnapshotBoot(bytes.NewReader(full), int64(len(full)), 512); err == nil {
		t.Fatal("accepted a different backup boot sector")
	}
}

func TestCompleteNTFSSnapshotRejectsUnexpectedTail(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(base, snapshot []byte)
		want   string
	}{
		{"live padding differs", func(base, snapshot []byte) { base[len(snapshot)] = 1 }, "padding"},
		{"backup differs", func(base, snapshot []byte) { base[len(base)-512+110] = 1 }, "backup"},
		{"wrong volume", func(base, snapshot []byte) { snapshot[72] = 43 }, "differs"},
		{"resized volume", func(base, snapshot []byte) { snapshot[40]-- }, "geometry"},
		{"invalid cluster", func(base, snapshot []byte) { snapshot[13] = 3 }, "geometry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, snapshot := snapshotFixture()
			test.change(base, snapshot)
			_, err := CompleteNTFSSnapshot(bytes.NewReader(base), bytes.NewReader(snapshot), 512)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v; want %q", err, test.want)
			}
		})
	}
}
