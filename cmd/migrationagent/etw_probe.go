package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const etwProbeXML = "kernel-disk-writes.xml"

type etwProbeCapture struct {
	SchemaVersion int    `json:"schemaVersion"`
	ComputerName  string `json:"computerName"`
	OS            struct {
		Caption     string
		BuildNumber string
	} `json:"os"`
	LabDisk struct {
		Number *uint32
		Size   int64
	} `json:"labDisk"`
	LabPartition struct {
		DiskNumber *uint32
		Offset     int64
		Size       int64
	} `json:"labPartition"`
	Capture struct {
		StopExitCode    *int   `json:"stopExitCode"`
		WritesXMLSHA256 string `json:"writesXmlSha256"`
		FixtureProbe    struct {
			Phase           string          `json:"phase"`
			Bytes           int64           `json:"bytes"`
			BytesPerCluster int64           `json:"bytesPerCluster"`
			StableExtents   bool            `json:"stableExtents"`
			ExtentCSV       []string        `json:"extentCsv"`
			Writes          []etwProbeWrite `json:"writes"`
		} `json:"fixtureProbe"`
	} `json:"capture"`
}

type etwProbeWrite struct {
	Offset       int64     `json:"offset"`
	Length       int64     `json:"length"`
	StartedUTC   time.Time `json:"startedUtc"`
	CompletedUTC time.Time `json:"completedUtc"`
}

type etwByteRange struct{ start, end int64 }

type etwProbeExtent struct {
	file etwByteRange
	disk int64
}

type etwProbeWriteResult struct {
	etwProbeWrite
	MatchedBytes int64 `json:"matchedBytes"`
}

type etwProbeResult struct {
	ComputerName     string                `json:"computerName"`
	OSCaption        string                `json:"osCaption"`
	BuildNumber      string                `json:"buildNumber"`
	DiskNumber       uint32                `json:"diskNumber"`
	TargetDiskWrites uint64                `json:"targetDiskWrites"`
	ProbeMatched     bool                  `json:"probeMatched"`
	Writes           []etwProbeWriteResult `json:"writes"`
}

func runETWProbe(ctx context.Context, reportPath string, stdout, stderr io.Writer) int {
	result, err := readETWProbe(ctx, reportPath)
	if err == nil {
		if err = json.NewEncoder(stdout).Encode(result); err == nil && result.ProbeMatched {
			return 0
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
	}
	return 1
}

func readETWProbe(ctx context.Context, path string) (etwProbeResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return etwProbeResult{}, err
	}
	var capture etwProbeCapture
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &capture); err != nil {
		return etwProbeResult{}, fmt.Errorf("decode ETW probe report: %w", err)
	}
	probe := capture.Capture.FixtureProbe
	if capture.SchemaVersion != 1 || capture.ComputerName == "" || capture.Capture.StopExitCode == nil || *capture.Capture.StopExitCode != 0 ||
		probe.Phase != "writes-completed" || !probe.StableExtents || capture.Capture.WritesXMLSHA256 == "" {
		return etwProbeResult{}, errors.New("report has no completed ETW probe with stable extents and a UTC writes export")
	}
	input, err := os.Open(filepath.Join(filepath.Dir(path), etwProbeXML))
	if err != nil {
		return etwProbeResult{}, err
	}
	defer input.Close()
	hash := sha256.New()
	result, err := correlateETWProbe(ctx, capture, io.TeeReader(input, hash))
	if err != nil {
		return etwProbeResult{}, err
	}
	if !strings.EqualFold(fmt.Sprintf("%x", hash.Sum(nil)), capture.Capture.WritesXMLSHA256) {
		return etwProbeResult{}, errors.New("ETW writes XML does not match the probe report SHA-256")
	}
	return result, nil
}

func readETWProbeExtents(capture etwProbeCapture) ([]etwProbeExtent, error) {
	partition := capture.LabPartition
	probe := capture.Capture.FixtureProbe
	cluster := probe.BytesPerCluster
	if capture.LabDisk.Number == nil || partition.DiskNumber == nil || *capture.LabDisk.Number != *partition.DiskNumber ||
		partition.Offset < 0 || partition.Size <= 0 || partition.Size > capture.LabDisk.Size || partition.Offset > capture.LabDisk.Size-partition.Size ||
		cluster <= 0 || cluster&(cluster-1) != 0 || probe.Bytes <= 0 || probe.Bytes > partition.Size {
		return nil, errors.New("invalid ETW probe disk, partition, or cluster geometry")
	}
	reader := csv.NewReader(strings.NewReader(strings.Join(probe.ExtentCSV, "\n")))
	reader.FieldsPerRecord = -1 // fsutil omits the TierClass value on some disks.
	rows, err := reader.ReadAll()
	if err != nil || len(rows) < 2 || len(rows[0]) < 3 || rows[0][0] != "VCN" || rows[0][1] != "Clusters" || rows[0][2] != "LCN" {
		return nil, errors.New("invalid fsutil extent CSV")
	}
	var fileEnd uint64
	partitionClusters := uint64(partition.Size / cluster)
	allocationClusters := uint64((probe.Bytes-1)/cluster + 1)
	extents := make([]etwProbeExtent, 0, len(rows)-1)
	for _, row := range rows[1:] {
		if len(row) < 3 {
			return nil, errors.New("invalid fsutil extent CSV row")
		}
		vcn, vcnErr := strconv.ParseUint(row[0], 0, 64)
		count, countErr := strconv.ParseUint(row[1], 0, 64)
		lcn, lcnErr := strconv.ParseUint(row[2], 0, 64)
		if vcnErr != nil || countErr != nil || lcnErr != nil || vcn != fileEnd || count == 0 || count > allocationClusters-vcn || lcn >= partitionClusters || count > partitionClusters-lcn {
			return nil, errors.New("fsutil extents do not describe allocated, in-bounds probe clusters")
		}
		fileEnd += count
		extents = append(extents, etwProbeExtent{
			file: etwByteRange{start: int64(vcn) * cluster, end: int64(fileEnd) * cluster},
			disk: partition.Offset + int64(lcn)*cluster,
		})
	}
	if fileEnd != allocationClusters {
		return nil, errors.New("fsutil extents do not cover the probe file")
	}
	sort.Slice(extents, func(i, j int) bool { return extents[i].disk < extents[j].disk })
	for i := 1; i < len(extents); i++ {
		previous := extents[i-1]
		if extents[i].disk < previous.disk+(previous.file.end-previous.file.start) {
			return nil, errors.New("fsutil extents overlap on the probe disk")
		}
	}
	return extents, nil
}

