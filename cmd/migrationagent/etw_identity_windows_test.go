//go:build windows && (amd64 || arm64)

package main

import (
	"testing"
	"unsafe"
)

func TestETWIdentityNotificationABIAndBoundedEvents(t *testing.T) {
	if unsafe.Sizeof(etwCMNotifyFilter{}) != 416 || unsafe.Offsetof(etwCMNotifyFilter{}.Target) != 16 {
		t.Fatal("invalid CM_NOTIFY_FILTER ABI")
	}
	w := &etwNativeIdentityMonitor{}
	for i := 0; i < 100; i++ {
		w.notification(2, nil, 0)
	}
	if w.count != 100 || len(w.events) != 32 || w.events[0].ObservedUTC == "" {
		t.Fatalf("callback history lost or unbounded: count=%d events=%d", w.count, len(w.events))
	}
}

func TestETWCustomNotificationGUID(t *testing.T) {
	var data [24]byte
	data[0] = 1
	data[8] = 0x12
	w := &etwNativeIdentityMonitor{}
	w.notification(6, unsafe.Pointer(&data[0]), uint32(len(data)))
	if w.events[0].EventGUID != "{00000012-0000-0000-0000-000000000000}" {
		t.Fatalf("unexpected GUID %q", w.events[0].EventGUID)
	}
	w.notification(6, unsafe.Pointer(&data[0]), 8)
	if w.events[1].EventGUID != "" {
		t.Fatal("short event data must not be read")
	}
}
