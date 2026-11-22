package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"migrationagent-windows/internal/blockreader"
	"migrationagent-windows/internal/systemdisk"
)

func runSnapshotInfo(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("snapshot-info", flag.ContinueOnError)
	flags.SetOutput(stderr)
	device := flags.String("snapshot", "", "existing local VSS shadow copy device path")
	base := flags.String("base", "", "optional full NTFS partition reference to validate")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *device == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if err := snapshotInfo(ctx, stdout, *device, *base); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func snapshotInfo(ctx context.Context, stdout io.Writer, device, basePath string) (err error) {
	source, err := blockreader.NewSnapshotOpener().Open(ctx, device)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	primary := make([]byte, source.Alignment())
	if len(primary) < 512 {
		return errors.New("snapshot does not expose an NTFS boot sector")
	}
	n, err := source.ReadAt(primary, 0)
	if err != nil || n != len(primary) {
		return errors.Join(err, io.ErrUnexpectedEOF)
	}
	if string(primary[3:11]) != "NTFS    " || primary[510] != 0x55 || primary[511] != 0xaa ||
		uint32(binary.LittleEndian.Uint16(primary[11:13])) != source.Alignment() {
		return errors.New("invalid NTFS snapshot boot sector")
	}
	report := struct {
		SnapshotBytes      int64  `json:"snapshotBytes"`
		LogicalSectorBytes uint32 `json:"logicalSectorBytes"`
		SectorsPerCluster  uint8  `json:"sectorsPerCluster"`
		NTFSTotalSectors   uint64 `json:"ntfsTotalSectors"`
		BackupBootMatches  bool   `json:"backupBootMatches"`
		PartitionBytes     int64  `json:"partitionBytes,omitempty"`
		PartitionTailBytes int64  `json:"partitionTailBytes,omitempty"`
	}{
		SnapshotBytes: source.Size(), LogicalSectorBytes: source.Alignment(),
		SectorsPerCluster: primary[13], NTFSTotalSectors: binary.LittleEndian.Uint64(primary[40:48]),
	}
	last := make([]byte, len(primary))
	n, err = source.ReadAt(last, source.Size()-int64(len(last)))
	if err != nil || n != len(last) {
		return fmt.Errorf("read final snapshot sector: %w", errors.Join(err, io.ErrUnexpectedEOF))
	}
	report.BackupBootMatches = bytes.Equal(primary, last)
	if basePath != "" {
		base, err := openImage(basePath)
		if err != nil {
			return err
		}
		defer base.Close()
		completed, err := systemdisk.CompleteNTFSSnapshot(base, source, source.Alignment())
		if err != nil {
			return err
		}
		report.PartitionBytes = completed.Size()
		report.PartitionTailBytes = completed.Size() - source.Size()
	}
	return json.NewEncoder(stdout).Encode(report)
}
