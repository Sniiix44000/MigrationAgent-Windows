package vss

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"migrationagent-windows/internal/winps"
)

//go:embed capture.ps1
var shadowScript string

const guid = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"

var shadowIDPattern = regexp.MustCompile("(?i)^\\{" + guid + "\\}$")
var volumePattern = regexp.MustCompile("(?i)^" + regexp.QuoteMeta("\\\\?\\Volume{") + guid + regexp.QuoteMeta("}\\") + "$")

type localProvider struct {
	diagnostics  io.Writer
	systemVolume bool
}

func NewSystemProvider(diagnostics io.Writer) Provider {
	return localProvider{diagnostics: diagnostics, systemVolume: true}
}

func NewLocalProvider(diagnostics io.Writer) Provider {
	return localProvider{diagnostics: diagnostics}
}

func VolumePathForDrive(drive string) (string, error) {
	drive = strings.ToUpper(strings.TrimSuffix(strings.TrimSuffix(drive, "\\"), ":"))
	if len(drive) != 1 || drive[0] < 'A' || drive[0] > 'Z' {
		return "", errors.New("volume must be a local drive letter (for example D:)")
	}
	return volumePath(drive + ":\\")
}

func VolumePathForDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	name, err := syscall.UTF16PtrFromString(resolved)
	if err != nil {
		return "", err
	}
	buffer := make([]uint16, 32768)
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetVolumePathNameW")
	ok, _, callErr := proc.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if ok == 0 {
		return "", fmt.Errorf("resolve output volume: %w", callErr)
	}
	return volumePath(syscall.UTF16ToString(buffer))
}

func volumePath(root string) (string, error) {
	mountPoint, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return "", err
	}
	buffer := make([]uint16, 64)
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetVolumeNameForVolumeMountPointW")
	ok, _, callErr := proc.Call(uintptr(unsafe.Pointer(mountPoint)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if ok == 0 {
		return "", fmt.Errorf("resolve volume %s: %w", root, callErr)
	}
	return syscall.UTF16ToString(buffer), nil
}

func (p localProvider) CreateSet(ctx context.Context, volumes []string) (SnapshotSet, error) {
	if len(volumes) != 1 || !volumePattern.MatchString(volumes[0]) {
		return nil, errors.New("the local VSS provider requires one volume GUID path")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Do not create a snapshot if its ownership cannot be recorded for recovery.
	directory, err := ownedSnapshotDirectory()
	if err != nil {
		return nil, fmt.Errorf("prepare VSS snapshot ownership records: %w", err)
	}
	// Wait for the create response even on cancellation so the snapshot ID can be reclaimed.
	command := "New-MigrationShadow"
	if p.systemVolume {
		command = "New-MigrationSystemShadow"
	}
	id, err := runShadow(context.WithoutCancel(ctx), command, volumes[0])
	if err != nil {
		return nil, fmt.Errorf("create VSS snapshot: %w", err)
	}
	if !shadowIDPattern.MatchString(id) {
		return nil, errors.New("VSS did not return a valid snapshot ID")
	}
	if p.diagnostics != nil {
		fmt.Fprintln(p.diagnostics, "vss: created snapshot", id)
	}

	set := &localSnapshot{id: id, snapshot: Snapshot{ID: id, VolumePath: volumes[0]}}
	set.record = filepath.Join(directory, id)
	if err = os.WriteFile(set.record, nil, 0600); err != nil {
		set.record = ""
		return nil, errors.Join(fmt.Errorf("record VSS snapshot: %w", err), set.Close())
	}
	device, err := runShadow(ctx, "Get-MigrationShadowDevice", id)
	if err != nil || device == "" {
		if err == nil {
			err = errors.New("empty device path")
		}
		return nil, errors.Join(fmt.Errorf("resolve VSS snapshot %s: %w", id, err), set.Close())
	}
	set.snapshot.DevicePath = device
	return set, nil
}

type localSnapshot struct {
	mu       sync.Mutex
	id       string
	snapshot Snapshot
	record   string
	closed   bool
	remove   func(context.Context, string) error
}

func (s *localSnapshot) Snapshots() []Snapshot { return []Snapshot{s.snapshot} }

func (s *localSnapshot) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	remove := s.remove
	if remove == nil {
		remove = func(ctx context.Context, id string) error {
			_, err := runShadow(ctx, "Remove-MigrationShadow", id)
			return err
		}
	}
	if err := remove(ctx, s.id); err != nil {
		return fmt.Errorf("delete owned VSS snapshot %s: %w", s.id, err)
	}
	if s.record != "" {
		if err := os.Remove(s.record); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s.closed = true
	return nil
}

func ownedSnapshotDirectory() (string, error) {
	binary, err := os.Executable()
	if err != nil {
		return "", err
	}
	return ensureSnapshotDirectory(filepath.Join(filepath.Dir(binary), "State"))
}

func ensureSnapshotDirectory(state string) (string, error) {
	if err := os.MkdirAll(state, 0700); err != nil {
		return "", err
	}
	return snapshotDirectory(state)
}

func snapshotDirectory(state string) (string, error) {
	if _, err := os.Stat(state); err != nil {
		return "", err
	}
	directory := filepath.Join(state, "Snapshots")
	return directory, os.MkdirAll(directory, 0700)
}

// RemoveOwnedSnapshotsAt removes only the IDs recorded in the specified agent state.
func RemoveOwnedSnapshotsAt(ctx context.Context, state string) error {
	return removeOwnedSnapshotsAt(ctx, state, func(ctx context.Context, id string) error {
		_, err := runShadow(ctx, "Remove-MigrationShadow", id)
		return err
	})
}

func removeOwnedSnapshotsAt(ctx context.Context, state string, remove func(context.Context, string) error) error {
	directory, err := snapshotDirectory(state)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	files, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	var cleanupErrors []error
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(cleanupErrors, err)...)
		}
		id := file.Name()
		if !file.Type().IsRegular() || !shadowIDPattern.MatchString(id) {
			continue
		}
		if err = remove(ctx, id); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete owned VSS snapshot %s: %w", id, err))
			continue
		}
		if err = os.Remove(filepath.Join(directory, id)); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("delete ownership record %s: %w", id, err))
			}
		}
	}
	return errors.Join(cleanupErrors...)
}

func runShadow(ctx context.Context, command, argument string) (string, error) {
	// The only arguments are locally validated volume paths and snapshot IDs.
	call := "\ntry { " + command + " '" + argument + "' } catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }\n"
	output, err := winps.Run(ctx, shadowScript+call, nil)
	return strings.TrimSpace(string(output)), err
}
