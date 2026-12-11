package blockreader

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
)

func ReadNTFSAllocationBitmap(ctx context.Context, reader Reader) (NTFSAllocationBitmap, error) {
	var result NTFSAllocationBitmap
	s, ok := reader.(*snapshotReader)
	if !ok {
		return result, errors.New("NTFS bitmap requires a native snapshot reader")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return result, errors.New("snapshot reader is closed")
	}
	var ntfs [512]byte
	var returned uint32
	if err := syscall.DeviceIoControl(s.handle, getNTFSVolumeData, nil, 0, &ntfs[0], uint32(len(ntfs)), &returned, nil); err != nil {
		return result, fmt.Errorf("query snapshot NTFS bitmap geometry: %w", err)
	}
	if returned < 48 {
		return result, errors.New("missing NTFS allocation geometry")
	}
	result.BytesPerCluster = int64(binary.LittleEndian.Uint32(ntfs[44:]))
	result.ClusterCount = int64(binary.LittleEndian.Uint64(ntfs[16:]))
	c := result.BytesPerCluster
	if c < 512 || c > 65536 || c&(c-1) != 0 || result.ClusterCount <= 0 || result.ClusterCount > s.size/c || s.size-result.ClusterCount*c > c {
		return result, errors.New("invalid snapshot allocation geometry")
	}
	bitmap, err := readAllocationBitmapPages(ctx, result.ClusterCount, func(start int64) ([]byte, bool, error) {
		var input [8]byte
		binary.LittleEndian.PutUint64(input[:], uint64(start))
		output := make([]byte, 16+(1<<20))
		var count uint32
		err := syscall.DeviceIoControl(s.handle, 0x9006f, &input[0], uint32(len(input)), &output[0], uint32(len(output)), &count, nil)
		more := errors.Is(err, syscall.ERROR_MORE_DATA)
		if err != nil && !more {
			return nil, false, fmt.Errorf("read snapshot allocation bitmap: %w", err)
		}
		if count > uint32(len(output)) {
			return nil, false, errors.New("oversized NTFS bitmap response")
		}
		return output[:count], more, nil
	})
	result.Bits = bitmap
	return result, err
}
