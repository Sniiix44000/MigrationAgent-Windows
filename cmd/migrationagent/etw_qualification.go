package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"migrationagent-windows/internal/replication"
)

// etwQualificationMap is deliberately only an interchange format. A collector
// must not claim completeness unless it can establish all these fields.
type etwQualificationMap struct {
	Version               int               `json:"version"`
	Provider              string            `json:"provider"`
	DiskID                string            `json:"diskId"`
	DiskNumber            *uint32           `json:"diskNumber,omitempty"`
	ComputerName          string            `json:"computerName,omitempty"`
	BaseSnapshot          string            `json:"baseSnapshot"`
	FinalSnapshot         string            `json:"finalSnapshot"`
	StartUTC              string            `json:"startUtc"`
	EndUTC                string            `json:"endUtc"`
	EventsLost            uint64            `json:"eventsLost"`
	BuffersLost           uint64            `json:"buffersLost"`
	LossCountersAvailable bool              `json:"lossCountersAvailable"`
	IdentityVerified      bool              `json:"identityVerified"`
	Complete              bool              `json:"complete"`
	BlockSize             int64             `json:"blockSize"`
	DiskSize              int64             `json:"diskSize"`
	Writes                []etwBlockRange   `json:"writes"`
	TraceSHA256           string            `json:"traceSha256,omitempty"`
	EventsSeen            uint64            `json:"eventsSeen,omitempty"`
	IgnoredEvents         uint64            `json:"ignoredEvents,omitempty"`
	TraceHeader           *etwTraceMetadata `json:"traceHeader,omitempty"`
	EventTimeSource       string            `json:"eventTimeSource,omitempty"`
}

type etwBlockRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

type etwDiskManifest struct {
	DiskID        string `json:"diskId"`
	DiskNumber    uint32 `json:"diskNumber"`
	DiskSize      int64  `json:"diskSize"`
	SectorSize    uint32 `json:"sectorSize"`
	ComputerName  string `json:"computerName,omitempty"`
	BaseSnapshot  string `json:"baseSnapshot"`
	FinalSnapshot string `json:"finalSnapshot"`
}

