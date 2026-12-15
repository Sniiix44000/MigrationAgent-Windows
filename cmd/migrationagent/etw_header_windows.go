//go:build windows && (amd64 || arm64)

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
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
	Context                        unsafe.Pointer
}

type etwBufferReadState struct{ count atomic.Uint32 }

// ProcessTrace can return success after silently stopping at a damaged buffer.
// Count delivered buffers instead of assuming successful processing reached EOF.
var etwBufferCallback = windows.NewCallback(func(log *etwNativeLogfile) uintptr {
	state := (*etwBufferReadState)(log.Context)
	if state != nil {
		state.count.Add(1)
	}
	return 1
})
var etwEventCallback = windows.NewCallback(func(_ uintptr) uintptr { return 0 })

func readETWTraceMetadata(path string) (result etwTraceMetadata, retErr error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return etwTraceMetadata{}, err
	}
	name, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return etwTraceMetadata{}, err
	}
	dll := windows.NewLazySystemDLL("advapi32.dll")
	open, closeTrace, processTrace := dll.NewProc("OpenTraceW"), dll.NewProc("CloseTrace"), dll.NewProc("ProcessTrace")
	if err := open.Find(); err != nil {
		return etwTraceMetadata{}, err
	}
	if err := closeTrace.Find(); err != nil {
		return etwTraceMetadata{}, err
	}
	if err := processTrace.Find(); err != nil {
		return etwTraceMetadata{}, err
	}
	state := &etwBufferReadState{}
	var pin runtime.Pinner
	pin.Pin(state)
	defer pin.Unpin()
	logfile := etwNativeLogfile{LogFileName: name, BufferCallback: etwBufferCallback, EventCallback: etwEventCallback, Context: unsafe.Pointer(state)}
	handle, _, callErr := open.Call(uintptr(unsafe.Pointer(&logfile)))
	runtime.KeepAlive(name)
	if handle == ^uintptr(0) {
		return etwTraceMetadata{}, fmt.Errorf("OpenTraceW: %w", callErr)
	}
	defer func() {
		status, _, _ := closeTrace.Call(handle)
		runtime.KeepAlive(&logfile)
		runtime.KeepAlive(state)
		if status != 0 && retErr == nil {
			result = etwTraceMetadata{}
			retErr = fmt.Errorf("CloseTrace: %w", windows.Errno(status))
		}
	}()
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
	status, _, _ := processTrace.Call(uintptr(unsafe.Pointer(&handle)), 1, 0, 0)
	runtime.KeepAlive(state)
	if status != 0 {
		return etwTraceMetadata{}, fmt.Errorf("ProcessTrace: %w", windows.Errno(status))
	}
	if count := state.count.Load(); count != h.BuffersWritten {
		return etwTraceMetadata{}, fmt.Errorf("ETL processing delivered %d of %d recorded buffers; trace may be incomplete", count, h.BuffersWritten)
	}
	filetimeUTC := func(ticks int64) string {
		return time.Unix(ticks/10000000-11644473600, (ticks%10000000)*100).UTC().Format(time.RFC3339Nano)
	}
	result = etwTraceMetadata{
		Source:   "OpenTraceW/TRACE_LOGFILE_HEADER",
		StartUTC: filetimeUTC(h.StartTime), EndUTC: filetimeUTC(h.EndTime),
		EventsLost: uint64(h.EventsLost), BuffersLost: uint64(h.BuffersLost),
		BuffersWritten: h.BuffersWritten, LogFileMode: h.LogFileMode,
		BufferSize: h.BufferSize, FileSize: info.Size(),
	}
	return result, validateETWTraceMetadata(result)
}
