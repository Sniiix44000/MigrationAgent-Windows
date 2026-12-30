package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"migrationagent-windows/internal/ntfs"
	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
)

type countingImage struct {
	image ntfs.Image
	read  int64
}

func (counter *countingImage) ReadAt(data []byte, offset int64) (int, error) {
	read, err := counter.image.ReadAt(data, offset)
	counter.read += int64(read)
	return read, err
}

func (counter *countingImage) Size() int64 { return counter.image.Size() }

type mftVolumeReport struct {
	PartitionNumber int           `json:"partitionNumber"`
	PartitionOffset int64         `json:"partitionOffset"`
	PartitionSize   int64         `json:"partitionSize"`
	Geometry        ntfs.Geometry `json:"geometry"`
	RecordCount     uint64        `json:"recordCount"`
	EntryCount      int           `json:"entryCount"`
	Entries         []*ntfs.Entry `json:"entries"`
}

type mftReport struct {
	Version             int               `json:"version"`
	Provider            string            `json:"provider"`
	SectorSize          uint32            `json:"sectorSize"`
	DiskBytes           int64             `json:"diskBytes"`
	DiskGUID            string            `json:"diskGuid"`
	SectorCount         int64             `json:"-"`
	MetadataBytesRead   int64             `json:"metadataBytesRead"`
	ElapsedMilliseconds int64             `json:"elapsedMilliseconds"`
	Volumes             []mftVolumeReport `json:"volumes"`
}

type mftVolumeDiff struct {
	PartitionNumber int              `json:"partitionNumber"`
	PartitionOffset int64            `json:"partitionOffset"`
	PartitionSize   int64            `json:"partitionSize"`
	Geometry        ntfs.Geometry    `json:"geometry"`
	Summary         ntfs.DiffSummary `json:"diff"`
	CandidateBlocks int              `json:"candidateBlocks"`
}

type mftDiffReport struct {
	Version                  int                  `json:"version"`
	Provider                 string               `json:"provider"`
	SectorSize               uint32               `json:"sectorSize"`
	DiskBytes                int64                `json:"diskBytes"`
	DiskGUID                 string               `json:"diskGuid"`
	MetadataCandidateBlocks  int                  `json:"metadataCandidateBlocks"`
	CandidateBytesReadEach   int64                `json:"candidateFilterBytesReadPerImage"`
	FilterMilliseconds       int64                `json:"candidateFilterMilliseconds"`
	CandidateBlockCount      int                  `json:"candidateBlockCount"`
	CandidateBlockOffsets    []int64              `json:"candidateBlockOffsets"`
	CandidateSourceBytes     int64                `json:"candidateSourceBytes"`
	MetadataBytesReadBase    int64                `json:"metadataBytesReadBase"`
	MetadataBytesReadCurrent int64                `json:"metadataBytesReadCurrent"`
	IndexMilliseconds        int64                `json:"indexMilliseconds"`
	ScanMilliseconds         int64                `json:"scanMilliseconds"`
	ElapsedMilliseconds      int64                `json:"elapsedMilliseconds"`
	Volumes                  []mftVolumeDiff      `json:"volumes"`
	Comparison               replication.CBTStats `json:"comparison"`
	Qualified                bool                 `json:"qualified"`
}

func runMFTReportOffline(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mft-report-offline", flag.ContinueOnError)
	flags.SetOutput(stderr)
	imagePath := flags.String("image", "", "offline RAW GPT disk image")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *imagePath == "" || (*sector != 512 && *sector != 4096) {
		flags.Usage()
		return 2
	}
	report, err := buildMFTReport(ctx, *imagePath, uint32(*sector))
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:', MFT fallback required:", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func buildMFTReport(ctx context.Context, imagePath string, sector uint32) (mftReport, error) {
	started := time.Now()
	image, err := openImage(imagePath)
	if err != nil {
		return mftReport{}, err
	}
	defer image.Close()
	counter := &countingImage{image: image}
	layout, err := systemdisk.ReadLayout(counter, sector)
	if err != nil {
		return mftReport{}, fmt.Errorf("read GPT: %w", err)
	}
	report := mftReport{
		Version:    1,
		Provider:   "ntfs-mft-offline",
		SectorSize: sector,
		DiskBytes:  layout.DiskBytes,
		DiskGUID:   fmt.Sprintf("%x", layout.DiskGUID()),
		Volumes:    make([]mftVolumeReport, 0, 1),
	}
	ntfsCount := 0
	for _, partition := range layout.Partitions {
		isNTFS, err := probeNTFS(counter, partition)
		if err != nil {
			return mftReport{}, err
		}
		if !isNTFS {
			continue
		}
		ntfsCount++
		volume, err := ntfs.IndexVolume(ctx, counter, ntfs.Partition{
			Number: partition.Number, Offset: partition.Offset, Size: partition.Size,
		})
		if err != nil {
			return mftReport{}, fmt.Errorf("partition %d: %w", partition.Number, err)
		}
		report.Volumes = append(report.Volumes, mftVolumeReport{
			PartitionNumber: partition.Number,
			PartitionOffset: partition.Offset,
			PartitionSize:   partition.Size,
			Geometry:        volume.Geometry,
			RecordCount:     volume.RecordCount,
			EntryCount:      len(volume.Entries),
			Entries:         volume.Entries,
		})
	}
	if ntfsCount == 0 {
		return mftReport{}, errors.New("no NTFS partition found in the image")
	}
	report.MetadataBytesRead = counter.read
	report.ElapsedMilliseconds = time.Since(started).Milliseconds()
	return report, nil
}

