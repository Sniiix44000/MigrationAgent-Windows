package blockreader

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"syscall"
	"unsafe"
)

const (
	diskGetLengthInfo   = 0x7405c
	getNTFSVolumeData   = 0x90064
	allowExtendedDASDIO = 0x90083
)

var snapshotPath = regexp.MustCompile("(?i)^" + regexp.QuoteMeta("\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy") + "[0-9]+$")

type snapshotOpener struct{}

func NewSnapshotOpener() Opener { return snapshotOpener{} }

func (snapshotOpener) Open(ctx context.Context, path string) (Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !snapshotPath.MatchString(path) {
		return nil, errors.New("expected a local VSS shadow copy device path")
	}
	handle, err := openReadDevice(path)
	if err != nil {
		return nil, fmt.Errorf("open VSS device: %w", err)
	}
	size, alignment, err := geometry(handle)
	if err != nil {
		return nil, errors.Join(err, syscall.CloseHandle(handle))
	}
	return &snapshotReader{handle: handle, size: size, alignment: alignment}, nil
}

func OpenPhysicalDisk(number uint32, sector uint32, expectedBytes int64) (Reader, error) {
	if sector != 512 && sector != 4096 {
		return nil, errors.New("unsupported physical disk logical sector size")
	}
	handle, err := openReadDevice(fmt.Sprintf(`\\.\PhysicalDrive%d`, number))
	if err != nil {
		return nil, fmt.Errorf("open physical disk: %w", err)
	}
	size, err := deviceLength(handle)
	if err == nil && (size <= 0 || size%int64(sector) != 0 || size != expectedBytes) {
		err = errors.New("physical disk length differs from Windows storage geometry")
	}
	if err != nil {
		return nil, errors.Join(err, syscall.CloseHandle(handle))
	}
	return &snapshotReader{handle: handle, size: size, alignment: sector}, nil
}

func openReadDevice(path string) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil, syscall.OPEN_EXISTING, 0, 0)
}

func deviceLength(handle syscall.Handle) (int64, error) {
	var length [8]byte
	var returned uint32
	if err := syscall.DeviceIoControl(handle, diskGetLengthInfo, nil, 0, &length[0], uint32(len(length)), &returned, nil); err != nil {
		return 0, fmt.Errorf("query device length: %w", err)
	}
	if returned < 8 {
		return 0, errors.New("missing device length")
	}
	return int64(binary.LittleEndian.Uint64(length[:])), nil
}

func geometry(handle syscall.Handle) (int64, uint32, error) {
	size, err := deviceLength(handle)
	if err != nil {
		return 0, 0, err
	}
	var returned uint32
	var ntfs [512]byte
	if err := syscall.DeviceIoControl(handle, getNTFSVolumeData, nil, 0, &ntfs[0], uint32(len(ntfs)), &returned, nil); err != nil {
		return 0, 0, fmt.Errorf("query NTFS snapshot sector size: %w", err)
	}
	if returned < 44 {
		return 0, 0, errors.New("missing NTFS snapshot sector size")
	}
	sector := binary.LittleEndian.Uint32(ntfs[40:44])
	if sector == 0 || sector > 65536 || sector&(sector-1) != 0 || size <= 0 || size%int64(sector) != 0 {
		return 0, 0, errors.New("invalid snapshot geometry")
	}
	if err := syscall.DeviceIoControl(handle, allowExtendedDASDIO, nil, 0, nil, 0, &returned, nil); err != nil {
		return 0, 0, fmt.Errorf("allow read access to final volume sectors: %w", err)
	}
	return size, sector, nil
}

type snapshotReader struct {
	mu        sync.Mutex
	handle    syscall.Handle
	size      int64
	alignment uint32
	closed    bool
}

func (s *snapshotReader) Size() int64 { return s.size }

func (s *snapshotReader) Alignment() uint32 { return s.alignment }

func (s *snapshotReader) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 || offset%int64(s.alignment) != 0 || len(p)%int(s.alignment) != 0 {
		return 0, errors.New("unaligned snapshot read")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if offset >= s.size {
		return 0, io.EOF
	}
	requested := len(p)
	if remaining := s.size - offset; remaining < int64(len(p)) {
		p = p[:int(remaining)]
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, errors.New("snapshot reader is closed")
	}
	buffer := p
	alignment := max(uintptr(s.alignment), 4096)
	if uintptr(unsafe.Pointer(&p[0]))%alignment != 0 {
		space := make([]byte, len(p)+int(alignment)-1)
		start := -uintptr(unsafe.Pointer(&space[0])) & (alignment - 1)
		buffer = space[start : start+uintptr(len(p))]
	}
	// The snapshot provider can leave unwritten regions of a read buffer untouched.
	// Initialize it so previous blocks cannot leak into those regions.
	clear(buffer)
	var bytesRead uint32
	position := syscall.Overlapped{Offset: uint32(offset), OffsetHigh: uint32(uint64(offset) >> 32)}
	err := syscall.ReadFile(s.handle, buffer, &bytesRead, &position)
	copy(p, buffer[:bytesRead])
	if err != nil {
		return int(bytesRead), err
	}
	if int(bytesRead) < requested {
		return int(bytesRead), io.EOF
	}
	return int(bytesRead), nil
}

func (s *snapshotReader) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return syscall.CloseHandle(s.handle)
}