func correlateETWProbe(ctx context.Context, capture etwProbeCapture, input io.Reader) (etwProbeResult, error) {
	extents, err := readETWProbeExtents(capture)
	if err != nil {
		return etwProbeResult{}, err
	}
	probe := capture.Capture.FixtureProbe
	if len(probe.Writes) == 0 {
		return etwProbeResult{}, errors.New("ETW probe report has no controlled writes")
	}
	result := etwProbeResult{
		ComputerName: capture.ComputerName, OSCaption: capture.OS.Caption, BuildNumber: capture.OS.BuildNumber,
		DiskNumber: *capture.LabDisk.Number, Writes: make([]etwProbeWriteResult, len(probe.Writes)),
	}
	expected := make([][]etwByteRange, len(probe.Writes))
	covered := make([][]etwByteRange, len(probe.Writes))
	var previousCompletion time.Time
	for i, write := range probe.Writes {
		if write.StartedUTC.IsZero() || !write.StartedUTC.Before(write.CompletedUTC) || write.StartedUTC.Before(previousCompletion) ||
			write.Offset < 0 || write.Offset >= probe.Bytes || write.Length <= 0 || write.Length > probe.Bytes-write.Offset {
			return etwProbeResult{}, fmt.Errorf("invalid controlled write %d interval or range", i+1)
		}
		previousCompletion = write.CompletedUTC
		result.Writes[i].etwProbeWrite = write
		for _, extent := range extents {
			start := max(write.Offset, extent.file.start)
			end := min(write.Offset+write.Length, extent.file.end)
			if start < end {
				expected[i] = append(expected[i], etwByteRange{extent.disk + (start - extent.file.start), extent.disk + (end - extent.file.start)})
			}
		}
	}
	err = walkETWEvents(input, func(event tracerptEvent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isKernelDiskProvider(event.System.Provider.Name) || event.System.EventID != 11 || !strings.EqualFold(event.System.Computer, capture.ComputerName) {
			return errors.New("ETW writes XML has an unexpected provider, event ID, or computer")
		}
		timestamp, err := time.Parse(time.RFC3339Nano, event.System.TimeCreated.SystemTime)
		if err != nil || !strings.HasSuffix(event.System.TimeCreated.SystemTime, "Z") {
			return errors.New("ETW write has no usable UTC timestamp")
		}
		fields, err := event.fields()
		if err != nil {
			return err
		}
		disk, err := parseEventUint(fields, "disknumber")
		if err != nil || disk > uint64(^uint32(0)) {
			return errors.New("ETW write has no usable disk number")
		}
		if uint32(disk) != result.DiskNumber {
			return nil
		}
		result.TargetDiskWrites++
		offset, offsetErr := parseEventUint(fields, "byteoffset", "offset")
		length, lengthErr := parseEventUint(fields, "transfersize", "transfercount", "size")
		diskSize := uint64(capture.LabDisk.Size)
		if offsetErr != nil || lengthErr != nil || offset >= diskSize || length == 0 || length > diskSize-offset {
			return errors.New("ETW write has no usable target disk byte range")
		}
		for i, write := range probe.Writes {
			if timestamp.Before(write.StartedUTC) || timestamp.After(write.CompletedUTC) {
				continue
			}
			for _, want := range expected[i] {
				start := max(want.start, int64(offset))
				end := min(want.end, int64(offset+length))
				if start < end {
					covered[i] = append(covered[i], etwByteRange{start, end})
				}
			}
		}
		return nil
	})
	if err != nil {
		return etwProbeResult{}, err
	}
	result.ProbeMatched = true
	for i, ranges := range covered {
		sort.Slice(ranges, func(a, b int) bool { return ranges[a].start < ranges[b].start })
		var end int64
		for _, r := range ranges {
			if r.end > end {
				result.Writes[i].MatchedBytes += r.end - max(end, r.start)
				end = r.end
			}
		}
		result.ProbeMatched = result.ProbeMatched && result.Writes[i].MatchedBytes == result.Writes[i].Length
	}
	return result, nil
}
