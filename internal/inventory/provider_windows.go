package inventory

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

//go:embed inventory.ps1
var inventoryScript string

type localProvider struct{}

func NewLocalProvider() Provider {
	return localProvider{}
}

func (localProvider) Collect(ctx context.Context) (Inventory, error) {
	return collect(ctx, runPowerShell)
}

func runPowerShell(ctx context.Context) ([]byte, error) {
	systemDir, err := windowsSystemDirectory()
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe")
	units := utf16.Encode([]rune(inventoryScript))
	script := make([]byte, 2*len(units))
	for index, unit := range units {
		binary.LittleEndian.PutUint16(script[2*index:], unit)
	}

	cmd := exec.CommandContext(ctx, executable, "-NoLogo", "-NoProfile", "-NonInteractive",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(script))
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
	}
	return output, err
}

func windowsSystemDirectory() (string, error) {
	// GetSystemDirectoryW accepts a UTF-16 buffer and returns the character count.
	buffer := make([]uint16, 32768)
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemDirectoryW")
	n, _, err := proc.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if n == 0 || n >= uintptr(len(buffer)) {
		return "", fmt.Errorf("get Windows system directory: %w", err)
	}
	return syscall.UTF16ToString(buffer[:n]), nil
}
