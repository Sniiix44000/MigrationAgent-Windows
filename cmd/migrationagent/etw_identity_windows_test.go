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
		w.notification(2)
	}
	if w.count != 100 || len(w.events) != 32 || w.events[0].ObservedUTC == "" {
		t.Fatalf("callback history lost or unbounded: count=%d events=%d", w.count, len(w.events))
	}
}
