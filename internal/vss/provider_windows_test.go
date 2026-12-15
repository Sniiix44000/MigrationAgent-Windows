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

func TestLabRecoverMultipleOwnedSnapshotsAfterFailure(t *testing.T) {
	if os.Getenv("MIGRATION_VSS_MULTIPLE_RECOVERY_TEST") != "1" {
		t.Skip("requires an isolated non-system lab volume")
	}
	drive := os.Getenv("MIGRATION_VSS_TEST_DRIVE")
	if drive == "" {
		t.Fatal("lab drive is required")
	}
	volume, err := VolumePathForDrive(drive)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(filepath.Dir(binary), "State")
	directory, err := ensureSnapshotDirectory(state)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("test requires empty owned snapshot directory: %v, %v", entries, err)
	}
	var snapshots []*localSnapshot
	defer func() {
		for _, snapshot := range snapshots {
			if err := snapshot.Close(); err != nil {
				t.Errorf("snapshot cleanup %s: %v", snapshot.id, err)
			}
		}
	}()
	for i := 0; i < 2; i++ {
		set, err := NewLocalProvider(io.Discard).CreateSet(context.Background(), []string{volume})
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, set.(*localSnapshot))
	}
	failed := snapshots[0].id
	var removed string
	forced := errors.New("simulated deletion failure")
	err = removeOwnedSnapshotsAt(context.Background(), state, func(ctx context.Context, id string) error {
		if id == failed {
			return forced
		}
		_, err := runShadow(ctx, "Remove-MigrationShadow", id)
		if err == nil {
			removed = id
		}
		return err
	})
	if !errors.Is(err, forced) || removed != snapshots[1].id {
		t.Fatalf("expected simulated failure and second deletion: removed=%q error=%v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(directory, failed)); err != nil {
		t.Fatalf("failed snapshot record was lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, removed)); !os.IsNotExist(err) {
		t.Fatalf("successful snapshot record remains: %v", err)
	}
	if err := RemoveOwnedSnapshotsAt(context.Background(), state); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	entries, err = os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("snapshot records remain: %v, %v", entries, err)
	}
	t.Logf("retried %s after simulated failure; independently removed %s", failed, removed)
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

func TestRecoverOwnedSnapshotsContinuesAfterFailure(t *testing.T) {
	state := filepath.Join(t.TempDir(), "State")
	directory, err := ensureSnapshotDirectory(state)
	if err != nil {
		t.Fatal(err)
	}
	failed := "{00000000-0000-0000-0000-000000000001}"
	succeeded := "{00000000-0000-0000-0000-000000000002}"
	for _, name := range []string{failed, succeeded, "unrelated.txt"} {
		if err := os.WriteFile(filepath.Join(directory, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	remove := func(_ context.Context, id string) error {
		calls = append(calls, id)
		if id == failed {
			return context.DeadlineExceeded
		}
		return nil
	}
	if err := removeOwnedSnapshotsAt(context.Background(), state, remove); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cleanup error, got %v", err)
	}
	if len(calls) != 2 || calls[0] != failed || calls[1] != succeeded {
		t.Fatalf("expected both owned IDs only, got %v", calls)
	}
	for _, name := range []string{failed, "unrelated.txt"} {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			t.Fatalf("record %s was lost: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(directory, succeeded)); !os.IsNotExist(err) {
		t.Fatalf("successful record remains: %v", err)
	}
	if err := removeOwnedSnapshotsAt(context.Background(), state, func(_ context.Context, id string) error {
		if id != failed {
			t.Fatalf("unexpected retry %s", id)
		}
		return nil
	}); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
}

func TestRecoverOwnedSnapshotsStopsOnCancellation(t *testing.T) {
	state := filepath.Join(t.TempDir(), "State")
	directory, err := ensureSnapshotDirectory(state)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"{00000000-0000-0000-0000-000000000001}", "{00000000-0000-0000-0000-000000000002}"}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(directory, id), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstFailure := errors.New("first cleanup failed")
	calls := 0
	err = removeOwnedSnapshotsAt(ctx, state, func(_ context.Context, id string) error {
		calls++
		cancel()
		return firstFailure
	})
	if calls != 1 || !errors.Is(err, firstFailure) || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected first failure and cancellation after one call, calls=%d err=%v", calls, err)
	}
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(directory, id)); err != nil {
			t.Fatalf("record %s was lost: %v", id, err)
		}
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
