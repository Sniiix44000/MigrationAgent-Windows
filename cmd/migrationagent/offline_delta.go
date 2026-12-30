package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
)

func runOfflineDelta(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("gpt-delta-offline", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "verified RAW GPT disk image when no manifest is supplied")
	expected := flags.String("base-sha256", "", "trusted SHA-256 of the entire base image")
	source := flags.String("source", "", "unmounted read-only Linux GPT block device")
	sourceImage := flags.String("source-image", "", "offline RAW GPT image for rehearsal")
	manifestPath := flags.String("manifest", "", "block manifest created from the verified base")
	manifestDigest := flags.String("manifest-sha256", "", "trusted SHA-256 of the block manifest")
	output := flags.String("output", "", "new whole-disk delta file")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	hash, err := directSHA256(*expected)
	manifestHash, manifestErr := directSHA256(*manifestDigest)
	if err != nil || hash == nil || flags.NArg() != 0 || *output == "" || (*base == "") == (*manifestPath == "") ||
		manifestErr != nil || (*manifestPath == "") != (manifestHash == nil) ||
		(*source == "") == (*sourceImage == "") || (*sector != 512 && *sector != 4096) {
		flags.Usage()
		return 2
	}
	err = offlineDelta(ctx, stdout, *base, *source, *sourceImage, *output, uint32(*sector), *hash, *manifestPath, manifestHash)
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func offlineDelta(ctx context.Context, stdout io.Writer, basePath, devicePath, sourceImage, output string, sector uint32, expected [sha256.Size]byte, manifestPath string, manifestHash *[sha256.Size]byte) error {
	started := time.Now()
	var err error
	var source *localImage
	if devicePath != "" {
		source, err = openOfflineSource(devicePath, sector)
	} else {
		source, err = openImage(sourceImage)
	}
	if err != nil {
		return err
	}
	defer source.Close()
	sourceLayout, err := systemdisk.ReadLayout(source, sector)
	if err != nil {
		return fmt.Errorf("read source GPT: %w", err)
	}
	var base, manifest *localImage
	if manifestPath != "" {
		manifest, err = openImage(manifestPath)
		if err != nil {
			return err
		}
		defer manifest.Close()
	} else {
		base, err = openImage(basePath)
		if err != nil {
			return err
		}
		defer base.Close()
		baseLayout, err := systemdisk.ReadLayout(base, sector)
		if err != nil {
			return fmt.Errorf("read base GPT: %w", err)
		}
		if err := systemdisk.CompareDiskIdentity(baseLayout, sourceLayout); err != nil {
			return err
		}
	}
	var result replication.VerifiedDelta
	if err := publishFile(output, func(file *os.File) error {
		var err error
		if manifest != nil {
			disk := replication.ManifestDisk{GUID: sourceLayout.DiskGUID(), SectorSize: sector}
			result, err = replication.DeltaFromManifest(ctx, file, source, manifest, expected, *manifestHash, disk)
		} else {
			result, err = replication.DeltaVerifiedBase(ctx, file, base, source, expected)
		}
		return err
	}); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(struct {
		replication.VerifiedDelta
		ElapsedMilliseconds int64 `json:"elapsedMilliseconds"`
	}{result, time.Since(started).Milliseconds()})
}

func runBlockManifest(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("gpt-block-manifest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "verified RAW GPT disk image")
	expected := flags.String("base-sha256", "", "trusted SHA-256 of the entire base image")
	output := flags.String("output", "", "new block manifest file")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	hash, err := directSHA256(*expected)
	if err != nil || hash == nil || flags.NArg() != 0 || *base == "" || *output == "" || (*sector != 512 && *sector != 4096) {
		flags.Usage()
		return 2
	}
	if err := blockManifest(ctx, stdout, *base, *output, *hash, uint32(*sector)); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func blockManifest(ctx context.Context, stdout io.Writer, basePath, output string, expected [sha256.Size]byte, sector uint32) error {
	base, err := openImage(basePath)
	if err != nil {
		return err
	}
	defer base.Close()
	layout, err := systemdisk.ReadLayout(base, sector)
	if err != nil {
		return fmt.Errorf("read base GPT: %w", err)
	}
	if layout.DiskGUID() == ([16]byte{}) {
		return errors.New("base GPT disk GUID is missing")
	}
	var digest [sha256.Size]byte
	disk := replication.ManifestDisk{GUID: layout.DiskGUID(), SectorSize: sector}
	if err := publishFile(output, func(file *os.File) error {
		var err error
		digest, err = replication.WriteBlockManifest(ctx, file, base, expected, disk)
		return err
	}); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]string{"manifestSha256": hex.EncodeToString(digest[:])})
}

func runOfflineApply(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("gpt-apply-offline", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "verified RAW GPT disk image")
	patch := flags.String("delta", "", "whole-disk delta")
	expected := flags.String("expected-sha256", "", "verified SHA-256 from the offline source")
	output := flags.String("output", "", "new candidate RAW image")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	hash, err := directSHA256(*expected)
	if err != nil || hash == nil || flags.NArg() != 0 || *base == "" || *patch == "" || *output == "" ||
		(*sector != 512 && *sector != 4096) {
		flags.Usage()
		return 2
	}
	if err := offlineApply(ctx, stdout, *base, *patch, *output, uint32(*sector), *hash); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func offlineApply(ctx context.Context, stdout io.Writer, basePath, deltaPath, output string, sector uint32, expected [sha256.Size]byte) error {
	started := time.Now()
	base, err := openImage(basePath)
	if err != nil {
		return err
	}
	defer base.Close()
	baseLayout, err := systemdisk.ReadLayout(base, sector)
	if err != nil {
		return fmt.Errorf("read base GPT: %w", err)
	}
	patch, err := openImage(deltaPath)
	if err != nil {
		return err
	}
	defer patch.Close()
	if err := publishFile(output, func(file *os.File) error {
		writer := &sparseOfflineImage{file: file, zero: make([]byte, 4096)}
		digest, err := replication.ApplyVerified(ctx, writer, base, patch)
		if err != nil {
			return err
		}
		if digest != expected {
			return errors.New("candidate SHA-256 does not match the verified source")
		}
		if err := file.Truncate(base.size); err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		layout, err := systemdisk.ReadLayout(&localImage{File: file, size: info.Size()}, sector)
		if err != nil {
			return fmt.Errorf("read candidate GPT: %w", err)
		}
		return systemdisk.CompareDiskIdentity(baseLayout, layout)
	}); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(struct {
		FinalSHA256         string `json:"finalSha256"`
		ElapsedMilliseconds int64  `json:"elapsedMilliseconds"`
	}{hex.EncodeToString(expected[:]), time.Since(started).Milliseconds()})
}

// The destination is a new regular file, so an unwritten range reads back as zeros.
type sparseOfflineImage struct {
	file *os.File
	zero []byte
}

func (image *sparseOfflineImage) Write(data []byte) (int, error) {
	written := 0
	for len(data) != 0 {
		size := min(len(data), len(image.zero))
		block := data[:size]
		if bytes.Equal(block, image.zero[:size]) {
			if _, err := image.file.Seek(int64(size), io.SeekCurrent); err != nil {
				return written, err
			}
		} else if n, err := image.file.Write(block); err != nil {
			return written + n, err
		}
		written += size
		data = data[size:]
	}
	return written, nil
}
