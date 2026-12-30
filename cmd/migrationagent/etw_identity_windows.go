//go:build windows && (amd64 || arm64)

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CM_NOTIFY_FILTER has a 400-byte union (MAX_DEVICE_ID_LEN UTF-16 chars).
// CM_NOTIFY_FILTER_TYPE_DEVICEHANDLE = 1. Its handle is at union offset 16.
type etwCMNotifyFilter struct {
	Size, Flags, Type, Reserved uint32
	Target                      uintptr
	Padding                     [392]byte
}

type etwNativeIdentityMonitor struct {
	handle     windows.Handle
	notify     uintptr
	callback   uintptr
	unregister *windows.LazyProc
	initial    etwDeviceIdentity
	mu         sync.Mutex
	count      uint64
	events     []etwIdentityNotification
}

func (w *etwNativeIdentityMonitor) Initial() etwDeviceIdentity { return w.initial }

func (w *etwNativeIdentityMonitor) notification(action uint32, data unsafe.Pointer, size uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.count++
	if len(w.events) < 32 {
		event := etwIdentityNotification{Action: action, ObservedUTC: time.Now().UTC().Format(time.RFC3339Nano)}
		// CM_NOTIFY_EVENT_DATA starts with FilterType and Reserved, followed
		// by the union. Only read the GUID for a device-handle custom event.
		if action == 6 && data != nil && size >= 24 {
			b := unsafe.Slice((*byte)(data), 24)
			if binary.LittleEndian.Uint32(b[:4]) == 1 {
				guid := windows.GUID{Data1: binary.LittleEndian.Uint32(b[8:]), Data2: binary.LittleEndian.Uint16(b[12:]), Data3: binary.LittleEndian.Uint16(b[14:])}
				copy(guid.Data4[:], b[16:24])
				event.EventGUID = guid.String()
			}
		}
		w.events = append(w.events, event)
	}
}

func startETWIdentityMonitor(number uint32) (etwIdentityMonitor, error) {
	name, err := windows.UTF16PtrFromString(fmt.Sprintf(`\\.\PhysicalDrive%d`, number))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("open physical identity handle: %w", err)
	}
	// Initialize storage queries before subscribing. Windows may emit a volume
	// mount notification during the initial query. Keep this same handle open
	// and recheck identity after registration before starting observation.
	preRegistered, err := queryETWHandleIdentity(handle)
	if err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	dll := windows.NewLazySystemDLL("cfgmgr32.dll")
	register, unregister := dll.NewProc("CM_Register_Notification"), dll.NewProc("CM_Unregister_Notification")
	if err := register.Find(); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	if err := unregister.Find(); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	w := &etwNativeIdentityMonitor{handle: handle, unregister: unregister}
	w.callback = windows.NewCallback(func(notify, context uintptr, action uint32, data unsafe.Pointer, size uint32) uintptr {
		w.notification(action, data, size)
		return 0
	})
	filter := etwCMNotifyFilter{Size: uint32(unsafe.Sizeof(etwCMNotifyFilter{})), Type: 1, Target: uintptr(handle)}
	status, _, _ := register.Call(uintptr(unsafe.Pointer(&filter)), 0, w.callback, uintptr(unsafe.Pointer(&w.notify)))
	runtime.KeepAlive(&filter)
	if status != 0 {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("CM_Register_Notification CONFIGRET 0x%x", status)
	}
	w.initial, err = queryETWHandleIdentity(handle)
	if err == nil && w.initial != preRegistered {
		err = errors.New("physical disk identity changed during observer registration")
	}
	if err != nil {
		_, _, _, _, closeErr := w.Close()
		return nil, errors.Join(err, closeErr)
	}
	return w, nil
}

func queryETWHandleIdentity(handle windows.Handle) (etwDeviceIdentity, error) {
	var result etwDeviceIdentity
	var number [12]byte
	var returned uint32
	if err := windows.DeviceIoControl(handle, 0x2d1080, nil, 0, &number[0], uint32(len(number)), &returned, nil); err != nil {
		return result, fmt.Errorf("query physical device number: %w", err)
	}
	if returned < 12 {
		return result, errors.New("short physical device number response")
	}
	result.DeviceType = binary.LittleEndian.Uint32(number[:])
	result.DiskNumber = binary.LittleEndian.Uint32(number[4:])
	var length [8]byte
	if err := windows.DeviceIoControl(handle, 0x7405c, nil, 0, &length[0], uint32(len(length)), &returned, nil); err != nil {
		return result, err
	}
	if returned < 8 {
		return result, errors.New("short physical disk length response")
	}
	result.DiskSize = int64(binary.LittleEndian.Uint64(length[:]))
	layout := make([]byte, 64<<10)
	if err := windows.DeviceIoControl(handle, 0x70050, nil, 0, &layout[0], uint32(len(layout)), &returned, nil); err != nil {
		return result, fmt.Errorf("query physical GPT identity: %w", err)
	}
	if returned < 48 || binary.LittleEndian.Uint32(layout[:]) != 1 {
		return result, errors.New("physical identity observer requires a GPT disk")
	}
	guid := windows.GUID{Data1: binary.LittleEndian.Uint32(layout[8:]), Data2: binary.LittleEndian.Uint16(layout[12:]), Data3: binary.LittleEndian.Uint16(layout[14:])}
	copy(guid.Data4[:], layout[16:24])
	result.DiskGUID = guid.String()
	return result, nil
}

func (w *etwNativeIdentityMonitor) Close() (etwDeviceIdentity, uint64, []etwIdentityNotification, bool, error) {
	final, queryErr := queryETWHandleIdentity(w.handle)
	// Unregister waits for in-flight callbacks. Never hold the callback mutex
	// across this call, and never unregister from inside a notification callback.
	status, _, _ := w.unregister.Call(w.notify)
	runtime.KeepAlive(w)
	var unregisterErr error
	if status != 0 {
		unregisterErr = fmt.Errorf("CM_Unregister_Notification CONFIGRET 0x%x", status)
	}
	closeErr := windows.CloseHandle(w.handle)
	w.mu.Lock()
	defer w.mu.Unlock()
	return final, w.count, append([]etwIdentityNotification(nil), w.events...), status == 0, errors.Join(queryErr, unregisterErr, closeErr)
}