func probeNTFS(image ntfs.Image, partition systemdisk.Partition) (bool, error) {
	if partition.Offset < 0 || partition.Size < 512 || partition.Offset > image.Size() ||
		partition.Size > image.Size()-partition.Offset {
		return false, fmt.Errorf("partition %d is outside the disk image", partition.Number)
	}
	boot := make([]byte, 512)
	if _, err := image.ReadAt(boot, partition.Offset); err != nil {
		return false, fmt.Errorf("read partition %d boot sector: %w", partition.Number, err)
	}
	return string(boot[3:11]) == "NTFS    ", nil
}

func runMFTDiffOffline(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mft-diff-offline", flag.ContinueOnError)
	flags.SetOutput(stderr)
	basePath := flags.String("base", "", "verified base RAW GPT disk image")
	currentPath := flags.String("current", "", "current RAW GPT disk image")
	sector := flags.Uint("sector-size", 512, "logical sector size (512 or 4096)")
	output := flags.String("output", "", "optional new candidate map file published only when qualified")
	candidatesOnly := flags.Bool("candidates-only", false, "report filtered offsets for independent validation")
	readOnlyDevices := flags.Bool("read-only-devices", false, "read two offline Linux block devices in candidate validation mode")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *basePath == "" || *currentPath == "" || (*sector != 512 && *sector != 4096) || (*candidatesOnly && *output != "") || (*readOnlyDevices && !*candidatesOnly) {
		flags.Usage()
		return 2
	}
	report, err := buildMFTDiff(ctx, *basePath, *currentPath, uint32(*sector), *candidatesOnly, *readOnlyDevices)
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent: MFT fallback required:", err)
		return 1
	}
	if *output != "" && report.Qualified {
		if err := publishFile(*output, func(file *os.File) error {
			return json.NewEncoder(file).Encode(struct {
				Version               int     `json:"version"`
				Provider              string  `json:"provider"`
				DiskID                string  `json:"diskId"`
				Size                  int64   `json:"size"`
				SectorSize            uint32  `json:"sectorSize"`
				CandidateBlockOffsets []int64 `json:"candidateBlockOffsets"`
				CandidateSourceBytes  int64   `json:"candidateSourceBytes"`
			}{
				Version: 1, Provider: "ntfs-mft-offline", DiskID: report.DiskGUID,
				Size: report.DiskBytes, SectorSize: report.SectorSize,
				CandidateBlockOffsets: report.CandidateBlockOffsets,
				CandidateSourceBytes:  report.CandidateSourceBytes,
			})
		}); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	if !*candidatesOnly && !report.Qualified {
		fmt.Fprintf(stderr, "migrationagent: MFT candidate map missed %d changed blocks; full scan required\n",
			report.Comparison.MissedBlocks)
		return 1
	}
	return 0
}

