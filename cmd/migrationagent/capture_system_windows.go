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

type systemGeometry struct {
	Volume    string
	Disk      uint32
	Sector    uint32
	DiskBytes int64
	Offset    int64
	Size      int64
}

func querySystemGeometry(ctx context.Context, output string) (systemGeometry, error) {
	destination, err := vss.VolumePathForDirectory(filepath.Dir(output))
	if err != nil {
		return systemGeometry{}, err
	}
	const script = `
$ErrorActionPreference = 'Stop'
$letter = $env:SystemDrive.TrimEnd(':')
$partition = Get-Partition -DriveLetter $letter
$volume = Get-Volume -DriveLetter $letter
$disk = Get-Disk -Number $partition.DiskNumber
$staging = @(Get-Partition | Where-Object { $_.AccessPaths -contains $destination })
if ($staging.Count -ne 1 -or $staging[0].DiskNumber -eq $disk.Number) {
    throw 'Capture output must be on a separate local disk.'
}
if (!$partition.IsBoot -or !$disk.IsSystem -or $disk.PartitionStyle -ne 'GPT' -or
    $volume.FileSystem -ne 'NTFS' -or $disk.IsOffline) {
    throw 'Capture requires the running Windows NTFS partition and EFI system partition on the same GPT disk.'
}
@{
    Volume = $volume.Path
    Disk = $disk.Number
    Sector = $disk.LogicalSectorSize
    DiskBytes = $disk.Size
    Offset = $partition.Offset
    Size = $partition.Size
} | ConvertTo-Json -Compress
`
	query, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	data, err := winps.Run(query, "$destination = '"+strings.ReplaceAll(destination, "'", "''")+"'\n"+script, nil)
	if err != nil {
		return systemGeometry{}, fmt.Errorf("query Windows system disk: %w", err)
	}
	var geometry systemGeometry
	if err := json.Unmarshal(data, &geometry); err != nil {
		return systemGeometry{}, fmt.Errorf("decode Windows system disk geometry: %w", err)
	}
	if geometry.Volume == "" || geometry.Offset <= 0 || geometry.Size <= 0 ||
		geometry.Offset >= geometry.DiskBytes || geometry.Size > geometry.DiskBytes-geometry.Offset {
		return systemGeometry{}, errors.New("invalid Windows system disk geometry")
	}
	return geometry, nil
}

func captureSystem(ctx context.Context, stdout, stderr io.Writer, output, basePath string) error {
	geometry, err := querySystemGeometry(ctx, output)
	if err != nil {
		return err
	}
	var result struct {
		Partition         systemdisk.Partition    `json:"partition"`
		DiskBytes         int64                   `json:"diskBytes"`
		SectorSize        uint32                  `json:"sectorSize"`
		SnapshotBytes     int64                   `json:"snapshotBytes"`
		BackupBootMatches bool                    `json:"backupBootMatches"`
		Delta             *replication.DeltaStats `json:"delta,omitempty"`
	}
	err = publishFile(output, func(file *os.File) (err error) {
		disk, err := blockreader.OpenPhysicalDisk(geometry.Disk, geometry.Sector, geometry.DiskBytes)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, disk.Close()) }()
		layout, err := systemdisk.ReadLayout(disk, geometry.Sector)
		if err != nil {
			return err
		}
		for _, partition := range layout.Partitions {
			if partition.Offset == geometry.Offset && partition.Size == geometry.Size {
				result.Partition = partition
				continue
			}
			switch partition.Kind {
			case "efi", "msr", "recovery":
			default:
				return fmt.Errorf("unsupported additional GPT partition %d (%s)", partition.Number, partition.Kind)
			}
		}
		if result.Partition.Kind != "basic-data" {
			return errors.New("Windows boot volume does not match a GPT basic data partition")
		}
		result.DiskBytes, result.SectorSize = layout.DiskBytes, layout.SectorSize
		number := result.Partition.Number
		var base *localImage
		var baseLayout systemdisk.Layout
		if basePath != "" {
			base, err = openImage(basePath)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, base.Close()) }()
			baseLayout, err = systemdisk.ReadLayout(base, geometry.Sector)
			if err != nil {
				return fmt.Errorf("read base GPT: %w", err)
			}
			if err := systemdisk.ComparePreservedRegions(ctx, base, baseLayout, disk, layout, number); err != nil {
				return err
			}
		}
		return withSnapshot(ctx, vss.NewSystemProvider(stderr), geometry.Volume, func(snapshot blockreader.Reader) error {
			if err := systemdisk.ValidateSnapshotBoot(snapshot, result.Partition.Size, geometry.Sector); err != nil {
				return err
			}
			result.SnapshotBytes, result.BackupBootMatches = snapshot.Size(), true
			if base == nil {
				return systemdisk.Assemble(ctx, file, disk, layout, number, snapshot)
			}
			stats, err := systemdisk.Delta(ctx, file, base, baseLayout, number, snapshot)
			result.Delta = &stats
			return err
		})
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}
