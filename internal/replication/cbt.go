package replication

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
)

const WindowsCBTProvider = "windows-storage-filter"

type CBTMap struct {
	Version       int                   `json:"version"`
	Provider      string                `json:"provider"`
	DiskID        string                `json:"diskId"`
	BaseSnapshot  string                `json:"baseSnapshot"`
	FinalSnapshot string                `json:"finalSnapshot"`
	BaseChangeID  string                `json:"baseChangeId"`
	BaseSHA256    string                `json:"baseSha256"`
	Size          int64                 `json:"size"`
	SectorSize    uint32                `json:"sectorSize"`
	Pages         []CBTPage             `json:"pages"`
	Windows       *WindowsCBTCheckpoint `json:"windows,omitempty"`
}

// WindowsCBTCheckpoint describes the continuity asserted by a disk filter.
// Qualification also requires an independent hash of the final source.
type WindowsCBTCheckpoint struct {
	Base          string `json:"baseCheckpoint"`
	Final         string `json:"finalCheckpoint"`
	Continuous    bool   `json:"continuous"`
	CleanShutdown bool   `json:"cleanShutdown"`
}

type CBTRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

type CBTPage struct {
	CBTRange
	Changed []CBTRange `json:"changed"`
}

// Candidates validates coverage before using the map to skip source reads.
// The caller provides a trusted map for the exact base and source views.
func (m CBTMap) Candidates() ([]CBTRange, error) {
	sector := int64(m.SectorSize)
	if m.Version != 1 || (sector != 512 && sector != 4096) ||
		m.Size <= 0 || m.Size%sector != 0 {
		return nil, errors.New("invalid CBT map identity or disk geometry")
	}
	switch m.Provider {
	case "vmware":
		if m.Windows != nil || m.DiskID == "" || m.BaseSnapshot == "" ||
			m.FinalSnapshot == "" || m.BaseSnapshot == m.FinalSnapshot ||
			m.BaseChangeID == "" || m.BaseChangeID == "*" {
			return nil, errors.New("invalid VMware CBT snapshot identity")
		}
	case WindowsCBTProvider:
		guid, err := hex.DecodeString(m.DiskID)
		if err != nil || len(guid) != 16 || m.BaseSnapshot != "" || m.FinalSnapshot != "" ||
			m.BaseChangeID != "" || m.Windows == nil || m.Windows.Base == "" || m.Windows.Final == "" ||
			m.Windows.Base == m.Windows.Final || !m.Windows.Continuous || !m.Windows.CleanShutdown {
			return nil, errors.New("Windows CBT disk identity or continuity is invalid; full scan required")
		}
	default:
		return nil, errors.New("unsupported CBT provider")
	}
	var ranges []CBTRange
	var cursor int64
	for _, page := range m.Pages {
		if page.Offset != cursor || page.Length <= 0 || page.Length > m.Size-cursor || page.Length%sector != 0 || page.Changed == nil {
			return nil, fmt.Errorf("invalid or missing CBT page at byte %d", cursor)
		}
		end := cursor + page.Length
		for _, changed := range page.Changed {
			if changed.Offset < cursor || changed.Offset >= end || changed.Length <= 0 ||
				changed.Length > end-changed.Offset || changed.Offset%sector != 0 || changed.Length%sector != 0 {
				return nil, fmt.Errorf("invalid CBT range in page at byte %d", cursor)
			}
			first := changed.Offset / blockSize * blockSize
			last := (changed.Offset + changed.Length - 1) / blockSize * blockSize
			ranges = append(ranges, CBTRange{first, last - first + min(int64(blockSize), m.Size-last)})
		}
		cursor = end
	}
	if cursor != m.Size {
		return nil, errors.New("CBT pages do not cover the complete source disk")
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].Offset < ranges[j].Offset })
	merged := ranges[:0]
	for _, r := range ranges {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if r.Offset <= last.Offset+last.Length {
				last.Length = max(last.Length, r.Offset+r.Length-last.Offset)
				continue
			}
		}
		merged = append(merged, r)
	}
	return merged, nil
}

type cbtView struct {
	base, source Image
	ranges       []CBTRange
	sourceRead   int64
}

func (v *cbtView) Size() int64 { return v.source.Size() }

func (v *cbtView) changed(offset int64) bool {
	i := sort.Search(len(v.ranges), func(i int) bool {
		return v.ranges[i].Offset+v.ranges[i].Length > offset
	})
	return i < len(v.ranges) && v.ranges[i].Offset <= offset
}

func (v *cbtView) ReadAt(p []byte, offset int64) (int, error) {
	if v.changed(offset) {
		n, err := v.source.ReadAt(p, offset)
		v.sourceRead += int64(n)
		return n, err
	}
	return v.base.ReadAt(p, offset)
}

// DeltaFromCBT reads only candidate blocks from source. Reading the base
// preserves the existing whole-image SHA-256 and delta format.
func DeltaFromCBT(ctx context.Context, dst io.WriteSeeker, base, source Image, m CBTMap, expected [sha256.Size]byte) (VerifiedDelta, error) {
	if base.Size() != m.Size || source.Size() != m.Size {
		return VerifiedDelta{}, errors.New("CBT map disk size does not match the images")
	}
	ranges, err := m.Candidates()
	if err != nil {
		return VerifiedDelta{}, err
	}
	view := &cbtView{base: base, source: source, ranges: ranges}
	baseHash := sha256.New()
	baseData := make([]byte, blockSize)
	result, err := writeDelta(ctx, dst, view, func(offset int64, revised []byte) (bool, error) {
		if !view.changed(offset) {
			baseHash.Write(revised)
			return false, nil
		}
		original := baseData[:len(revised)]
		if err := readBlock(base, original, offset); err != nil {
			return false, err
		}
		baseHash.Write(original)
		return !bytes.Equal(original, revised), nil
	}, func() ([sha256.Size]byte, error) {
		digest := [sha256.Size]byte(baseHash.Sum(nil))
		if digest != expected {
			return digest, errors.New("base image SHA-256 does not match the verified CBT generation")
		}
		return digest, nil
	}, m.Size)
	result.CurrentBytesRead = view.sourceRead
	return result, err
}
