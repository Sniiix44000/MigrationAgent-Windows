package replication

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

var usnReasonNames = []struct {
	bit  uint32
	name string
}{
	{0x00000001, "dataOverwrite"}, {0x00000002, "dataExtend"}, {0x00000004, "dataTruncation"}, {0x00000008, "namedDataOverwrite"}, {0x00000010, "namedDataExtend"}, {0x00000020, "namedDataTruncation"},
	{0x00000100, "fileCreate"}, {0x00000200, "fileDelete"}, {0x00000400, "eaChange"}, {0x00000800, "securityChange"}, {0x00001000, "renameOldName"}, {0x00002000, "renameNewName"}, {0x00004000, "indexableChange"}, {0x00008000, "basicInfoChange"}, {0x00010000, "hardLinkChange"}, {0x00020000, "compressionChange"}, {0x00040000, "encryptionChange"}, {0x00080000, "objectIdChange"}, {0x00100000, "reparsePointChange"}, {0x00200000, "streamChange"}, {0x00400000, "transactedChange"}, {0x00800000, "integrityChange"}, {0x80000000, "close"},
}

// appendUSNRecords fails closed on truncated records and counts unknown record
// versions as unsupported instead of silently treating the report as complete.
func appendUSNRecords(records []byte, report *USNReport, seen map[uint64]bool) error {
	for pos := 0; pos < len(records); {
		if len(records)-pos < 8 {
			return errors.New("short USN record header")
		}
		length := int(binary.LittleEndian.Uint32(records[pos:]))
		if length < 8 || length > len(records)-pos {
			return errors.New("malformed USN record")
		}
		record := records[pos : pos+length]
		version := binary.LittleEndian.Uint16(record[4:])
		var reason uint32
		var fileReference uint64
		switch version {
		case 2:
			if length < 60 {
				return errors.New("short USN V2 record")
			}
			fileReference = binary.LittleEndian.Uint64(record[8:])
			reason = binary.LittleEndian.Uint32(record[40:])
		case 3:
			if length < 76 {
				return errors.New("short USN V3 record")
			}
			reason = binary.LittleEndian.Uint32(record[56:])
		case 4:
			if length < 64 {
				return errors.New("short USN V4 record")
			}
			reason = binary.LittleEndian.Uint32(record[48:])
		default:
			report.UnsupportedRecords++
			report.Records++
			pos += length
			continue
		}
		if reason&0x80ffffff != 0 {
			for _, item := range usnReasonNames {
				if reason&item.bit != 0 {
					report.Reasons[item.name]++
				}
			}
			if version != 2 {
				report.UnsupportedRecords++
			} else if !seen[fileReference] {
				seen[fileReference] = true
				report.FileReferences = append(report.FileReferences, fileReference)
			}
		}
		report.Records++
		pos += length
	}
	return nil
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

// readRetrievalExtents consumes every page of FSCTL_GET_RETRIEVAL_POINTERS.
// A partial page can be smaller than the supplied buffer: only the explicit
// ERROR_MORE_DATA result determines whether another query is necessary.
func readRetrievalExtents(ctx context.Context, clusterSize int64, query func(int64) ([]byte, bool, error)) ([]VolumeExtent, error) {
	if clusterSize <= 0 {
		return nil, errors.New("invalid NTFS cluster size")
	}
	var startVCN int64
	extents := make([]VolumeExtent, 0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buf, more, err := query(startVCN)
		if err != nil {
			return nil, fmt.Errorf("query file extents: %w", err)
		}
		if len(buf) < 16 {
			return nil, errors.New("short retrieval pointer response")
		}
		count := binary.LittleEndian.Uint32(buf[:4])
		if uint64(count) > uint64((len(buf)-16)/16) {
			return nil, errors.New("malformed retrieval pointer response")
		}
		prev := int64(binary.LittleEndian.Uint64(buf[8:16]))
		if prev < 0 || prev > startVCN {
			return nil, errors.New("invalid retrieval pointer starting VCN")
		}
		for i := uint32(0); i < count; i++ {
			pos := 16 + int(i)*16
			next := int64(binary.LittleEndian.Uint64(buf[pos : pos+8]))
			lcn := int64(binary.LittleEndian.Uint64(buf[pos+8 : pos+16]))
			if next <= prev || lcn < -1 {
				return nil, errors.New("invalid retrieval pointer range")
			}
			if lcn >= 0 {
				clusters := next - prev
				if lcn > math.MaxInt64/clusterSize || clusters > math.MaxInt64/clusterSize || lcn > math.MaxInt64/clusterSize-clusters {
					return nil, errors.New("physical NTFS extent overflows")
				}
				extents = append(extents, VolumeExtent{Offset: lcn * clusterSize, Length: clusters * clusterSize})
			}
			prev = next
		}
		if !more {
			if (count == 0 && startVCN != 0) || (count > 0 && prev <= startVCN) {
				return nil, errors.New("retrieval pointer query did not advance")
			}
			return extents, nil
		}
		if count == 0 || prev <= startVCN {
			return nil, errors.New("partial retrieval pointer query did not advance")
		}
		startVCN = prev
	}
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
