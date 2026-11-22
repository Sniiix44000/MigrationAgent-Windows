package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"migrationagent-windows/internal/inventory"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, inventory.NewLocalProvider(os.Stderr)); code != 0 {
		os.Exit(code)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, provider inventory.Provider) int {
	if len(args) > 0 {
		switch args[0] {
		case "snapshot-info":
			return runSnapshotInfo(ctx, args[1:], stdout, stderr)
		case "capture", "delta", "apply":
			return runCopy(ctx, args, stdout, stderr)
		case "send", "receive":
			return runTransfer(ctx, args, stdout, stderr)
		case "gpt-info", "gpt-extract", "gpt-partition-hash", "gpt-assemble", "gpt-delta", "gpt-apply", "gpt-apply-direct":
			return runSystemDisk(ctx, args, stdout, stderr)
		}
	}
	if len(args) == 1 && args[0] == "serve" {
		return serve(ctx, stderr, provider)
	}
	if len(args) != 1 || args[0] != "inventory" {
		fmt.Fprintln(stderr, "Usage: migrationagent <inventory|serve|snapshot-info|capture|delta|apply|send|receive|gpt-info|gpt-extract|gpt-partition-hash|gpt-assemble|gpt-delta|gpt-apply|gpt-apply-direct>")
		return 2
	}

	ctx, cancel := context.WithTimeout(ctx, inventory.CollectionTimeout)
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
