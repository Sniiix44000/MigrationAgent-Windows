//go:build windows && (amd64 || arm64)

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// These are the Windows SDK's 64-bit TRACE_LOGFILE_HEADER and
// EVENT_TRACE_LOGFILEW layouts. CurrentEvent is an unused EVENT_TRACE (88 bytes).
// We never dereference the header's LoggerName or LogFileName pointers.
type etwNativeLogHeader struct {
	BufferSize, Version, ProviderVersion, NumberOfProcessors      uint32
	EndTime                                                       int64
	TimerResolution, MaximumFileSize, LogFileMode, BuffersWritten uint32
	StartBuffers, PointerSize, EventsLost, CPUSpeedInMHz          uint32
	LoggerName, LogFileName                                       uintptr
	TimeZone                                                      windows.Timezoneinformation
	BootTime, PerfFreq, StartTime                                 int64
	ReservedFlags, BuffersLost                                    uint32
}

type etwNativeLogfile struct {
	LogFileName, LoggerName        *uint16
	CurrentTime                    int64
	BuffersRead, ProcessTraceMode  uint32
	CurrentEvent                   [88]byte
	Header                         etwNativeLogHeader
	BufferCallback                 uintptr
	BufferSize, Filled, EventsLost uint32
	EventCallback                  uintptr
	IsKernelTrace                  uint32
	Context                        uintptr
}

func readETWTraceMetadata(path string) (etwTraceMetadata, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return etwTraceMetadata{}, err
	}
	name, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return etwTraceMetadata{}, err
	}
	dll := windows.NewLazySystemDLL("advapi32.dll")
	open, closeTrace := dll.NewProc("OpenTraceW"), dll.NewProc("CloseTrace")
	if err := open.Find(); err != nil {
		return etwTraceMetadata{}, err
	}
	if err := closeTrace.Find(); err != nil {
		return etwTraceMetadata{}, err
	}
	logfile := etwNativeLogfile{LogFileName: name}
	handle, _, callErr := open.Call(uintptr(unsafe.Pointer(&logfile)))
	runtime.KeepAlive(name)
	if handle == ^uintptr(0) {
		return etwTraceMetadata{}, fmt.Errorf("OpenTraceW: %w", callErr)
	}
	status, _, _ := closeTrace.Call(handle)
	runtime.KeepAlive(&logfile)
	if status != 0 {
		return etwTraceMetadata{}, fmt.Errorf("CloseTrace: %w", windows.Errno(status))
	}
	h := logfile.Header
	// EndTime == 0 denotes an active or improperly finalized trace. Never
	// interpret such a header's default zeros as evidence of no lost events.
	if h.StartTime <= 0 || h.EndTime <= h.StartTime {
		return etwTraceMetadata{}, errors.New("ETL session is not finalized")
	}
	info, err := os.Stat(abs)
	if err != nil {
		return etwTraceMetadata{}, err
	}
	if err := validateETWTraceFileSize(h.BufferSize, h.BuffersWritten, h.LogFileMode, info.Size()); err != nil {
		return etwTraceMetadata{}, err
	}
	filetimeUTC := func(ticks int64) string {
		return time.Unix(ticks/10000000-11644473600, (ticks%10000000)*100).UTC().Format(time.RFC3339Nano)
	}
	result := etwTraceMetadata{
		Source:   "OpenTraceW/TRACE_LOGFILE_HEADER",
		StartUTC: filetimeUTC(h.StartTime), EndUTC: filetimeUTC(h.EndTime),
		EventsLost: uint64(h.EventsLost), BuffersLost: uint64(h.BuffersLost),
		BuffersWritten: h.BuffersWritten, LogFileMode: h.LogFileMode,
		BufferSize: h.BufferSize, FileSize: info.Size(),
	}
	return result, validateETWTraceMetadata(result)
}
