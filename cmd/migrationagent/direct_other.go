//go:build !linux

package main

import "errors"

func openDirectTarget(string, bool) (*localImage, error) {
	return nil, errors.New("direct GPT apply requires Linux")
}
