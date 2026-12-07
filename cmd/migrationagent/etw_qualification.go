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
	"os/exec"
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
	Version               int             `json:"version"`
	Provider              string          `json:"provider"`
	DiskID                string          `json:"diskId"`
	BaseSnapshot          string          `json:"baseSnapshot"`
	FinalSnapshot         string          `json:"finalSnapshot"`
	StartUTC              string          `json:"startUtc"`
	EndUTC                string          `json:"endUtc"`
	EventsLost            uint64          `json:"eventsLost"`
	BuffersLost           uint64          `json:"buffersLost"`
	LossCountersAvailable bool            `json:"lossCountersAvailable"`
	IdentityVerified      bool            `json:"identityVerified"`
	Complete              bool            `json:"complete"`
	BlockSize             int64           `json:"blockSize"`
	DiskSize              int64           `json:"diskSize"`
	Writes                []etwBlockRange `json:"writes"`
	TraceSHA256           string          `json:"traceSha256,omitempty"`
	EventsSeen            uint64          `json:"eventsSeen,omitempty"`
	IgnoredEvents         uint64          `json:"ignoredEvents,omitempty"`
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
	MapSHA256 string               `json:"mapSha256"`
	Map       etwQualificationMap  `json:"map"`
	Result    replication.CBTStats `json:"comparison"`
	Qualified bool                 `json:"qualified"`
	Reason    string               `json:"reason,omitempty"`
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
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *probeReport != "" {
		if flags.NArg() != 0 || *etlPath != "" || *manifestPath != "" || *mapOutput != "" || *mapPath != "" || *basePath != "" || *currentPath != "" || *diskID != "" || *baseSnapshot != "" || *finalSnapshot != "" {
			flags.Usage()
			return 2
		}
		return runETWProbe(ctx, *probeReport, stdout, stderr)
	}
	if *etlPath != "" {
		if flags.NArg() != 0 || *manifestPath == "" || *mapOutput == "" || *baseSnapshot != "" || *finalSnapshot != "" {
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
	reason := validateETWMap(m, *diskID, *baseSnapshot, *finalSnapshot)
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
				report.Result, e = replication.CompareChangedBlocks(ctx, base, current, offsets)
			} else {
				e = openErr
			}
		}
		if e != nil {
			report.Reason = e.Error()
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
	if !report.Qualified {
		return 1
	}
	return 0
}

func buildETWMap(ctx context.Context, etlPath, manifestPath, outputPath string) error {
	if err := rejectETWOutputCollision(etlPath, manifestPath, outputPath); err != nil {
		return err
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
	if _, err := exec.LookPath("tracerpt.exe"); err != nil {
		return errors.New("tracerpt.exe is required to decode ETL traces")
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
	work, err := os.MkdirTemp("", "migrationagent-etw-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	xmlPath := filepath.Join(work, "trace.xml")
	cmd := exec.CommandContext(ctx, "tracerpt.exe", etlPath, "-of", "XML", "-o", xmlPath, "-y")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tracerpt ETL export failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	xmlFile, err := os.Open(xmlPath)
	if err != nil {
		return err
	}
	defer xmlFile.Close()
	result := etwQualificationMap{Version: 1, Provider: "windows-etw-diskio", DiskID: manifest.DiskID, BaseSnapshot: manifest.BaseSnapshot, FinalSnapshot: manifest.FinalSnapshot, BlockSize: 1 << 20, DiskSize: manifest.DiskSize, Complete: false, TraceSHA256: traceHash}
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
	// tracerpt conversion cannot establish WNODE loss counters, all storage command
	// coverage, or the VSS boundary. Keep this map unusable for CBT delta selection.
	result.Complete = false
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(outputPath, append(encoded, '\n'), 0600)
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
		fields := event.fields()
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

func (event tracerptEvent) fields() map[string]string {
	fields := make(map[string]string, len(event.EventData.Data))
	for _, field := range event.EventData.Data {
		fields[normalizeETWField(field.Name)] = strings.TrimSpace(field.Value)
	}
	return fields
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
	for _, name := range names {
		if value, ok := fields[normalizeETWField(name)]; ok {
			n, err := strconv.ParseUint(strings.TrimSpace(value), 0, 64)
			if err == nil {
				return n, nil
			}
		}
	}
	return 0, errors.New("field not found")
}

func isDiskMutation(id uint16, opcode uint8, fields map[string]string) bool {
	if v := strings.ToLower(strings.TrimSpace(fields["operation"])); v != "" {
		return v == "write" || strings.Contains(v, "write ") || strings.Contains(v, "flush")
	}
	// DiskIo_TypeGroup1 uses event IDs 10=Read and 11=Write. Kernel-Disk
	// payloads commonly have opcode 0, so classifying by opcode would be unsafe.
	_ = opcode
	return id == 11
}

func validateETWMap(m etwQualificationMap, diskID, baseSnapshot, finalSnapshot string) string {
	if m.Version != 1 || m.Provider != "windows-etw-diskio" {
		return "unsupported ETW map version or provider"
	}
	if m.DiskID == "" || !strings.EqualFold(m.DiskID, diskID) || m.BaseSnapshot != baseSnapshot || m.FinalSnapshot != finalSnapshot || baseSnapshot == finalSnapshot {
		return "disk or VSS snapshot identity mismatch"
	}
	if !m.LossCountersAvailable {
		return "ETW loss counters are unavailable"
	}
	if m.EventsLost != 0 || m.BuffersLost != 0 {
		return "ETW session reports lost events or buffers"
	}
	if !m.IdentityVerified {
		return "ETW disk identity was not verified against the capture"
	}
	if !m.Complete {
		return "ETW session is incomplete"
	}
	if m.BlockSize != 1<<20 || m.DiskSize <= 0 {
		return "invalid ETW map geometry"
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
