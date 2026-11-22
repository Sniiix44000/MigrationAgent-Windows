package main

import (
	"context"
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
	direct := command == "gpt-apply-direct"
	if command != "gpt-info" {
		partition = flags.Int("partition", 0, "one-based GPT partition number")
		if direct {
			output = flags.String("target", "", "offline Linux block device to update in place")
		} else {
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
	if flags.NArg() != 0 || *disk == "" || (*sector != 512 && *sector != 4096) ||
		(partition != nil && (*partition <= 0 || *output == "")) || (input != nil && *input == "") {
		flags.Usage()
		return 2
	}

	if err := systemDisk(ctx, stdout, command, *disk, uint32(*sector), partition, output, input); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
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
	if command == "gpt-apply-direct" {
		target, err := openDirectTarget(*output)
		if err != nil {
			return err
		}
		applyErr := systemdisk.ApplyDirect(ctx, target, disk, sector, *partition, replacement)
		return errors.Join(applyErr, target.Close())
	}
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
