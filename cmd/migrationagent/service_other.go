//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"migrationagent-windows/internal/inventory"
)

func serviceStateDirectory() (string, error) {
	return "", errors.New("the service installer requires Windows")
}

func runService(_ context.Context, _ []string, stderr io.Writer, _ inventory.Provider) int {
	fmt.Fprintln(stderr, "[WINDOWS_SERVICE_REQUIRED] Cette commande nécessite Windows.")
	return 2
}
