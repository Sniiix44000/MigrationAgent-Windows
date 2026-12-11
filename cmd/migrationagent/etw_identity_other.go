//go:build !windows || (!amd64 && !arm64)

package main

import "errors"

func startETWIdentityMonitor(number uint32) (etwIdentityMonitor, error) {
	return nil, errors.New("disk identity observation requires 64-bit Windows")
}
