package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"sort"
	"strings"
)

// Snapshot allocation changes supplement DiskIo writes in lab comparisons.
// They do not prove coverage when a cluster is freed and reused between points.
type etwAllocationMap struct {
	Version         int    `json:"version"`
	Provider        string `json:"provider"`
	DiskID          string `json:"diskId"`
	SnapshotID      string `json:"snapshotId"`
	PartitionOffset int64  `json:"partitionOffset"`
	PartitionSize   int64  `json:"partitionSize"`
	BytesPerCluster int64  `json:"bytesPerCluster"`
	ClusterCount    int64  `json:"clusterCount"`
	Bits            []byte `json:"bits"`
}

type etwAllocationAssessment struct {
	BaseSHA256                string `json:"baseSha256"`
	CurrentSHA256             string `json:"currentSha256"`
	FreedClusters             int64  `json:"freedClusters"`
	AllocatedClusters         int64  `json:"allocatedClusters"`
	AllocationCandidateBlocks int    `json:"allocationCandidateBlocks"`
	ETWCandidateBlocks        int    `json:"etwCandidateBlocks"`
	CombinedCandidateBlocks   int    `json:"combinedCandidateBlocks"`
	PartitionOffset           int64  `json:"partitionOffset"`
	PartitionSize             int64  `json:"partitionSize"`
	BytesPerCluster           int64  `json:"bytesPerCluster"`
	Note                      string `json:"note"`
}

func loadETWAllocationMap(path string) (etwAllocationMap, string, error) {
	var result etwAllocationMap
	file, err := os.Open(path)
	if err != nil {
		return result, "", err
	}
	defer file.Close()
	// This experiment accepts at most 128 MiB of decoded allocation bits.
	// Bound the JSON read too, before allocating from an untrusted artifact.
	const limit = 180 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return result, "", err
	}
	if len(data) > limit {
		return result, "", errors.New("allocation map exceeds lab size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return result, "", err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return result, "", errors.New("trailing allocation map data")
	}
	return result, fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func validateETWAllocationMap(a etwAllocationMap, m etwQualificationMap, snapshot string) error {
	if a.Version != 1 || a.Provider != "ntfs-allocation-bitmap" || !strings.EqualFold(a.DiskID, m.DiskID) || a.SnapshotID != snapshot {
		return errors.New("allocation map disk or snapshot identity differs from ETW generations")
	}
	if a.PartitionOffset < 0 || a.PartitionSize <= 0 || a.PartitionOffset > m.DiskSize || a.PartitionSize > m.DiskSize-a.PartitionOffset ||
		a.BytesPerCluster < 512 || a.BytesPerCluster > 65536 || a.BytesPerCluster&(a.BytesPerCluster-1) != 0 ||
		a.ClusterCount <= 0 || a.ClusterCount > a.PartitionSize/a.BytesPerCluster || a.PartitionSize-a.ClusterCount*a.BytesPerCluster > a.BytesPerCluster ||
		a.PartitionOffset%512 != 0 || a.PartitionSize%512 != 0 || len(a.Bits) > 128<<20 || int64(len(a.Bits)) != (a.ClusterCount+7)/8 {
		return errors.New("invalid NTFS allocation bitmap geometry or length")
	}
	return nil
}

func collectETWAllocationCandidates(basePath, currentPath string, m etwQualificationMap, geometry etwComparisonGeometry, partition bool) ([]int64, *etwAllocationAssessment, error) {
	base, baseHash, err := loadETWAllocationMap(basePath)
	if err != nil {
		return nil, nil, fmt.Errorf("base allocation bitmap: %w", err)
	}
	current, currentHash, err := loadETWAllocationMap(currentPath)
	if err != nil {
		return nil, nil, fmt.Errorf("current allocation bitmap: %w", err)
	}
	if err := validateETWAllocationMap(base, m, m.BaseSnapshot); err != nil {
		return nil, nil, err
	}
	if err := validateETWAllocationMap(current, m, m.FinalSnapshot); err != nil {
		return nil, nil, err
	}
	if base.PartitionOffset != current.PartitionOffset || base.PartitionSize != current.PartitionSize || base.BytesPerCluster != current.BytesPerCluster || base.ClusterCount != current.ClusterCount {
		return nil, nil, errors.New("NTFS allocation geometry changed between snapshots")
	}
	if partition && (geometry.DiskOffset != base.PartitionOffset || geometry.Size != base.PartitionSize) {
		return nil, nil, errors.New("allocation bitmap does not describe the compared partition")
	}
	summary := &etwAllocationAssessment{BaseSHA256: baseHash, CurrentSHA256: currentHash, PartitionOffset: base.PartitionOffset, PartitionSize: base.PartitionSize, BytesPerCluster: base.BytesPerCluster,
		Note: "Lab union of DiskIo writes and snapshot allocation changes; clusters freed and reused between snapshots, device identity continuity and shutdown coverage remain unqualified"}
	blocks := make(map[int64]struct{})
	for i, old := range base.Bits {
		changed := old ^ current.Bits[i]
		for changed != 0 {
			bit := bits.TrailingZeros8(changed)
			changed &^= 1 << bit
			lcn := int64(i)*8 + int64(bit)
			if lcn >= base.ClusterCount {
				continue
			} // padding is not a cluster
			if old&(1<<bit) != 0 {
				summary.FreedClusters++
			} else {
				summary.AllocatedClusters++
			}
			start := base.PartitionOffset + lcn*base.BytesPerCluster - geometry.DiskOffset
			end := start + base.BytesPerCluster - 1
			last := end / (1 << 20) * (1 << 20)
			for offset := start / (1 << 20) * (1 << 20); ; offset += 1 << 20 {
				blocks[offset] = struct{}{}
				if offset == last {
					break
				}
			}
		}
	}
	offsets := make([]int64, 0, len(blocks))
	for offset := range blocks {
		offsets = append(offsets, offset)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	summary.AllocationCandidateBlocks = len(offsets)
	return offsets, summary, nil
}

func mergeETWCandidateOffsets(left, right []int64) []int64 {
	result := append(append(make([]int64, 0, len(left)+len(right)), left...), right...)
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	unique := result[:0]
	for _, offset := range result {
		if len(unique) == 0 || unique[len(unique)-1] != offset {
			unique = append(unique, offset)
		}
	}
	return unique
}
