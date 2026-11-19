package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"migrationagent-windows/internal/api"
	"migrationagent-windows/internal/inventory"
)

func serve(ctx context.Context, stderr io.Writer, provider inventory.Provider) int {
	token := strings.TrimSpace(os.Getenv("MIGRATION_AGENT_API_TOKEN"))
	if token == "" {
		fmt.Fprintln(stderr, "migrationagent: MIGRATION_AGENT_API_TOKEN is required")
		return 2
	}

	const address = "127.0.0.1:8765"
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}

	server := &http.Server{
		Handler:           api.NewHandler(provider, token),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      inventory.CollectionTimeout + 5*time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() {
		_ = server.Close()
	})
	defer stop()

	fmt.Fprintln(stderr, "migrationagent: inventory API listening on", address)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}