type tracerptEvent struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		} `xml:"Provider"`
		EventID     uint16 `xml:"EventID"`
		Opcode      uint8  `xml:"Opcode"`
		Computer    string `xml:"Computer"`
		TimeCreated struct {
			SystemTime string `xml:"SystemTime,attr"`
		} `xml:"TimeCreated"`
	} `xml:"System"`
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"Data"`
	} `xml:"EventData"`
}

type etwQualificationReport struct {
	MapSHA256             string                   `json:"mapSha256"`
	Map                   etwQualificationMap      `json:"map"`
	Result                replication.CBTStats     `json:"comparison"`
	Qualified             bool                     `json:"qualified"`
	LabMatch              *bool                    `json:"labMatch,omitempty"`
	Scope                 string                   `json:"comparisonScope,omitempty"`
	Reason                string                   `json:"reason,omitempty"`
	QualificationBlockers []string                 `json:"qualificationBlockers,omitempty"`
	Geometry              *etwComparisonGeometry   `json:"comparisonGeometry,omitempty"`
	CaptureEvidence       *etwCaptureAssessment    `json:"captureEvidence,omitempty"`
	AllocationChanges     *etwAllocationAssessment `json:"allocationChanges,omitempty"`
}

type etwComparisonGeometry struct {
	DiskOffset int64 `json:"diskOffset"`
	Size       int64 `json:"size"`
}

func runETWQualification(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("etw-qualify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	basePath := flags.String("base", "", "base RAW image")
	currentPath := flags.String("current", "", "final RAW image")
	mapPath := flags.String("map", "", "ETW map JSON")
	diskID := flags.String("disk-id", "", "expected stable disk identity")
	baseSnapshot := flags.String("base-snapshot", "", "base VSS snapshot ID")
	finalSnapshot := flags.String("final-snapshot", "", "final VSS snapshot ID")
	etlPath := flags.String("etl", "", "raw ETL trace to parse with tracerpt")
	manifestPath := flags.String("manifest", "", "JSON with verified disk and snapshot identities")
	mapOutput := flags.String("map-output", "", "write normalized candidate map here")
	probeReport := flags.String("probe-report", "", "correlate lab writes using the collector's report.json and adjacent kernel-disk-writes.xml")
	labCompare := flags.Bool("lab-compare", false, "measure candidate coverage against RAW images without qualifying the map for CBT")
	partitionOffset := flags.Int64("partition-offset", -1, "disk-relative partition start for a lab-only volume comparison")
	partitionSize := flags.Int64("partition-size", 0, "partition image size for a lab-only volume comparison")
	captureEvidence := flags.String("capture-evidence", "", "validate collector evidence in a lab comparison; does not qualify CBT")
	baseAllocation := flags.String("base-allocation-map", "", "base snapshot NTFS allocation bitmap, lab comparison only")
	currentAllocation := flags.String("current-allocation-map", "", "final snapshot NTFS allocation bitmap, lab comparison only")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *captureEvidence != "" && (!*labCompare || *etlPath != "" || *probeReport != "") {
		fmt.Fprintln(stderr, "migrationagent: capture evidence requires a lab comparison")
		return 2
	}
	if (*baseAllocation != "" || *currentAllocation != "") && (!*labCompare || *baseAllocation == "" || *currentAllocation == "" || *etlPath != "" || *probeReport != "") {
		fmt.Fprintln(stderr, "migrationagent: both allocation maps require a lab comparison")
		return 2
	}
	if *probeReport != "" {
		if *labCompare || *partitionOffset != -1 || *partitionSize != 0 || flags.NArg() != 0 || *etlPath != "" || *manifestPath != "" || *mapOutput != "" || *mapPath != "" || *basePath != "" || *currentPath != "" || *diskID != "" || *baseSnapshot != "" || *finalSnapshot != "" {
			flags.Usage()
			return 2
		}
		return runETWProbe(ctx, *probeReport, stdout, stderr)
	}
	if *etlPath != "" {
		if *labCompare || *partitionOffset != -1 || *partitionSize != 0 || flags.NArg() != 0 || *manifestPath == "" || *mapOutput == "" || *baseSnapshot != "" || *finalSnapshot != "" {
			flags.Usage()
			return 2
		}
		if err := buildETWMap(ctx, *etlPath, *manifestPath, *mapOutput); err != nil {
			fmt.Fprintln(stderr, "migrationagent:", err)
			return 1
		}
		return 0
	}
	if *mapPath == "" {
		flags.Usage()
		return 2
	}
	if flags.NArg() != 0 || *basePath == "" || *currentPath == "" || *mapPath == "" || *diskID == "" || *baseSnapshot == "" || *finalSnapshot == "" || *baseSnapshot == *finalSnapshot {
		flags.Usage()
		return 2
	}
	partitionCompare := *partitionOffset != -1 || *partitionSize != 0
	if partitionCompare && (!*labCompare || *partitionOffset < 0 || *partitionSize <= 0) {
		fmt.Fprintln(stderr, "migrationagent: partition offset and size require -lab-compare")
		return 2
	}
	data, err := os.ReadFile(*mapPath)
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	var m etwQualificationMap
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&m); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	var trailing any
	if err = dec.Decode(&trailing); err != io.EOF {
		fmt.Fprintln(stderr, "migrationagent: trailing ETW map data")
		return 1
	}
	report := etwQualificationReport{MapSHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Map: m}
	if *labCompare {
		report.Scope = "disk"
		report.Geometry = &etwComparisonGeometry{Size: m.DiskSize}
		// A flag in the candidate map cannot substitute for an observer report.
		observed := m
		observed.IdentityVerified = false
		report.QualificationBlockers = etwLabQualificationBlockers(observed)
		if partitionCompare {
			report.Scope = "partition"
			report.Geometry = &etwComparisonGeometry{DiskOffset: *partitionOffset, Size: *partitionSize}
			report.QualificationBlockers = append(report.QualificationBlockers, "partition comparison does not cover the whole disk")
		}
	}
	reason := validateETWMap(m, *diskID, *baseSnapshot, *finalSnapshot)
	if *labCompare {
		reason = validateETWMapStructure(m, *diskID, *baseSnapshot, *finalSnapshot)
	} else if reason == "" {
		// These flags are assertions inside an editable JSON map, not independent
		// evidence of ETW completeness or continuity across generations.
		reason = "ETW completeness and generation continuity are not independently established; full scan required"
	}
	if reason == "" && *captureEvidence != "" {
		assessment, evidenceErr := assessETWCaptureEvidence(*captureEvidence, m, *report.Geometry)
		report.CaptureEvidence = &assessment
		if evidenceErr != nil {
			reason = "capture evidence: " + evidenceErr.Error()
		} else if assessment.ContinuousIdentity {
			// The candidate map remains byte-for-byte attributable to MapSHA256.
			// Only the separate observed guarantee changes the lab blockers.
			observed := m
			observed.IdentityVerified = true
			report.QualificationBlockers = etwLabQualificationBlockers(observed)
			if partitionCompare {
				report.QualificationBlockers = append(report.QualificationBlockers, "partition comparison does not cover the whole disk")
			}
		}
	}
	var allocationOffsets []int64
	if reason == "" && *baseAllocation != "" {
		var allocationErr error
		allocationOffsets, report.AllocationChanges, allocationErr = collectETWAllocationCandidates(*baseAllocation, *currentAllocation, m, *report.Geometry, partitionCompare)
		if allocationErr != nil {
			reason = "allocation bitmap: " + allocationErr.Error()
		}
	}
	if reason != "" {
		report.Reason = reason
	} else {
		base, e := openImage(*basePath)
		if e == nil {
			defer base.Close()
			current, openErr := openImage(*currentPath)
			if openErr == nil {
				defer current.Close()
				offsets := make([]int64, len(m.Writes))
				for i, r := range m.Writes {
					offsets[i] = r.Offset
				}
				imageSize := m.DiskSize
				if partitionCompare {
					imageSize = *partitionSize
					offsets, e = projectETWCandidatesToPartition(m, *partitionOffset, *partitionSize)
				}
				if e == nil && report.AllocationChanges != nil {
					report.AllocationChanges.ETWCandidateBlocks = len(offsets)
					offsets = mergeETWCandidateOffsets(offsets, allocationOffsets)
					report.AllocationChanges.CombinedCandidateBlocks = len(offsets)
				}
				if e != nil {
					// Preserve the geometry error instead of comparing an incomplete map.
				} else if base.Size() != imageSize || current.Size() != imageSize {
					e = errors.New("RAW image sizes do not match ETW map geometry")
				} else {
					report.Result, e = replication.CompareChangedBlocks(ctx, base, current, offsets)
				}
			} else {
				e = openErr
			}
		}
		if e != nil {
			report.Reason = e.Error()
		} else if *labCompare {
			matched := report.Result.ActualBlocks > 0 && report.Result.MissedBlocks == 0
			report.LabMatch = &matched
			if report.Result.ActualBlocks == 0 {
				report.Reason = "RAW comparison contains no changed blocks"
			} else if !matched {
				report.Reason = "candidate set missed one or more blocks in the full RAW comparison"
			}
		} else {
			report.Qualified = report.Result.Matched && report.Result.MissedBlocks == 0
			if !report.Qualified {
				report.Reason = "ETW candidates missed one or more blocks in the full RAW comparison"
			}
		}
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	if !report.Qualified && (report.LabMatch == nil || !*report.LabMatch) {
		return 1
	}
	return 0
}

// projectETWCandidatesToPartition maps physical candidate blocks to a volume
// image. A physical block straddling a partition-relative block boundary must
// mark both; this path is only a lab comparison, never CBT qualification.
func projectETWCandidatesToPartition(m etwQualificationMap, offset, size int64) ([]int64, error) {
	if offset < 0 || size <= 0 || offset > m.DiskSize || size > m.DiskSize-offset || m.BlockSize != 1<<20 {
		return nil, errors.New("partition lies outside ETW disk geometry")
	}
	end := offset + size
	var result []int64
	for _, r := range m.Writes {
		start := r.Offset
		stop := r.Offset + r.Length
		if start < offset {
			start = offset
		}
		if stop > end {
			stop = end
		}
		if start >= stop {
			continue
		}
		first := (start - offset) / m.BlockSize * m.BlockSize
		last := (stop - 1 - offset) / m.BlockSize * m.BlockSize
		for block := first; ; block += m.BlockSize {
			if len(result) == 0 || result[len(result)-1] != block {
				result = append(result, block)
			}
			if block == last {
				break
			}
		}
	}
	return result, nil
}

func buildETWMap(ctx context.Context, etlPath, manifestPath, outputPath string) error {
	if err := rejectETWOutputCollision(etlPath, manifestPath, outputPath); err != nil {
		return err
	}
	// Avoid an expensive ETL export when publication is already impossible.
	// publishFile performs the exclusive check again when it publishes.
	if _, err := os.Lstat(outputPath); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return fmt.Errorf("check ETW map output: %w", err)
		}
		return fmt.Errorf("ETW map output already exists: %s", outputPath)
	}
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	var manifest etwDiskManifest
	dec := json.NewDecoder(strings.NewReader(string(manifestData)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		return fmt.Errorf("decode ETW disk manifest: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("decode ETW disk manifest: trailing data")
	}
	if manifest.DiskID == "" || manifest.DiskSize <= 0 || (manifest.SectorSize != 512 && manifest.SectorSize != 4096) || manifest.BaseSnapshot == "" || manifest.FinalSnapshot == "" || manifest.BaseSnapshot == manifest.FinalSnapshot {
		return errors.New("manifest must identify disk geometry and two distinct VSS generations")
	}
	trace, err := os.Open(etlPath)
	if err != nil {
		return err
	}
	defer trace.Close()
	h := sha256.New()
	if _, err := io.Copy(h, trace); err != nil {
		return err
	}
	traceHash := fmt.Sprintf("%x", h.Sum(nil))
	trace.Close()
	metadata, err := readETWTraceMetadata(etlPath)
	if err != nil {
		return fmt.Errorf("read finalized ETL header: %w", err)
	}
	if err := validateETWTraceMetadata(metadata); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "migrationagent-etw-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	xmlPath := filepath.Join(work, "trace.xml")
	if err := exportETWEvents(ctx, etlPath, xmlPath); err != nil {
		return err
	}
	xmlFile, err := os.Open(xmlPath)
	if err != nil {
		return err
	}
	defer xmlFile.Close()
	result := etwQualificationMap{Version: 1, Provider: "windows-etw-diskio", DiskID: manifest.DiskID, BaseSnapshot: manifest.BaseSnapshot, FinalSnapshot: manifest.FinalSnapshot, BlockSize: 1 << 20, DiskSize: manifest.DiskSize, Complete: false, TraceSHA256: traceHash}
	result.DiskNumber, result.ComputerName = &manifest.DiskNumber, manifest.ComputerName
	ranges, first, last, eventsSeen, ignoredEvents, err := collectETWCandidates(xmlFile, manifest)
	if err != nil {
		return err
	}
	result.EventsSeen, result.IgnoredEvents = eventsSeen, ignoredEvents
	if result.EventsSeen == 0 || first.IsZero() || !first.Before(last) {
		return errors.New("trace contains no usable Kernel-Disk events with timestamps")
	}
	result.StartUTC, result.EndUTC = first.UTC().Format(time.RFC3339Nano), last.UTC().Format(time.RFC3339Nano)
	result.Writes = ranges
	// These counters come from OpenTrace's finalized TRACE_LOGFILE_HEADER, not
	// missing XML fields or localized tracerpt output. A zero is now observable.
	result.EventsLost, result.BuffersLost = metadata.EventsLost, metadata.BuffersLost
	result.LossCountersAvailable = true
	result.TraceHeader = &metadata
	result.EventTimeSource = "Get-WinEvent/ETL/ToXml"
	if err := validateETWEventWindow(first, last, metadata); err != nil {
		return err
	}
	// Preserve event timestamps separately from session times. Matching clocks
	// do not establish continuous identity or coverage of every mutation.
	// Disk identity continuity and coverage of all mutations remain unproven.
	result.Complete = false
	check, err := os.Open(etlPath)
	if err != nil {
		return err
	}
	defer check.Close()
	h.Reset()
	if _, err := io.Copy(h, check); err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != traceHash {
		return errors.New("ETL trace changed while exporting candidates")
	}
	return publishETWMap(outputPath, result)
}

func publishETWMap(outputPath string, result etwQualificationMap) error {
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return publishFile(outputPath, func(file *os.File) error {
		_, err := file.Write(append(encoded, '\n'))
		return err
	})
}

func collectETWCandidates(input io.Reader, manifest etwDiskManifest) ([]etwBlockRange, time.Time, time.Time, uint64, uint64, error) {
	blocks := make(map[int64]struct{})
	ranges := make([]etwBlockRange, 0)
	blockSize := int64(1 << 20)
	var first, last time.Time
	var eventsSeen, ignoredEvents uint64
	err := walkETWEvents(input, func(event tracerptEvent) error {
		if !isKernelDiskProvider(event.System.Provider.Name) {
			ignoredEvents++
			return nil
		}
		eventsSeen++
		timestamp, parseErr := time.Parse(time.RFC3339Nano, event.System.TimeCreated.SystemTime)
		if parseErr != nil {
			return fmt.Errorf("Kernel-Disk event %d has invalid timestamp: %w", event.System.EventID, parseErr)
		}
		if first.IsZero() || timestamp.Before(first) {
			first = timestamp
		}
		if timestamp.After(last) {
			last = timestamp
		}
		fields, err := event.fields()
		if err != nil {
			return err
		}
		if !isDiskMutation(event.System.EventID, event.System.Opcode, fields) {
			return nil
		}
		disk, diskErr := parseEventUint(fields, "disknumber", "disk number")
		if diskErr != nil || disk > uint64(^uint32(0)) {
			// A Kernel-Disk event without a disk number cannot be safely scoped
			// to another device. Refuse to emit a candidate map: silently skipping
			// it would make the candidate set look more complete than it is.
			return fmt.Errorf("Kernel-Disk event %d has no usable disk number", event.System.EventID)
		}
		if uint32(disk) != manifest.DiskNumber {
			ignoredEvents++
			return nil
		}
		offset, e1 := parseEventUint(fields, "byteoffset", "offset")
		length, e2 := parseEventUint(fields, "transfercount", "size", "transfersize")
		if e1 != nil || e2 != nil || length == 0 || offset >= uint64(manifest.DiskSize) || length > uint64(manifest.DiskSize)-offset {
			return fmt.Errorf("cannot safely interpret write event %d on disk %d (offset/length missing or out of bounds)", event.System.EventID, manifest.DiskNumber)
		}
		start := int64(offset) / blockSize * blockSize
		endByte := int64(offset + length - 1)
		end := endByte / blockSize * blockSize
		for block := start; ; block += blockSize {
			blocks[block] = struct{}{}
			if block == end {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, time.Time{}, time.Time{}, eventsSeen, ignoredEvents, err
	}
	offsets := make([]int64, 0, len(blocks))
	for offset := range blocks {
		offsets = append(offsets, offset)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	for _, offset := range offsets {
		length := blockSize
		if remain := manifest.DiskSize - offset; remain < length {
			length = remain
		}
		ranges = append(ranges, etwBlockRange{Offset: offset, Length: length})
	}
	return ranges, first, last, eventsSeen, ignoredEvents, nil
}

func walkETWEvents(input io.Reader, visit func(tracerptEvent) error) error {
	decoder := xml.NewDecoder(input)
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode ETW XML: %w", err)
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Event" {
			continue
		}
		var event tracerptEvent
		if err := decoder.DecodeElement(&event, &start); err != nil {
			return fmt.Errorf("decode ETW event: %w", err)
		}
		if err := visit(event); err != nil {
			return err
		}
	}
}

func (event tracerptEvent) fields() (map[string]string, error) {
	fields := make(map[string]string, len(event.EventData.Data))
	for _, field := range event.EventData.Data {
		key, value := normalizeETWField(field.Name), strings.TrimSpace(field.Value)
		switch key {
		case "disknumber", "byteoffset", "offset", "transfercount", "transfersize", "size", "operation":
			if previous, exists := fields[key]; exists && previous != value {
				return nil, fmt.Errorf("conflicting ETW field %s", key)
			}
		}
		fields[key] = value
	}
	return fields, nil
}

func rejectETWOutputCollision(etlPath, manifestPath, outputPath string) error {
	outputAbs, err := filepath.Abs(outputPath)
	if err != nil {
		return fmt.Errorf("resolve ETW map output: %w", err)
	}
	for _, inputPath := range []string{etlPath, manifestPath} {
		inputAbs, err := filepath.Abs(inputPath)
		if err != nil {
			return fmt.Errorf("resolve ETW input %q: %w", inputPath, err)
		}
		if strings.EqualFold(filepath.Clean(outputAbs), filepath.Clean(inputAbs)) {
			return fmt.Errorf("ETW map output must not overwrite input %q", inputPath)
		}
		outputInfo, outputErr := os.Stat(outputAbs)
		inputInfo, inputErr := os.Stat(inputAbs)
		if outputErr == nil && inputErr == nil && os.SameFile(outputInfo, inputInfo) {
			return fmt.Errorf("ETW map output must not overwrite input %q", inputPath)
		}
	}
	return nil
}

func isKernelDiskProvider(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return name == "microsoft-windows-kernel-disk" || name == "microsoft-windows-kernel-diskio" || name == "microsoft-windows-kernel-disk-i/o"
}

func normalizeETWField(name string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "_", "", "-", "").Replace(strings.TrimSpace(name)))
}

func parseEventUint(fields map[string]string, names ...string) (uint64, error) {
	var result uint64
	found := false
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		key := normalizeETWField(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if value, ok := fields[key]; ok {
			n, err := strconv.ParseUint(strings.TrimSpace(value), 0, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid field %s: %w", key, err)
			}
			if found && result != n {
				return 0, errors.New("conflicting ETW numeric fields")
			}
			result, found = n, true
		}
	}
	if found {
		return result, nil
	}
	return 0, errors.New("field not found")
}

func isDiskMutation(id uint16, opcode uint8, fields map[string]string) bool {
	// An operation label must never suppress the documented write event.
	if id == 11 {
		return true
	}
	if v := strings.ToLower(strings.TrimSpace(fields["operation"])); v != "" {
		return v == "write" || strings.Contains(v, "write ") || strings.Contains(v, "flush")
	}
	// DiskIo_TypeGroup1 uses event IDs 10=Read and 11=Write. Kernel-Disk
	// payloads commonly have opcode 0, so classifying by opcode would be unsafe.
	_ = opcode
	return false
}

// validateETWMap checks the map's internal assertions; a successful result is
// not independent proof of ETW completeness or generation continuity.
func validateETWMap(m etwQualificationMap, diskID, baseSnapshot, finalSnapshot string) string {
	if reason := validateETWMapStructure(m, diskID, baseSnapshot, finalSnapshot); reason != "" {
		return reason
	}
	if m.TraceHeader == nil || m.TraceHeader.BufferSize == 0 || m.TraceHeader.FileSize <= 0 {
		return "ETW trace length was not verified against a finalized native header"
	}
	if blockers := etwQualificationBlockers(m); len(blockers) != 0 {
		return blockers[0]
	}
	return ""
}

func etwQualificationBlockers(m etwQualificationMap) []string {
	var blockers []string
	if !m.LossCountersAvailable {
		blockers = append(blockers, "ETW loss counters are unavailable")
	} else if m.EventsLost != 0 || m.BuffersLost != 0 {
		blockers = append(blockers, "ETW session reports lost events or buffers")
	}
	if !m.IdentityVerified {
		blockers = append(blockers, "ETW disk identity was not verified against the capture")
	}
	if !m.Complete {
		blockers = append(blockers, "ETW session is incomplete")
	}
	return blockers
}

func etwLabQualificationBlockers(m etwQualificationMap) []string {
	blockers := etwQualificationBlockers(m)
	if m.Complete {
		blockers = append(blockers, "ETW completeness and generation continuity are not independently established")
	}
	return blockers
}

func validateETWMapStructure(m etwQualificationMap, diskID, baseSnapshot, finalSnapshot string) string {
	if m.Version != 1 || m.Provider != "windows-etw-diskio" {
		return "unsupported ETW map version or provider"
	}
	if m.DiskID == "" || !strings.EqualFold(m.DiskID, diskID) || m.BaseSnapshot != baseSnapshot || m.FinalSnapshot != finalSnapshot || baseSnapshot == finalSnapshot {
		return "disk or VSS snapshot identity mismatch"
	}
	if m.BlockSize != 1<<20 || m.DiskSize <= 0 {
		return "invalid ETW map geometry"
	}
	if m.TraceHeader != nil {
		if err := validateETWTraceMetadata(*m.TraceHeader); err != nil {
			return err.Error()
		}
		if !m.LossCountersAvailable || m.EventsLost != m.TraceHeader.EventsLost || m.BuffersLost != m.TraceHeader.BuffersLost {
			return "ETW loss counters disagree with the recorded trace header"
		}
	}
	start, startErr := time.Parse(time.RFC3339Nano, m.StartUTC)
	end, endErr := time.Parse(time.RFC3339Nano, m.EndUTC)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return "invalid ETW capture interval"
	}
	var previous int64 = -1
	for _, r := range m.Writes {
		if r.Offset < 0 || r.Offset >= m.DiskSize || r.Length <= 0 || r.Length > m.DiskSize-r.Offset || r.Offset%m.BlockSize != 0 || r.Offset <= previous {
			return "invalid, overlapping, or unordered ETW block candidates"
		}
		if r.Length != m.BlockSize && r.Offset+r.Length != m.DiskSize {
			return "candidate must cover one full replication block"
		}
		previous = r.Offset
	}
	return ""
}
