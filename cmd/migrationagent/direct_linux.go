package main

import (
	"fmt"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func openOfflineSource(path string, sector uint32) (*localImage, error) {
	source, err := openBlockDevice(path, true, "source")
	if err != nil {
		return nil, err
	}
	readOnly, err := unix.IoctlGetInt(int(source.Fd()), unix.BLKROGET)
	if err != nil || readOnly != 1 {
		source.Close()
		if err != nil {
			return nil, fmt.Errorf("query source read-only state: %w", err)
		}
		return nil, fmt.Errorf("source device %s must be marked read-only", path)
	}
	actualSector, err := unix.IoctlGetInt(int(source.Fd()), unix.BLKSSZGET)
	if err != nil || actualSector != int(sector) {
		source.Close()
		if err != nil {
			return nil, fmt.Errorf("query source logical sector size: %w", err)
		}
		return nil, fmt.Errorf("source logical sector size is %d, expected %d", actualSector, sector)
	}
	return source, nil
}

func openDirectTarget(path string, readOnly bool) (*localImage, error) {
	return openBlockDevice(path, readOnly, "target")
}

func openBlockDevice(path string, readOnly bool, role string) (*localImage, error) {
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
		return nil, fmt.Errorf("open offline %s exclusively: %w", role, err)
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !os.SameFile(info, opened) {
		file.Close()
		return nil, fmt.Errorf("%s device changed while opening %s", role, path)
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil || size <= 0 {
		file.Close()
		return nil, fmt.Errorf("cannot determine target size for %s (size %d, error %v)", path, size, err)
	}
	return &localImage{File: file, size: size}, nil
}
