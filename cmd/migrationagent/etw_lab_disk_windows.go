package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"migrationagent-windows/internal/blockreader"
	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
	"migrationagent-windows/internal/vss"
	"migrationagent-windows/internal/winps"
)

func captureLabWholeDisk(ctx context.Context, drive, output string, allocation, progress bool, stdout, stderr io.Writer) error {
	if progress {
		if _, err := os.Lstat(output + ".progress"); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return fmt.Errorf("check lab progress marker: %w", err)
			}
			return errors.New("lab progress marker already exists")
		}
	}
	volume, err := vss.VolumePathForDrive(drive)
	if err != nil {
		return err
	}
	destination, err := vss.VolumePathForDirectory(filepath.Dir(output))
	if err != nil {
		return err
	}
	const script = `
$ErrorActionPreference = 'Stop'
$volumeObject = Get-Volume -Path $volume
$partition = @(Get-Partition -Volume $volumeObject)
$staging = @(Get-Partition | Where-Object { $_.AccessPaths -contains $destination })
if ($partition.Count -ne 1 -or $staging.Count -ne 1) { throw 'Lab capture requires one identifiable source and output partition.' }
$partition = $partition[0]
$disk = Get-Disk -Number $partition.DiskNumber
if ($disk.IsBoot -or $disk.IsSystem -or $partition.IsBoot -or $partition.IsSystem -or $disk.IsOffline -or
    $disk.Number -eq $staging[0].DiskNumber -or $disk.PartitionStyle -ne 'GPT' -or
    $volumeObject.FileSystem -ne 'NTFS' -or !$disk.UniqueId) {
    throw 'Select an online non-system GPT NTFS lab disk, separate from the output disk.'
}
@{ Disk = $disk.Number; DiskBytes = $disk.Size; Sector = $disk.LogicalSectorSize; Offset = $partition.Offset; Size = $partition.Size; Volume = $volume; DiskId = $disk.UniqueId } | ConvertTo-Json -Compress
`
	var g struct {
		systemGeometry
		DiskID string `json:"diskId"`
	}
	data, err := winps.Run(ctx, "$volume = '"+strings.ReplaceAll(volume, "'", "''")+"'\n$destination = '"+strings.ReplaceAll(destination, "'", "''")+"'\n"+script, stderr)
	if err != nil {
		return fmt.Errorf("query lab disk: %w", err)
	}
	if err := json.Unmarshal(data, &g); err != nil {
		return err
	}
	if g.DiskID == "" || g.Offset <= 0 || g.Size <= 0 || g.Offset > g.DiskBytes || g.Size > g.DiskBytes-g.Offset {
		return errors.New("invalid lab disk identity or geometry")
	}
	result := struct {
		Size                      int64                             `json:"size"`
		SnapshotID                string                            `json:"snapshotId"`
		PartitionOffset           int64                             `json:"partitionOffset"`
		PartitionSize             int64                             `json:"partitionSize"`
		OutsideSHA256             string                            `json:"outsidePartitionSha256"`
		SnapshotRequestStartedUTC string                            `json:"snapshotRequestStartedUtc"`
		SnapshotReadyUTC          string                            `json:"snapshotReadyUtc"`
		Composition               string                            `json:"composition"`
		AllocationBitmap          *blockreader.NTFSAllocationBitmap `json:"allocationBitmap,omitempty"`
	}{Size: g.DiskBytes, PartitionOffset: g.Offset, PartitionSize: g.Size, Composition: "VSS NTFS partition plus physical disk outside partition; outside bytes verified before, in image and after capture"}
	err = publishFile(output, func(file *os.File) (err error) {
		disk, err := blockreader.OpenPhysicalDisk(g.Disk, g.Sector, g.DiskBytes)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, disk.Close()) }()
		layout, err := systemdisk.ReadLayout(disk, g.Sector)
		if err != nil {
			return err
		}
		found := false
		for _, p := range layout.Partitions {
			if p.Offset == g.Offset && p.Size == g.Size && p.Kind == "basic-data" {
				found = true
			} else if p.Kind != "msr" {
				return errors.New("lab disk must contain only the selected NTFS partition and optional MSR")
			}
		}
		if !found {
			return errors.New("lab NTFS partition does not match the physical GPT")
		}
		before, err := hashLabDiskOutside(ctx, disk, g.Offset, g.Size)
		if err != nil {
			return err
		}
		result.SnapshotRequestStartedUTC = time.Now().UTC().Format(time.RFC3339Nano)
		return withSnapshotDetails(ctx, vss.NewLocalProvider(stderr), volume, func(snapshot vss.Snapshot, frozen blockreader.Reader) error {
			result.SnapshotReadyUTC = time.Now().UTC().Format(time.RFC3339Nano)
			result.SnapshotID = snapshot.ID
			if frozen.Size() != g.Size {
				return errors.New("VSS length differs from the lab partition")
			}
			if err := systemdisk.ValidateSnapshotBoot(frozen, g.Size, g.Sector); err != nil {
				return err
			}
			if allocation {
				bitmap, err := blockreader.ReadNTFSAllocationBitmap(ctx, frozen)
				if err != nil {
					return err
				}
				result.AllocationBitmap = &bitmap
			}
			var destination io.Writer = file
			if progress {
				destination = &labProgressWriter{writer: file, marker: output + ".progress", afterMark: func() error {
					// The probe never completes an image: pause with VSS open until
					// interrupted, or fail and clean up if the supervisor misses it.
					return waitLabCaptureInterruption(ctx, 30*time.Second)
				}}
			}
			if err := replication.Copy(ctx, destination, labDiskView{disk: disk, snapshot: frozen, offset: g.Offset, size: g.Size}); err != nil {
				return err
			}
			image := &localImage{File: file, size: g.DiskBytes}
			captured, err := hashLabDiskOutside(ctx, image, g.Offset, g.Size)
			if err != nil {
				return err
			}
			after, err := hashLabDiskOutside(ctx, disk, g.Offset, g.Size)
			if err != nil {
				return err
			}
			if before != captured || captured != after {
				return errors.New("disk bytes outside the VSS partition changed during lab capture")
			}
			result.OutsideSHA256 = captured
			return nil
		})
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}
