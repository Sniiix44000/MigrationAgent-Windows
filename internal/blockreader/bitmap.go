package blockreader

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
)

type NTFSAllocationBitmap struct {
	BytesPerCluster int64  `json:"bytesPerCluster"`
	ClusterCount    int64  `json:"clusterCount"`
	Bits            []byte `json:"bits"`
}

// VOLUME_BITMAP_BUFFER can round StartingLcn down. Retain all returned pages,
// check overlap, and reject short, changing, or non-progressing responses.
func readAllocationBitmapPages(ctx context.Context, clusters int64, fetch func(int64) ([]byte, bool, error)) ([]byte, error) {
	if clusters <= 0 || clusters > (128<<20)*8 {
		return nil, errors.New("NTFS allocation bitmap exceeds lab size limit")
	}
	result := make([]byte, (clusters+7)/8)
	for next := int64(0); next < clusters; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, more, err := fetch(next)
		if err != nil {
			return nil, err
		}
		if len(page) < 17 {
			return nil, errors.New("short NTFS allocation bitmap page")
		}
		start, remaining := int64(binary.LittleEndian.Uint64(page)), int64(binary.LittleEndian.Uint64(page[8:]))
		if start < 0 || start > next || start%8 != 0 || remaining != clusters-start || int64(len(page)-16) > (remaining+7)/8 {
			return nil, errors.New("invalid NTFS allocation bitmap page geometry")
		}
		end := start + min(remaining, int64(len(page)-16)*8)
		if end <= next {
			return nil, errors.New("NTFS allocation bitmap did not progress")
		}
		skip := (next - start) / 8
		if !bytes.Equal(result[start/8:next/8], page[16:16+skip]) {
			return nil, errors.New("NTFS allocation bitmap changed across overlapping pages")
		}
		copy(result[next/8:(end+7)/8], page[16+skip:])
		if !more && end < clusters {
			return nil, errors.New("NTFS allocation bitmap ended before the last cluster")
		}
		next = end
	}
	return result, nil
}
