package vss

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLabSnapshotHoldForInterruption(t *testing.T) {
	if os.Getenv("MIGRATION_VSS_HOLD_TEST") != "1" {
		t.Skip("requires an isolated interruption test")
	}
	drive, ready := os.Getenv("MIGRATION_VSS_TEST_DRIVE"), os.Getenv("MIGRATION_VSS_READY_FILE")
	if drive == "" || ready == "" {
		t.Fatal("lab drive and readiness file are required")
	}
	volume, err := VolumePathForDrive(drive)
	if err != nil {
		t.Fatal(err)
	}
	set, err := NewLocalProvider(io.Discard).CreateSet(context.Background(), []string{volume})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := set.Close(); err != nil {
			t.Errorf("snapshot cleanup: %v", err)
		}
	}()
	local := set.(*localSnapshot)
	if _, err := os.Stat(local.record); err != nil {
		t.Fatalf("snapshot ownership record: %v", err)
	}
	if err := os.WriteFile(ready, []byte(local.id), 0600); err != nil {
		t.Fatal(err)
	}
	// An external harness kills this process. If it does not, release the snapshot.
	time.Sleep(90 * time.Second)
	t.Fatal("interruption harness did not stop the holder")
}

func TestLabRecoverOwnedSnapshot(t *testing.T) {
	if os.Getenv("MIGRATION_VSS_RECOVER_TEST") != "1" {
		t.Skip("requires an isolated interruption test")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(filepath.Dir(binary), "State")
	entries, err := os.ReadDir(filepath.Join(state, "Snapshots"))
	if err != nil || len(entries) != 1 || !shadowIDPattern.MatchString(entries[0].Name()) {
		t.Fatalf("expected one owned snapshot record, got %v, %v", entries, err)
	}
	if err := RemoveOwnedSnapshotsAt(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(filepath.Join(state, "Snapshots"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("snapshot record remains: %v, %v", entries, err)
	}
}

func TestSnapshotCloseRetainsRecordOnTimeoutAndRetries(t *testing.T) {
	record := filepath.Join(t.TempDir(), "owned-snapshot")
	if err := os.WriteFile(record, nil, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &localSnapshot{id: "snapshot-id", record: record, remove: func(_ context.Context, id string) error {
		if id != "snapshot-id" {
			t.Fatalf("unexpected snapshot %q", id)
		}
		calls++
		if calls == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	if err := s.Close(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cleanup timeout, got %v", err)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("ownership record lost after failed cleanup: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("cleanup retry failed: %v", err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("record should be removed after successful cleanup: %v", err)
	}
	if err := s.Close(); err != nil || calls != 2 {
		t.Fatalf("close should be idempotent: calls=%d, err=%v", calls, err)
	}
}

func TestOwnedSnapshotRecordOnLabVolume(t *testing.T) {
	drive := os.Getenv("MIGRATION_VSS_TEST_DRIVE")
	if drive == "" {
		t.Skip("set MIGRATION_VSS_TEST_DRIVE for a real non-system NTFS volume")
	}
	volume, err := VolumePathForDrive(drive)
	if err != nil {
		t.Fatal(err)
	}
	set, err := NewLocalProvider(io.Discard).CreateSet(context.Background(), []string{volume})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			if err := set.Close(); err != nil {
				t.Errorf("cleanup failed: %v", err)
			}
		}
	}()
	local := set.(*localSnapshot)
	if local.record == "" {
		t.Fatal("created snapshot has no ownership record")
	}
	if _, err := os.Stat(local.record); err != nil {
		t.Fatalf("ownership record missing: %v", err)
	}
	if err := set.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	if _, err := os.Stat(local.record); !os.IsNotExist(err) {
		t.Fatalf("ownership record should be removed after successful cleanup: %v", err)
	}
}

func TestEnsureSnapshotDirectory(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "State")
	directory, err := ensureSnapshotDirectory(state)
	if err != nil {
		t.Fatal(err)
	}
	if directory != filepath.Join(state, "Snapshots") {
		t.Fatalf("unexpected snapshot directory %q", directory)
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		t.Fatalf("snapshot directory unavailable: %v", err)
	}
	if _, err := ensureSnapshotDirectory(state); err != nil {
		t.Fatalf("existing directory must be accepted: %v", err)
	}
	blocked := filepath.Join(root, "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureSnapshotDirectory(blocked); err == nil {
		t.Fatal("expected failure when state path is a file")
	}
}
