package vss

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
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
	diagnostics io.Writer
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
	// Wait for the create response even on cancellation so the snapshot ID can be reclaimed.
	id, err := runShadow(context.WithoutCancel(ctx), "New-MigrationShadow", volumes[0])
	if err != nil {
		return nil, fmt.Errorf("create VSS snapshot: %w", err)
	}
	if !shadowIDPattern.MatchString(id) {
		return nil, errors.New("VSS did not return a valid snapshot ID")
	}
	if p.diagnostics != nil {
		fmt.Fprintln(p.diagnostics, "vss: created snapshot", id)
	}

	set := &localSnapshot{id: id, snapshot: Snapshot{VolumePath: volumes[0]}}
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
	closed   bool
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
	if _, err := runShadow(ctx, "Remove-MigrationShadow", s.id); err != nil {
		return fmt.Errorf("delete owned VSS snapshot %s: %w", s.id, err)
	}
	s.closed = true
	return nil
}

func runShadow(ctx context.Context, command, argument string) (string, error) {
	// The only arguments are locally validated volume paths and snapshot IDs.
	call := "\ntry { " + command + " '" + argument + "' } catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }\n"
	output, err := winps.Run(ctx, shadowScript+call, nil)
	return strings.TrimSpace(string(output)), err
}
