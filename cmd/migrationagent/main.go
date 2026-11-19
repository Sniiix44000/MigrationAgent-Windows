package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"migrationagent-windows/internal/inventory"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, inventory.NewLocalProvider()); code != 0 {
		os.Exit(code)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, provider inventory.Provider) int {
	if len(args) != 1 || args[0] != "inventory" {
		fmt.Fprintln(stderr, "Usage: migrationagent inventory")
		return 2
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	result, err := provider.Collect(ctx)
	if err == nil {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(result)
	}
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}
