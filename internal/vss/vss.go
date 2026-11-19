// Package vss defines the contract for a future Windows VSS requester.
package vss

import "context"

// Provider creates snapshots for all requested volume GUID paths in a single set.
// On failure it releases resources it acquired during creation.
type Provider interface {
	CreateSet(ctx context.Context, volumePaths []string) (SnapshotSet, error)
}

// SnapshotSet owns the snapshots and their device paths. Keep it open until all
// readers have closed. Close is idempotent and reports any cleanup error.
type SnapshotSet interface {
	Snapshots() []Snapshot
	Close() error
}

type Snapshot struct {
	VolumePath string
	DevicePath string
}
