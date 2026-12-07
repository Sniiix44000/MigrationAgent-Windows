//go:build windows

package replication

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fsctlQueryUsnJournal      = 0x000900f4
	fsctlReadUsnJournal       = 0x000900bb
	fsctlGetRetrievalPointers = 0x00090073
	usnReasonMask             = 0x80ffffff
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")
var deviceIoControl = kernel32.NewProc("DeviceIoControl")
var openFileByID = kernel32.NewProc("OpenFileById")

func createFileByID(descriptor *uint16, volume syscall.Handle) (syscall.Handle, error) {
	// OpenFileById takes the volume handle first and a FILE_ID_DESCRIPTOR,
	// unlike CreateFileW which interprets its first argument as a path.
	r, _, e := openFileByID.Call(uintptr(volume), uintptr(unsafe.Pointer(descriptor)), uintptr(syscall.GENERIC_READ), uintptr(syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE), 0, 0x02000000)
	if syscall.Handle(r) == syscall.InvalidHandle {
		if e != syscall.Errno(0) {
			return syscall.InvalidHandle, e
		}
		return syscall.InvalidHandle, syscall.EINVAL
	}
	return syscall.Handle(r), nil
}

type retrievalPointerHeader struct {
	ExtentCount uint32
	StartingVCN int64
}

type retrievalPointer struct {
	NextVCN int64
	Lcn     int64
}

