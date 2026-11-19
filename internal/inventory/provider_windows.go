package inventory

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	inventoryscript "migrationagent-windows/src/inventory"
)

type localProvider struct {
	diagnostics io.Writer
}

func NewLocalProvider(diagnostics io.Writer) Provider {
	return localProvider{diagnostics: diagnostics}
}

func (p localProvider) Collect(ctx context.Context) (Inventory, error) {
	return collect(ctx, p.runPowerShell)
}

func (p localProvider) runPowerShell(ctx context.Context) ([]byte, error) {
	systemDir, err := windowsSystemDirectory()
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe")
	const bootstrap = "[Console]::InputEncoding = [Text.UTF8Encoding]::new($false); & ([ScriptBlock]::Create([Console]::In.ReadToEnd()))"
	cmd := exec.CommandContext(ctx, executable, "-NoLogo", "-NoProfile", "-NonInteractive",
		"-Command", bootstrap)
	cmd.Stdin = strings.NewReader(inventoryscript.Source + "\nexit (Invoke-MigrationInventoryCli)\n")
	cmd.Stderr = p.diagnostics
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) != 0 {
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
