package replication

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

type USNCheckpoint struct {
	VolumeID  string `json:"volumeId"`
	JournalID uint64 `json:"journalId"`
	NextUSN   int64  `json:"nextUsn"`
}

type USNReport struct {
	Checkpoint         USNCheckpoint    `json:"checkpoint"`
	Records            int64            `json:"records"`
	UnsupportedRecords int64            `json:"unsupportedRecords"`
	Files              int64            `json:"files"`
	FileReferences     []uint64         `json:"fileReferences"`
	Reasons            map[string]int64 `json:"reasons"`
}

// VolumeExtent is an allocated run in a volume, expressed in bytes. Sparse
// ranges are omitted; callers must treat the result as a candidate set.
type VolumeExtent struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

type FileExtentReport struct {
	VolumeID string         `json:"volumeId"`
	FileID   uint64         `json:"fileId"`
	FileSize int64          `json:"fileSize"`
	Extents  []VolumeExtent `json:"extents"`
	Complete bool           `json:"complete"`
}

// CandidateBlocksForExtents rounds allocated byte ranges outward to the
// replication block size. It is conservative per file extent, but cannot
// account for NTFS metadata or unrelated volume writes.
func CandidateBlocksForExtents(size int64, reports []FileExtentReport) ([]int64, error) {
	if size <= 0 {
		return nil, errors.New("image size must be positive")
	}
	blocks := make(map[int64]struct{})
	for _, report := range reports {
		if !report.Complete {
			return nil, errors.New("incomplete file extent report; full scan required")
		}
		for _, extent := range report.Extents {
			if extent.Offset < 0 || extent.Length <= 0 || extent.Offset > size || extent.Length > size-extent.Offset {
				return nil, fmt.Errorf("file extent is outside the image")
			}
			first := extent.Offset / blockSize * blockSize
			last := (extent.Offset + extent.Length - 1) / blockSize * blockSize
			for offset := first; ; offset += blockSize {
				blocks[offset] = struct{}{}
				if offset == last {
					break
				}
			}
		}
	}
	out := make([]int64, 0, len(blocks))
	for offset := range blocks {
		out = append(out, offset)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func LoadUSNCheckpoint(path string) (USNCheckpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return USNCheckpoint{}, err
	}
	var checkpoint USNCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil {
		return USNCheckpoint{}, err
	}
	if checkpoint.VolumeID == "" || checkpoint.JournalID == 0 || checkpoint.NextUSN < 0 {
		return USNCheckpoint{}, errors.New("invalid USN checkpoint")
	}
	return checkpoint, nil
}

func SaveUSNCheckpoint(path string, checkpoint USNCheckpoint) error {
	data, err := json.MarshalIndent(checkpoint, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}
