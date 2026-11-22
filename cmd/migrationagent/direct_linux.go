package main

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

func openDirectTarget(path string, readOnly bool) (*localImage, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&(os.ModeDevice|os.ModeCharDevice) != os.ModeDevice {
		return nil, fmt.Errorf("%s is not a Linux block device", path)
	}
	mode := os.O_RDWR
	if readOnly {
		mode = os.O_RDONLY
	}
	file, err := os.OpenFile(path, mode|syscall.O_EXCL, 0)
	if err != nil {
		return nil, fmt.Errorf("open offline target exclusively: %w", err)
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !os.SameFile(info, opened) {
		file.Close()
		return nil, fmt.Errorf("target device changed while opening %s", path)
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil || size <= 0 {
		file.Close()
		return nil, fmt.Errorf("cannot determine target size for %s (size %d, error %v)", path, size, err)
	}
	return &localImage{File: file, size: size}, nil
}