func buildMFTDiff(ctx context.Context, basePath, currentPath string, sector uint32, candidatesOnly, readOnlyDevices bool) (mftDiffReport, error) {
	started := time.Now()
	open := openImage
	if readOnlyDevices {
		open = func(path string) (*localImage, error) {
			return openOfflineSource(path, sector)
		}
	}
	base, err := open(basePath)
	if err != nil {
		return mftDiffReport{}, err
	}
	defer base.Close()
	current, err := open(currentPath)
	if err != nil {
		return mftDiffReport{}, err
	}
	defer current.Close()
	baseCounter := &countingImage{image: base}
	currentCounter := &countingImage{image: current}
	baseLayout, err := systemdisk.ReadLayout(baseCounter, sector)
	if err != nil {
		return mftDiffReport{}, fmt.Errorf("read base GPT: %w", err)
	}
	currentLayout, err := systemdisk.ReadLayout(currentCounter, sector)
	if err != nil {
		return mftDiffReport{}, fmt.Errorf("read current GPT: %w", err)
	}
	if err := systemdisk.CompareDiskIdentity(baseLayout, currentLayout); err != nil {
		return mftDiffReport{}, err
	}
	basePartitions, err := ntfsPartitions(baseCounter, baseLayout)
	if err != nil {
		return mftDiffReport{}, err
	}
	currentPartitions, err := ntfsPartitions(currentCounter, currentLayout)
	if err != nil {
		return mftDiffReport{}, err
	}
	if len(basePartitions) == 0 {
		return mftDiffReport{}, errors.New("no NTFS partition found in the base image")
	}
	if len(basePartitions) != len(currentPartitions) {
		return mftDiffReport{}, errors.New("NTFS partition count changed between views")
	}
	for i := range basePartitions {
		if basePartitions[i] != currentPartitions[i] {
			return mftDiffReport{}, errors.New("NTFS partition layout changed between views")
		}
	}
	allBlocks := make(map[int64]struct{})
	report := mftDiffReport{
		Version:    1,
		Provider:   "ntfs-mft-offline",
		SectorSize: sector,
		DiskBytes:  baseLayout.DiskBytes,
		DiskGUID:   fmt.Sprintf("%x", baseLayout.DiskGUID()),
		Volumes:    make([]mftVolumeDiff, 0, len(basePartitions)),
	}
	for _, partition := range basePartitions {
		baseVolume, err := ntfs.IndexVolume(ctx, baseCounter, partition)
		if err != nil {
			return mftDiffReport{}, fmt.Errorf("base partition %d: %w", partition.Number, err)
		}
		currentVolume, err := ntfs.IndexVolume(ctx, currentCounter, partition)
		if err != nil {
			return mftDiffReport{}, fmt.Errorf("current partition %d: %w", partition.Number, err)
		}
		blocks, summary, err := ntfs.CandidateBlocks(baseVolume, currentVolume, baseLayout.DiskBytes)
		if err != nil {
			return mftDiffReport{}, fmt.Errorf("partition %d: %w", partition.Number, err)
		}
		for _, offset := range blocks {
			allBlocks[offset] = struct{}{}
		}
		report.Volumes = append(report.Volumes, mftVolumeDiff{
			PartitionNumber: partition.Number,
			PartitionOffset: partition.Offset,
			PartitionSize:   partition.Size,
			Geometry:        baseVolume.Geometry,
			Summary:         summary,
			CandidateBlocks: len(blocks),
		})
	}
	candidates := make([]int64, 0, len(allBlocks))
	for offset := range allBlocks {
		candidates = append(candidates, offset)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })
	report.MetadataCandidateBlocks = len(candidates)
	report.MetadataBytesReadBase = baseCounter.read
	report.MetadataBytesReadCurrent = currentCounter.read
	report.IndexMilliseconds = time.Since(started).Milliseconds()

	filterStarted := time.Now()
	candidates, report.CandidateBytesReadEach, err = replication.FilterChangedCandidates(ctx, base, current, candidates)
	if err != nil {
		return mftDiffReport{}, fmt.Errorf("filter MFT candidates: %w", err)
	}
	report.FilterMilliseconds = time.Since(filterStarted).Milliseconds()
	for _, offset := range candidates {
		report.CandidateSourceBytes += min(int64(ntfs.BlockSize), baseLayout.DiskBytes-offset)
	}
	report.CandidateBlockCount = len(candidates)
	report.CandidateBlockOffsets = candidates

	if candidatesOnly {
		report.ElapsedMilliseconds = time.Since(started).Milliseconds()
		return report, nil
	}

	scanStarted := time.Now()
	comparison, err := replication.CompareChangedBlocks(ctx, base, current, candidates)
	if err != nil {
		return mftDiffReport{}, fmt.Errorf("compare changed blocks: %w", err)
	}
	report.ScanMilliseconds = time.Since(scanStarted).Milliseconds()
	report.Comparison = comparison
	report.Qualified = comparison.Matched
	report.ElapsedMilliseconds = time.Since(started).Milliseconds()
	return report, nil
}

func ntfsPartitions(image ntfs.Image, layout systemdisk.Layout) ([]ntfs.Partition, error) {
	result := make([]ntfs.Partition, 0, 1)
	for _, partition := range layout.Partitions {
		isNTFS, err := probeNTFS(image, partition)
		if err != nil {
			return nil, err
		}
		if isNTFS {
			result = append(result, ntfs.Partition{
				Number: partition.Number, Offset: partition.Offset, Size: partition.Size,
			})
		}
	}
	return result, nil
}
