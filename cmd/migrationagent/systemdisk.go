package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
)

func runSystemDisk(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	disk := flags.String("disk", "", "offline RAW GPT disk image")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	var partition *int
	var output, input *string
	var check *bool
	var infoTarget *string
	var expectedSHA256, expectedTargetSHA256 *string
	direct := command == "gpt-apply-direct"
	if command == "gpt-info" {
		infoTarget = flags.String("target", "", "offline Linux block device to inspect without writing")
	} else {
		partition = flags.Int("partition", 0, "one-based GPT partition number")
		if direct {
			output = flags.String("target", "", "offline Linux block device to update in place")
			check = flags.Bool("check", false, "validate the offline target without writing")
			expectedSHA256 = flags.String("expected-sha256", "", "require the verified final partition SHA-256 before any writes")
			expectedTargetSHA256 = flags.String("expected-target-sha256", "", "require the starting target partition SHA-256 before any writes")
		} else if command != "gpt-partition-hash" {
			output = flags.String("output", "", "new RAW output file")
		}
	}
	if command == "gpt-assemble" || command == "gpt-delta" {
		input = flags.String("volume", "", "replacement NTFS partition image")
	}
	if command == "gpt-apply" || direct {
		input = flags.String("delta", "", "NTFS partition delta")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	hasInfoTarget := infoTarget != nil && *infoTarget != ""
	hasDiskImage := *disk != ""
	if flags.NArg() != 0 || hasDiskImage == hasInfoTarget || (*sector != 512 && *sector != 4096) ||
		(partition != nil && *partition <= 0) || (output != nil && *output == "") || (input != nil && *input == "") {
		flags.Usage()
		return 2
	}

	var err error
	if direct {
		finalHash, parseErr := directSHA256(*expectedSHA256)
		if parseErr != nil {
			fmt.Fprintln(stderr, "migrationagent: expected SHA-256", parseErr)
			return 2
		}
		targetHash, parseErr := directSHA256(*expectedTargetSHA256)
		if parseErr != nil {
			fmt.Fprintln(stderr, "migrationagent: expected target SHA-256", parseErr)
			return 2
		}
		hashes := systemdisk.DirectHashes{Final: finalHash, Target: targetHash}
		err = applyDirect(ctx, stdout, *disk, *output, *input, uint32(*sector), *partition, *check, hashes)
	} else if hasInfoTarget {
		err = directTargetInfo(stdout, *infoTarget, uint32(*sector))
	} else {
		err = systemDisk(ctx, stdout, command, *disk, uint32(*sector), partition, output, input)
	}
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		if errors.Is(err, systemdisk.ErrUnexpectedTargetSHA256) {
			return 3
		}
		return 1
	}
	return 0
}

func directTargetInfo(stdout io.Writer, path string, sector uint32) error {
	target, err := openDirectTarget(path, true)
	if err != nil {
		return err
	}
	defer target.Close()
	layout, err := systemdisk.ReadLayout(target, sector)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(layout)
}

func directSHA256(value string) (*[sha256.Size]byte, error) {
	if value == "" {
		return nil, nil
	}
	digest, err := hex.DecodeString(value)
	if err != nil || len(digest) != sha256.Size {
		return nil, errors.New("must have 64 hexadecimal characters")
	}
	result := [sha256.Size]byte(digest)
	return &result, nil
}

func systemDisk(ctx context.Context, stdout io.Writer, command, diskPath string, sector uint32, partition *int, output, input *string) error {
	disk, err := openImage(diskPath)
	if err != nil {
		return err
	}
	defer disk.Close()
	layout, err := systemdisk.ReadLayout(disk, sector)
	if err != nil {
		return err
	}
	if command == "gpt-info" {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(layout)
	}
	if command == "gpt-partition-hash" {
		hash, err := systemdisk.PartitionSHA256(ctx, disk, layout, *partition)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(map[string]string{"sha256": hex.EncodeToString(hash[:])})
	}
	if command == "gpt-extract" {
		return publishFile(*output, func(file *os.File) error {
			return systemdisk.Extract(ctx, file, disk, layout, *partition)
		})
	}
	replacement, err := openImage(*input)
	if err != nil {
		return err
	}
	defer replacement.Close()
	var stats replication.DeltaStats
	err = publishFile(*output, func(file *os.File) error {
		switch command {
		case "gpt-apply":
			return systemdisk.Apply(ctx, file, disk, layout, *partition, replacement)
		case "gpt-delta":
			var err error
			stats, err = systemdisk.Delta(ctx, file, disk, layout, *partition, replacement)
			return err
		default:
			return systemdisk.Assemble(ctx, file, disk, layout, *partition, replacement)
		}
	})
	if err == nil && command == "gpt-delta" {
		err = json.NewEncoder(stdout).Encode(stats)
	}
	return err
}

func applyDirect(ctx context.Context, stdout io.Writer, diskPath, targetPath, deltaPath string, sector uint32, partition int, check bool, expected systemdisk.DirectHashes) error {
	disk, err := openImage(diskPath)
	if err != nil {
		return err
	}
	defer disk.Close()
	delta, err := openImage(deltaPath)
	if err != nil {
		return err
	}
	defer delta.Close()
	target, err := openDirectTarget(targetPath, check)
	if err != nil {
		return err
	}
	var stats systemdisk.DirectStats
	if check {
		stats, err = systemdisk.CheckDirect(ctx, target, disk, sector, partition, delta, expected)
	} else {
		stats, err = systemdisk.ApplyDirect(ctx, target, disk, sector, partition, delta, expected)
	}
	if err := errors.Join(err, target.Close()); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(stats)
}
