package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Endpoint checks alone cannot establish continuous identity. An optional
// native observer binds one device lifetime to the recorded trace interval.
type etwCaptureAssessment struct {
	SHA256                  string   `json:"sha256"`
	Valid                   bool     `json:"valid"`
	EndpointIdentityStable  bool     `json:"endpointIdentityStable"`
	SnapshotsMatch          bool     `json:"snapshotsMatch"`
	CaptureCallsWithinTrace bool     `json:"captureCallsWithinTrace"`
	ContinuousIdentity      bool     `json:"continuousIdentityVerified"`
	IdentityScope           string   `json:"identityScope,omitempty"`
	VSSBoundaryVerified     bool     `json:"vssBoundaryVerified"`
	Issues                  []string `json:"issues,omitempty"`
	Warnings                []string `json:"warnings,omitempty"`
}

type etwCaptureObservation struct {
	Stage              string `json:"stage"`
	ObservedUTC        string `json:"observedUtc"`
	DiskID             string `json:"diskId"`
	DiskGUID           string `json:"diskGuid,omitempty"`
	DiskNumber         *int64 `json:"diskNumber"`
	DiskSize           int64  `json:"diskSize"`
	SectorSize         int64  `json:"sectorSize"`
	PartitionOffset    int64  `json:"partitionOffset"`
	PartitionSize      int64  `json:"partitionSize"`
	PartitionNumber    int64  `json:"partitionNumber"`
	PartitionGUID      string `json:"partitionGuid"`
	VolumeID           string `json:"volumeId"`
	FileSystem         string `json:"fileSystem"`
	AllocationUnitSize int64  `json:"allocationUnitSize"`
}

type etwCaptureEvidence struct {
	SchemaVersion int                     `json:"schemaVersion"`
	ComputerName  string                  `json:"computerName"`
	SessionName   string                  `json:"sessionName"`
	Phase         string                  `json:"phase"`
	ImageScope    string                  `json:"imageScope"`
	Observations  []etwCaptureObservation `json:"observations"`
	IdentityWatch *etwIdentityWatchReport `json:"identityWatch,omitempty"`
	BaseCapture   struct {
		Size            int64  `json:"size"`
		SnapshotID      string `json:"snapshotId"`
		PartitionOffset int64  `json:"partitionOffset"`
		PartitionSize   int64  `json:"partitionSize"`
		OutsideSHA256   string `json:"outsidePartitionSha256"`
	} `json:"baseCapture"`
	FinalCapture struct {
		Size            int64  `json:"size"`
		SnapshotID      string `json:"snapshotId"`
		PartitionOffset int64  `json:"partitionOffset"`
		PartitionSize   int64  `json:"partitionSize"`
		OutsideSHA256   string `json:"outsidePartitionSha256"`
	} `json:"finalCapture"`
	BaseStartedUTC    string `json:"baseStartedUtc"`
	BaseCompletedUTC  string `json:"baseCompletedUtc"`
	FinalStartedUTC   string `json:"finalStartedUtc"`
	FinalCompletedUTC string `json:"finalCompletedUtc"`
	TraceStoppedUTC   string `json:"traceStoppedUtc"`
}

func assessETWCaptureEvidence(path string, m etwQualificationMap, geometry etwComparisonGeometry) (etwCaptureAssessment, error) {
	var result etwCaptureAssessment
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	result.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	var evidence etwCaptureEvidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		return result, fmt.Errorf("decode collector evidence: %w", err)
	}
	return validateETWCaptureEvidence(evidence, m, geometry, result)
}

