//go:build !linux

package main

import "errors"

func openOfflineSource(string, uint32) (*localImage, error) {
	return nil, errors.New("offline source block devices require Linux")
}

func openDirectTarget(string, bool) (*localImage, error) {
	return nil, errors.New("direct GPT apply requires Linux")
}
