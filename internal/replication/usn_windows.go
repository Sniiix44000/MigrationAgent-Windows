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
)

const (
	fsctlQueryUsnJournal = 0x000900f4
	fsctlReadUsnJournal  = 0x000900bb
	usnReasonMask = 0x80ffffff
)

var kernel32 = syscall.NewLazyDLL("kernel32.dll")
var deviceIoControl = kernel32.NewProc("DeviceIoControl")

type usnJournalData struct {
	JournalID uint64
	FirstUsn int64
	NextUsn int64
	LowestValidUsn int64
	MaxUsn int64
	MaximumSize int64
	AllocationDelta int64
}
type usnReadData struct { JournalID uint64; StartUSN int64; ReasonMask uint32; ReturnOnlyOnClose uint32; Timeout uint64; BytesToWaitFor uint64; Usn int64 }
type usnRecordV2 struct { Length uint32; Major uint16; Minor uint16; FileReference uint64; ParentReference uint64; USN int64; Timestamp int64; Reason uint32; SourceInfo uint32; SecurityID uint32; Attributes uint32; NameLength uint16; NameOffset uint16 }

var usnReasonNames = []struct { bit uint32; name string }{
	{0x00000001,"dataOverwrite"},{0x00000002,"dataExtend"},{0x00000004,"dataTruncation"},{0x00000008,"namedDataOverwrite"},{0x00000010,"namedDataExtend"},{0x00000020,"namedDataTruncation"},
	{0x00000100,"fileCreate"},{0x00000200,"fileDelete"},{0x00000400,"eaChange"},{0x00000800,"securityChange"},{0x00001000,"renameOldName"},{0x00002000,"renameNewName"},{0x00004000,"indexableChange"},{0x00008000,"basicInfoChange"},{0x00010000,"hardLinkChange"},{0x00020000,"compressionChange"},{0x00040000,"encryptionChange"},{0x00080000,"objectIdChange"},{0x00100000,"reparsePointChange"},{0x00200000,"streamChange"},{0x00400000,"transactedChange"},{0x00800000,"integrityChange"},{0x80000000,"close"},
}

func usnControl(handle syscall.Handle, code uint32, in unsafe.Pointer, inSize uint32, out []byte) (uint32, error) {
	var returned uint32
	r, _, e := deviceIoControl.Call(uintptr(handle), uintptr(code), uintptr(in), uintptr(inSize), uintptr(unsafe.Pointer(&out[0])), uintptr(len(out)), uintptr(unsafe.Pointer(&returned)), 0)
	if r == 0 { if e != syscall.Errno(0) { return 0, e }; return 0, syscall.EINVAL }
	return returned, nil
}

// ReadNTFSJournal reads file-change records since checkpoint and returns a new
// checkpoint. It deliberately exports file references, not disk offsets:
// USN records alone cannot safely identify physical extents for deleted,
// sparse, compressed, or metadata files.
func ReadNTFSJournal(ctx context.Context, drive string, checkpoint *USNCheckpoint, _ int64) (USNReport, error) {
	if len(drive) != 1 { return USNReport{}, errors.New("drive letter is required") }
	letter := strings.ToUpper(drive)
	device, err := syscall.UTF16PtrFromString(`\\.\` + letter + `:`)
	if err != nil { return USNReport{}, err }
	h, err := syscall.CreateFile(device, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil { return USNReport{}, err }
	defer syscall.CloseHandle(h)
	var volume [64]uint16
	var serial uint32
	root, _ := syscall.UTF16PtrFromString(letter + `:\`)
	var fsName [32]uint16
	if err = syscall.GetVolumeInformation(root, &volume[0], uint32(len(volume)), &serial, nil, nil, &fsName[0], uint32(len(fsName))); err != nil { return USNReport{}, err }
	if syscall.UTF16ToString(fsName[:]) != "NTFS" { return USNReport{}, errors.New("USN journal tracking requires NTFS") }
	volumeID := fmt.Sprintf("%08x", serial)
	var journal usnJournalData
	journalBytes := unsafe.Slice((*byte)(unsafe.Pointer(&journal)), int(unsafe.Sizeof(journal)))
	n, err := usnControl(h, fsctlQueryUsnJournal, nil, 0, journalBytes)
	if err != nil { return USNReport{}, fmt.Errorf("query USN journal: %w", err) }
	if n < uint32(unsafe.Sizeof(journal)) { return USNReport{}, errors.New("short USN journal response") }
	start := journal.NextUsn
	if checkpoint != nil {
		if checkpoint.VolumeID != volumeID || checkpoint.JournalID != journal.JournalID { return USNReport{}, errors.New("USN checkpoint volume or journal identity changed; full scan required") }
		if checkpoint.NextUSN < journal.FirstUsn || checkpoint.NextUSN < journal.LowestValidUsn || checkpoint.NextUSN > journal.NextUsn { return USNReport{}, errors.New("USN history unavailable or checkpoint invalid; full scan required") }
		start = checkpoint.NextUSN
	}
	report := USNReport{Checkpoint: USNCheckpoint{VolumeID: volumeID, JournalID: journal.JournalID, NextUSN: journal.NextUsn}, FileReferences: []uint64{}, Reasons: map[string]int64{}}
	if checkpoint == nil { return report, nil }
	cursor := start
	seen := make(map[uint64]bool)
	read := usnReadData{JournalID: journal.JournalID, StartUSN: cursor, ReasonMask: usnReasonMask}
	for cursor < journal.NextUsn {
		if err := ctx.Err(); err != nil { return USNReport{}, err }
		buffer := make([]byte, 1<<20)
		count, err := usnControl(h, fsctlReadUsnJournal, unsafe.Pointer(&read), uint32(unsafe.Sizeof(read)), buffer)
		if err != nil { return USNReport{}, fmt.Errorf("read USN journal: %w", err) }
		if count < 8 { return USNReport{}, errors.New("short USN journal read") }
		next := int64(binary.LittleEndian.Uint64(buffer[:8]))
		if next <= cursor { return USNReport{}, errors.New("USN journal did not advance") }
		for pos := 8; pos+4 <= int(count); {
			length := int(binary.LittleEndian.Uint32(buffer[pos:]))
			if length < 8 || pos+length > int(count) { return USNReport{}, errors.New("malformed USN record") }
			version := binary.LittleEndian.Uint16(buffer[pos+4:])
			if (version == 2 && length >= int(unsafe.Sizeof(usnRecordV2{})) || version == 3 && length >= 76 || version == 4 && length >= 64) {
				var fileReference uint64
				var reason uint32
				if version == 2 { record := (*usnRecordV2)(unsafe.Pointer(&buffer[pos])); fileReference, reason = record.FileReference, record.Reason
				} else {
					// V3/V4 file IDs are 128-bit. Keep the low 64 bits only for
					// diagnostics; they are never used as physical offsets.
					fileReference = binary.LittleEndian.Uint64(buffer[pos+8:])
					reason = binary.LittleEndian.Uint32(buffer[pos+40:])
				}
				if reason&usnReasonMask != 0 {
					for _, item := range usnReasonNames { if reason&item.bit != 0 { report.Reasons[item.name]++ } }
					if !seen[fileReference] { seen[fileReference] = true; report.FileReferences = append(report.FileReferences, fileReference) }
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