func validateETWCaptureEvidence(e etwCaptureEvidence, m etwQualificationMap, g etwComparisonGeometry, result etwCaptureAssessment) (etwCaptureAssessment, error) {
	issue := func(message string) { result.Issues = append(result.Issues, message) }
	if e.SchemaVersion != 1 || e.ComputerName == "" || e.SessionName == "" {
		issue("collector schema, computer and session are required")
	}
	if m.ComputerName != "" && !strings.EqualFold(e.ComputerName, m.ComputerName) {
		issue("collector computer does not match the candidate map")
	}
	// The collector invokes comparison while in this phase, then persists its
	// final status. Both states can be assessed during a read-only replay.
	if e.Phase != "comparing" && e.Phase != "comparison-completed" {
		issue("collector has not completed both captures and stopped the trace")
	}
	if g.DiskOffset < 0 || g.Size <= 0 || g.DiskOffset > m.DiskSize || g.Size > m.DiskSize-g.DiskOffset {
		issue("comparison geometry is outside the disk")
	}
	result.SnapshotsMatch = e.BaseCapture.SnapshotID == m.BaseSnapshot && e.FinalCapture.SnapshotID == m.FinalSnapshot &&
		m.BaseSnapshot != "" && m.FinalSnapshot != "" && m.BaseSnapshot != m.FinalSnapshot &&
		e.BaseCapture.Size == g.Size && e.FinalCapture.Size == g.Size && g.Size > 0
	if !result.SnapshotsMatch {
		issue("capture snapshot IDs or image sizes do not match the candidate map and comparison")
	}
	stages := []string{"before-trace", "before-base-capture", "after-base-capture", "before-final-capture", "after-final-capture", "after-trace"}
	observationTimes := make([]time.Time, len(stages))
	stable := len(e.Observations) == len(stages)
	if stable {
		first := e.Observations[0]
		partitionOffset, partitionSize := g.DiskOffset, g.Size
		if e.ImageScope == "disk" {
			partitionOffset, partitionSize = first.PartitionOffset, first.PartitionSize
			baseHash, baseErr := hex.DecodeString(e.BaseCapture.OutsideSHA256)
			finalHash, finalErr := hex.DecodeString(e.FinalCapture.OutsideSHA256)
			if g.DiskOffset != 0 || g.Size != m.DiskSize ||
				e.BaseCapture.PartitionOffset != partitionOffset || e.FinalCapture.PartitionOffset != partitionOffset ||
				e.BaseCapture.PartitionSize != partitionSize || e.FinalCapture.PartitionSize != partitionSize ||
				baseErr != nil || finalErr != nil || len(baseHash) != sha256.Size || len(finalHash) != sha256.Size {
				issue("whole-disk captures require partition geometry and verified outside-partition hashes")
			}
			result.Warnings = append(result.Warnings, "whole-disk lab images combine a VSS NTFS partition with physical bytes outside it; they are not atomic disk snapshots")
		} else if e.ImageScope != "" && e.ImageScope != "partition" {
			issue("unknown collector image scope")
		}
		stable = first.DiskID == m.DiskID && first.DiskID != "" && first.DiskSize == m.DiskSize &&
			first.DiskNumber != nil && *first.DiskNumber >= 0 && (first.SectorSize == 512 || first.SectorSize == 4096) &&
			(m.DiskNumber == nil || *first.DiskNumber == int64(*m.DiskNumber)) &&
			first.PartitionOffset == partitionOffset && first.PartitionSize == partitionSize && first.PartitionNumber > 0 &&
			partitionOffset >= 0 && partitionSize > 0 && partitionOffset <= m.DiskSize && partitionSize <= m.DiskSize-partitionOffset &&
			first.PartitionGUID != "" && first.VolumeID != "" && strings.EqualFold(first.FileSystem, "NTFS") &&
			first.AllocationUnitSize >= first.SectorSize && first.AllocationUnitSize%first.SectorSize == 0 &&
			g.DiskOffset%first.SectorSize == 0 && g.Size%first.SectorSize == 0
		// Compare every identity field, excluding the stage and observation time.
		first.Stage, first.ObservedUTC = "", ""
		for i, observed := range e.Observations {
			if observed.Stage != stages[i] {
				stable = false
			}
			parsed, err := time.Parse(time.RFC3339Nano, observed.ObservedUTC)
			observationTimes[i] = parsed
			if err != nil {
				issue("invalid observation time at " + stages[i])
			}
			observed.Stage, observed.ObservedUTC = "", ""
			if observed.DiskNumber == nil || first.DiskNumber == nil || *observed.DiskNumber != *first.DiskNumber {
				stable = false
			}
			observed.DiskNumber = first.DiskNumber
			if observed != first {
				stable = false
			}
		}
	}
	result.EndpointIdentityStable = stable
	if !stable {
		issue("six ordered identity observations must match each other and the comparison geometry")
	}

	captureTimes := make([]time.Time, 5)
	for i, value := range []string{e.BaseStartedUTC, e.BaseCompletedUTC, e.FinalStartedUTC, e.FinalCompletedUTC, e.TraceStoppedUTC} {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			issue("capture and trace-stop times must be valid RFC3339 timestamps")
			break
		}
		captureTimes[i] = parsed
	}
	timeline := []time.Time{observationTimes[0], observationTimes[1], captureTimes[0], captureTimes[1], observationTimes[2],
		observationTimes[3], captureTimes[2], captureTimes[3], observationTimes[4], captureTimes[4], observationTimes[5]}
	ordered := true
	for i, value := range timeline {
		if value.IsZero() || (i > 0 && value.Before(timeline[i-1])) {
			ordered = false
		}
	}
	if !ordered || !captureTimes[0].Before(captureTimes[1]) || !captureTimes[2].Before(captureTimes[3]) {
		issue("capture and observation chronology is inconsistent")
	}
	if m.TraceHeader == nil || validateETWTraceMetadata(*m.TraceHeader) != nil {
		issue("a finalized native ETL header is required for capture timing")
	} else {
		start, _ := time.Parse(time.RFC3339Nano, m.TraceHeader.StartUTC)
		end, _ := time.Parse(time.RFC3339Nano, m.TraceHeader.EndUTC)
		result.CaptureCallsWithinTrace = ordered && !captureTimes[0].Before(start) && !captureTimes[3].After(end) &&
			!start.Before(observationTimes[0]) && !end.After(captureTimes[4])
		if !result.CaptureCallsWithinTrace {
			issue("native ETL session does not enclose both capture calls within collector observations")
		}
		xmlStart, _ := time.Parse(time.RFC3339Nano, m.StartUTC)
		xmlEnd, _ := time.Parse(time.RFC3339Nano, m.EndUTC)
		if xmlStart.IsZero() || xmlEnd.IsZero() || xmlStart.Before(start) || xmlEnd.After(end) {
			result.Warnings = append(result.Warnings, "XML event bounds extend outside the native session; they are not used to verify capture timing or filter candidates")
		}
	}
	if e.IdentityWatch != nil {
		if err := validateETWIdentityWatch(*e.IdentityWatch, e, m); err != nil {
			issue("native identity observer: " + err.Error())
		} else if stable && result.CaptureCallsWithinTrace && len(result.Issues) == 0 {
			result.ContinuousIdentity = true
			result.IdentityScope = "one observed physical device lifetime covering this trace; no identity continuity across restart"
		}
	}
	result.Valid = len(result.Issues) == 0
	if !result.Valid {
		return result, errors.New(strings.Join(result.Issues, "; "))
	}
	return result, nil
}
