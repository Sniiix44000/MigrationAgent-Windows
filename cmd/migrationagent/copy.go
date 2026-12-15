package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"migrationagent-windows/internal/blockreader"
	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
	"migrationagent-windows/internal/vss"
)

func runCopy(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("output", "", "new output file")
	base := flags.String("base", "", "base RAW image")
	var volume, current, delta *string
	var candidateOffsets *string
	var completeNTFSTail *bool
	var labWholeDisk *bool
	var labAllocationBitmap *bool
	var labProgressMarker *bool
	var fileID *uint64
	switch command {
	case "capture":
		volume = flags.String("volume", "", "NTFS data drive letter")
		completeNTFSTail = flags.Bool("complete-ntfs-tail", false, "complete a verified GPT NTFS partition tail using its reference")
		labWholeDisk = flags.Bool("lab-whole-disk", false, "experimental non-system GPT lab disk: NTFS from VSS, all other sectors from a pinned physical reader")
		labAllocationBitmap = flags.Bool("lab-allocation-bitmap", false, "read NTFS allocation bitmap from the same VSS snapshot during lab whole-disk capture")
		labProgressMarker = flags.Bool("lab-progress-marker", false, "lab interruption probe: mark and pause after the first MiB, then abort")
	case "delta":
		current = flags.String("current", "", "current RAW image")
	case "apply":
		delta = flags.String("delta", "", "delta file")
	case "compare-cbt":
		current = flags.String("current", "", "current RAW image")
		candidateOffsets = flags.String("offsets", "", "comma-separated candidate block offsets")
	case "usn-checkpoint":
		volume = flags.String("volume", "", "NTFS drive letter")
	case "file-extents":
		volume = flags.String("volume", "", "NTFS drive letter")
		fileID = flags.Uint64("file-id", 0, "64-bit NTFS file reference from the USN report")
	}
	var checkpointPath *string
	if command == "usn-checkpoint" {
		checkpointPath = flags.String("checkpoint", "", "checkpoint JSON path")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || (candidateOffsets == nil && checkpointPath == nil && fileID == nil && *output == "") || (volume != nil && *volume == "") ||
		(checkpointPath != nil && (*checkpointPath == "" || *volume == "")) ||
		(fileID != nil && (*volume == "" || *fileID == 0)) ||
		(completeNTFSTail != nil && *completeNTFSTail && *base == "") ||
		(current != nil && (*current == "" || *base == "")) || (delta != nil && (*delta == "" || *base == "")) ||
		(candidateOffsets != nil && (*current == "" || *base == "")) {
		flags.Usage()
		return 2
	}
	if fileID != nil {
		report, err := replication.ReadNTFSFileExtents(ctx, *volume, *fileID)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(report); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		return 0
	}
	if labWholeDisk != nil && *labWholeDisk {
		if *base != "" || *completeNTFSTail {
			fmt.Fprintln(stderr, "migrationagent: lab whole-disk capture requires a new base without tail replacement")
			return 2
		}
		if err := captureLabWholeDisk(ctx, *volume, *output, *labAllocationBitmap, *labProgressMarker, stdout, stderr); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		return 0
	}
	if labProgressMarker != nil && *labProgressMarker {
		fmt.Fprintln(stderr, "migrationagent: lab progress marker requires lab whole-disk capture")
		return 2
	}
	if labAllocationBitmap != nil && *labAllocationBitmap {
		fmt.Fprintln(stderr, "migrationagent: lab allocation bitmap requires lab whole-disk capture")
		return 2
	}
	if checkpointPath != nil {
		var previous *replication.USNCheckpoint
		loaded, err := replication.LoadUSNCheckpoint(*checkpointPath)
		if err == nil {
			previous = &loaded
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 2
		}
		report, err := replication.ReadNTFSJournal(ctx, *volume, previous, 0)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		if err = replication.SaveUSNCheckpoint(*checkpointPath, report.Checkpoint); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		if err = json.NewEncoder(stdout).Encode(report); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		return 0
	}
	if candidateOffsets != nil {
		offsets, err := parseCandidateOffsets(*candidateOffsets)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 2
		}
		original, err := openImage(*base)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		defer original.Close()
		revised, err := openImage(*current)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		defer revised.Close()
		stats, err := replication.CompareChangedBlocks(ctx, original, revised, offsets)
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(stats); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		return 0
	}

	var volumePath string
	if volume != nil {
		var err error
		volumePath, err = vss.VolumePathForDrive(*volume)
		if err == nil {
			var destination string
			destination, err = vss.VolumePathForDirectory(filepath.Dir(*output))
			if err == nil && strings.EqualFold(destination, volumePath) {
				err = errors.New("capture output must be on a different volume")
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
	}

	var stats replication.DeltaStats
	var partitionTailBytes int64
	var snapshotID string
	err := publishFile(*output, func(file *os.File) error {
		if volume != nil && *base == "" {
			return withSnapshotDetails(ctx, vss.NewLocalProvider(stderr), volumePath, func(snapshot vss.Snapshot, source blockreader.Reader) error {
				snapshotID = snapshot.ID
				stats.Size = source.Size()
				return replication.Copy(ctx, file, source)
			})
		}
		original, err := openImage(*base)
		if err != nil {
			return err
		}
		defer original.Close()
		stats.Size = original.Size()
		switch {
		case delta != nil:
			patch, err := openImage(*delta)
			if err != nil {
				return err
			}
			defer patch.Close()
			return replication.Apply(ctx, file, original, patch.File)
		case current != nil:
			revised, err := openImage(*current)
			if err != nil {
				return err
			}
			defer revised.Close()
			stats, err = replication.Delta(ctx, file, original, revised)
			return err
		default:
			return withSnapshot(ctx, vss.NewLocalProvider(stderr), volumePath, func(source blockreader.Reader) error {
				var current replication.Image = source
				if *completeNTFSTail {
					current, err = systemdisk.CompleteNTFSSnapshot(original, source, source.Alignment())
					if err != nil {
						return err
					}
					partitionTailBytes = current.Size() - source.Size()
				}
				stats, err = replication.Delta(ctx, file, original, current)
				return err
			})
		}
	})
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}

	result := struct {
		replication.DeltaStats
		PartitionTailBytes int64  `json:"partitionTailBytes,omitempty"`
		SnapshotID         string `json:"snapshotId,omitempty"`
	}{stats, partitionTailBytes, snapshotID}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func parseCandidateOffsets(value string) ([]int64, error) {
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	offsets := make([]int64, 0, len(parts))
	for _, part := range parts {
		offset, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid candidate offset %q", part)
		}
		offsets = append(offsets, offset)
	}
	return offsets, nil
}

func withSnapshot(ctx context.Context, provider vss.Provider, volume string, process func(blockreader.Reader) error) (err error) {
	return withSnapshotDetails(ctx, provider, volume, func(_ vss.Snapshot, reader blockreader.Reader) error {
		return process(reader)
	})
}

func withSnapshotDetails(ctx context.Context, provider vss.Provider, volume string, process func(vss.Snapshot, blockreader.Reader) error) (err error) {
	set, err := provider.CreateSet(ctx, []string{volume})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, set.Close()) }()

	snapshots := set.Snapshots()
	if len(snapshots) != 1 {
		return errors.New("VSS provider returned an unexpected snapshot count")
	}
	reader, err := blockreader.NewSnapshotOpener().Open(ctx, snapshots[0].DevicePath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	return process(snapshots[0], reader)
}

type localImage struct {
	*os.File
	size int64
}

func (f *localImage) Size() int64 { return f.size }

func openImage(path string) (*localImage, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Join(fmt.Errorf("%q is not a regular file", path), file.Close())
	}
	return &localImage{File: file, size: info.Size()}, nil
}

func publishFile(path string, write func(*os.File) error) (result error) {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("output already exists: %s", path)
	}

	file, err := os.CreateTemp(filepath.Dir(path), ".migrationagent-*")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			if result == nil {
				result = fmt.Errorf("output was published at %s", path)
			}
			result = errors.Join(result, fmt.Errorf("remove temporary output %s: %w", file.Name(), err))
		}
	}()
	if err := write(file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	// Publishing through an exclusive hard link preserves a competing or pre-existing output.
	return os.Link(file.Name(), path)
}