type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// ReadNTFSFileExtents resolves a live NTFS file ID to allocated volume runs.
// The extents describe the volume layout and must be mapped to replication
// blocks and verified against a full image comparison before use.
func ReadNTFSFileExtents(ctx context.Context, drive string, fileID uint64) (FileExtentReport, error) {
	if err := ctx.Err(); err != nil {
		return FileExtentReport{}, err
	}
	if len(drive) != 1 || fileID == 0 {
		return FileExtentReport{}, errors.New("drive letter and nonzero file ID are required")
	}
	letter := strings.ToUpper(drive)
	root, _ := syscall.UTF16PtrFromString(letter + `:\`)
	var volume [64]uint16
	var serial uint32
	var fsName [32]uint16
	if err := windows.GetVolumeInformation(root, &volume[0], uint32(len(volume)), &serial, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		return FileExtentReport{}, err
	}
	if syscall.UTF16ToString(fsName[:]) != "NTFS" {
		return FileExtentReport{}, errors.New("file extent lookup requires NTFS")
	}
	path, _ := syscall.UTF16PtrFromString(`\\.\` + letter + `:`)
	vol, err := syscall.CreateFile(path, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return FileExtentReport{}, err
	}
	defer syscall.CloseHandle(vol)
	var openByID [24]byte
	// FILE_ID_DESCRIPTOR: size, type=FileIdType, 128-bit ID.
	binary.LittleEndian.PutUint32(openByID[0:4], uint32(len(openByID)))
	binary.LittleEndian.PutUint32(openByID[4:8], 0)
	// The 16-byte union begins at offset 8; legacy USN_RECORD_V2 IDs occupy
	// the low 64 bits and are zero-extended for FILE_ID_DESCRIPTOR.
	binary.LittleEndian.PutUint64(openByID[8:16], fileID)
	file, err := createFileByID((*uint16)(unsafe.Pointer(&openByID[0])), vol)
	if err != nil {
		return FileExtentReport{}, fmt.Errorf("open file ID %d (deleted or unavailable files cannot be mapped): %w", fileID, err)
	}
	defer syscall.CloseHandle(file)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file), &info); err != nil {
		return FileExtentReport{}, err
	}
	actualID := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	if actualID != fileID || info.VolumeSerialNumber != serial {
		return FileExtentReport{}, errors.New("opened file identity does not match requested volume and file ID")
	}
	fileSize := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	if fileSize == 0 {
		return FileExtentReport{VolumeID: fmt.Sprintf("%08x", serial), FileID: fileID, FileSize: 0, Extents: []VolumeExtent{}, Complete: true}, nil
	}
	var volumeData struct {
		VolumeSerialNumber           uint64
		NumberSectors                uint64
		TotalClusters                uint64
		FreeClusters                 uint64
		TotalReserved                uint64
		BytesPerSector               uint32
		BytesPerCluster              uint32
		BytesPerFileRecordSegment    uint32
		ClustersPerFileRecordSegment uint32
		MftValidDataLength           int64
		MftStartLcn                  int64
		Mft2StartLcn                 int64
		MftZoneStart                 int64
		MftZoneEnd                   int64
	}
	volBuf := unsafe.Slice((*byte)(unsafe.Pointer(&volumeData)), int(unsafe.Sizeof(volumeData)))
	if _, err := usnControl(vol, 0x00090064, nil, 0, volBuf); err != nil {
		return FileExtentReport{}, fmt.Errorf("query NTFS cluster geometry: %w", err)
	}
	if volumeData.BytesPerCluster == 0 {
		return FileExtentReport{}, errors.New("invalid NTFS cluster size")
	}
	var startVCN int64
	extents := make([]VolumeExtent, 0)
	for {
		if err := ctx.Err(); err != nil {
			return FileExtentReport{}, err
		}
		input := startVCN
		buf := make([]byte, 1<<20)
		n, err := usnControl(file, fsctlGetRetrievalPointers, unsafe.Pointer(&input), 8, buf)
		if err != nil {
			return FileExtentReport{}, fmt.Errorf("query file extents: %w", err)
		}
		if n < 16 {
			return FileExtentReport{}, errors.New("short retrieval pointer response")
		}
		header := (*retrievalPointerHeader)(unsafe.Pointer(&buf[0]))
		if header.ExtentCount > uint32((int(n)-16)/16) {
			return FileExtentReport{}, errors.New("malformed retrieval pointer response")
		}
		if header.ExtentCount == 0 {
			break
		}
		prev := header.StartingVCN
		for i := uint32(0); i < header.ExtentCount; i++ {
			run := (*retrievalPointer)(unsafe.Pointer(&buf[16+int(i)*16]))
			if run.NextVCN <= prev {
				return FileExtentReport{}, errors.New("invalid retrieval pointer VCN range")
			}
			if run.Lcn >= 0 {
				offset := run.Lcn * int64(volumeData.BytesPerCluster)
				length := (run.NextVCN - prev) * int64(volumeData.BytesPerCluster)
				if offset < 0 || length <= 0 {
					return FileExtentReport{}, errors.New("invalid physical NTFS extent")
				}
				extents = append(extents, VolumeExtent{Offset: offset, Length: length})
			}
			prev = run.NextVCN
		}
		if prev <= startVCN {
			return FileExtentReport{}, errors.New("retrieval pointer query did not advance")
		}
		startVCN = prev
		if int(n) < len(buf) {
			break
		}
	}
	return FileExtentReport{VolumeID: fmt.Sprintf("%08x", serial), FileID: fileID, FileSize: fileSize, Extents: extents, Complete: true}, nil
}

type usnJournalData struct {
	JournalID       uint64
	FirstUsn        int64
	NextUsn         int64
	LowestValidUsn  int64
	MaxUsn          int64
	MaximumSize     int64
	AllocationDelta int64
}
type usnReadData struct {
	StartUSN          int64
	ReasonMask        uint32
	ReturnOnlyOnClose uint32
	Timeout           uint64
	BytesToWaitFor    uint64
	JournalID         uint64
}
type usnRecordV2 struct {
	Length          uint32
	Major           uint16
	Minor           uint16
	FileReference   uint64
	ParentReference uint64
	USN             int64
	Timestamp       int64
	Reason          uint32
	SourceInfo      uint32
	SecurityID      uint32
	Attributes      uint32
	NameLength      uint16
	NameOffset      uint16
}

var usnReasonNames = []struct {
	bit  uint32
	name string
}{
	{0x00000001, "dataOverwrite"}, {0x00000002, "dataExtend"}, {0x00000004, "dataTruncation"}, {0x00000008, "namedDataOverwrite"}, {0x00000010, "namedDataExtend"}, {0x00000020, "namedDataTruncation"},
	{0x00000100, "fileCreate"}, {0x00000200, "fileDelete"}, {0x00000400, "eaChange"}, {0x00000800, "securityChange"}, {0x00001000, "renameOldName"}, {0x00002000, "renameNewName"}, {0x00004000, "indexableChange"}, {0x00008000, "basicInfoChange"}, {0x00010000, "hardLinkChange"}, {0x00020000, "compressionChange"}, {0x00040000, "encryptionChange"}, {0x00080000, "objectIdChange"}, {0x00100000, "reparsePointChange"}, {0x00200000, "streamChange"}, {0x00400000, "transactedChange"}, {0x00800000, "integrityChange"}, {0x80000000, "close"},
}

func usnControl(handle syscall.Handle, code uint32, in unsafe.Pointer, inSize uint32, out []byte) (uint32, error) {
	var returned uint32
	r, _, e := deviceIoControl.Call(uintptr(handle), uintptr(code), uintptr(in), uintptr(inSize), uintptr(unsafe.Pointer(&out[0])), uintptr(len(out)), uintptr(unsafe.Pointer(&returned)), 0)
	if r == 0 {
		if e == syscall.Errno(234) { // ERROR_MORE_DATA: output buffer contains valid partial data.
			return returned, nil
		}
		if e != syscall.Errno(0) {
			return 0, e
		}
		return 0, syscall.EINVAL
	}
	return returned, nil
}

// ReadNTFSJournal reads file-change records since checkpoint and returns a new
// checkpoint. It deliberately exports file references, not disk offsets:
// USN records alone cannot safely identify physical extents for deleted,
// sparse, compressed, or metadata files.
func ReadNTFSJournal(ctx context.Context, drive string, checkpoint *USNCheckpoint, _ int64) (USNReport, error) {
	if len(drive) != 1 {
		return USNReport{}, errors.New("drive letter is required")
	}
	letter := strings.ToUpper(drive)
	device, err := syscall.UTF16PtrFromString(`\\.\` + letter + `:`)
	if err != nil {
		return USNReport{}, err
	}
	h, err := syscall.CreateFile(device, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return USNReport{}, err
	}
	defer syscall.CloseHandle(h)
	var volume [64]uint16
	var serial uint32
	root, _ := syscall.UTF16PtrFromString(letter + `:\`)
	var fsName [32]uint16
	if err = windows.GetVolumeInformation(root, &volume[0], uint32(len(volume)), &serial, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		return USNReport{}, err
	}
	if syscall.UTF16ToString(fsName[:]) != "NTFS" {
		return USNReport{}, errors.New("USN journal tracking requires NTFS")
	}
	volumeID := fmt.Sprintf("%08x", serial)
	var journal usnJournalData
	journalBytes := unsafe.Slice((*byte)(unsafe.Pointer(&journal)), int(unsafe.Sizeof(journal)))
	n, err := usnControl(h, fsctlQueryUsnJournal, nil, 0, journalBytes)
	if err != nil {
		return USNReport{}, fmt.Errorf("query USN journal: %w", err)
	}
	if n < uint32(unsafe.Sizeof(journal)) {
		return USNReport{}, errors.New("short USN journal response")
	}
	start := journal.NextUsn
	if checkpoint != nil {
		if checkpoint.VolumeID != volumeID || checkpoint.JournalID != journal.JournalID {
			return USNReport{}, errors.New("USN checkpoint volume or journal identity changed; full scan required")
		}
		if checkpoint.NextUSN < journal.FirstUsn || checkpoint.NextUSN < journal.LowestValidUsn || checkpoint.NextUSN > journal.NextUsn {
			return USNReport{}, errors.New("USN history unavailable or checkpoint invalid; full scan required")
		}
		start = checkpoint.NextUSN
	}
	report := USNReport{Checkpoint: USNCheckpoint{VolumeID: volumeID, JournalID: journal.JournalID, NextUSN: journal.NextUsn}, FileReferences: []uint64{}, Reasons: map[string]int64{}}
	if checkpoint == nil {
		return report, nil
	}
	cursor := start
	seen := make(map[uint64]bool)
	read := usnReadData{JournalID: journal.JournalID, StartUSN: cursor, ReasonMask: usnReasonMask}
	for cursor < journal.NextUsn {
		if err := ctx.Err(); err != nil {
			return USNReport{}, err
		}
		buffer := make([]byte, 1<<20)
		count, err := usnControl(h, fsctlReadUsnJournal, unsafe.Pointer(&read), uint32(unsafe.Sizeof(read)), buffer)
		if err != nil {
			return USNReport{}, fmt.Errorf("read USN journal: %w", err)
		}
		if count < 8 {
			return USNReport{}, errors.New("short USN journal read")
		}
		next := int64(binary.LittleEndian.Uint64(buffer[:8]))
		if next <= cursor {
			return USNReport{}, errors.New("USN journal did not advance")
		}
		for pos := 8; pos+4 <= int(count); {
			length := int(binary.LittleEndian.Uint32(buffer[pos:]))
			if length < 8 || pos+length > int(count) {
				return USNReport{}, errors.New("malformed USN record")
			}
			version := binary.LittleEndian.Uint16(buffer[pos+4:])
			if version == 2 && length >= 60 || version == 3 && length >= 76 || version == 4 && length >= 64 {
				var fileReference uint64
				var reason uint32
				resolvable := version == 2
				if version == 2 {
					record := (*usnRecordV2)(unsafe.Pointer(&buffer[pos]))
					fileReference, reason = record.FileReference, record.Reason
				} else if version == 3 {
					reason = binary.LittleEndian.Uint32(buffer[pos+56:])
				} else {
					reason = binary.LittleEndian.Uint32(buffer[pos+48:])
				}
				if reason&usnReasonMask != 0 {
					for _, item := range usnReasonNames {
						if reason&item.bit != 0 {
							report.Reasons[item.name]++
						}
					}
					if !resolvable {
						// V3/V4 IDs are 128-bit and cannot be passed to this
						// legacy 64-bit resolver without losing identity.
						report.UnsupportedRecords++
					} else if !seen[fileReference] {
						seen[fileReference] = true
						report.FileReferences = append(report.FileReferences, fileReference)
					}
				}
				report.Records++
			}
			pos += length
		}
		cursor = next
		read.StartUSN = cursor
	}
	report.Files = int64(len(report.FileReferences))
	return report, nil
}
