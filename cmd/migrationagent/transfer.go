package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"migrationagent-windows/internal/transport"
)

func runTransfer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	var operation func(string) error
	var valid func() bool
	switch args[0] {
	case "send":
		endpoint := flags.String("endpoint", "", "receiver HTTPS origin")
		source := flags.String("file", "", "RAW image or delta file")
		ca := flags.String("ca", "", "optional additional TLS CA certificate (PEM)")
		valid = func() bool { return *endpoint != "" && *source != "" }
		operation = func(token string) error {
			return sendArtifact(ctx, stdout, *endpoint, *source, *ca, token)
		}
	case "receive":
		address := flags.String("listen", "127.0.0.1:9443", "HTTPS bind address")
		dir := flags.String("dir", "", "existing directory dedicated to artifacts")
		cert := flags.String("tls-cert", "", "TLS certificate chain (PEM)")
		key := flags.String("tls-key", "", "TLS private key (PEM)")
		limit := flags.Int64("max-bytes", 1<<40, "maximum size of one artifact in bytes")
		valid = func() bool { return *dir != "" && *cert != "" && *key != "" && *limit > 0 && *address != "" }
		operation = func(token string) error {
			return receiveArtifacts(ctx, stderr, *address, *dir, *cert, *key, token, *limit)
		}
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || !valid() {
		flags.Usage()
		return 2
	}
	token := strings.TrimSpace(os.Getenv("MIGRATION_AGENT_TRANSFER_TOKEN"))
	if token == "" {
		fmt.Fprintln(stderr, "migrationagent: MIGRATION_AGENT_TRANSFER_TOKEN is required")
		return 2
	}
	if err := operation(token); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func sendArtifact(ctx context.Context, stdout io.Writer, endpoint, source, ca, token string) error {
	image, err := openImage(source)
	if err != nil {
		return err
	}
	defer image.Close()

	settings := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		cert, err := os.ReadFile(ca)
		if err != nil {
			return err
		}
		settings.RootCAs, err = x509.SystemCertPool()
		if err != nil {
			return err
		}
		if !settings.RootCAs.AppendCertsFromPEM(cert) {
			return errors.New("CA file contains no PEM certificate")
		}
	}
	transportConfig := http.DefaultTransport.(*http.Transport).Clone()
	transportConfig.TLSClientConfig = settings
	defer transportConfig.CloseIdleConnections()
	result, err := transport.Send(ctx, &http.Client{Transport: transportConfig}, endpoint, token, image, image.Size())
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func receiveArtifacts(ctx context.Context, stderr io.Writer, address, directory, cert, key, token string, limit int64) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{
		Handler:           transport.NewReceiver(root, token, limit),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	})

	fmt.Fprintln(stderr, "migrationagent: HTTPS receiver listening on", listener.Addr())
	err = server.ServeTLS(listener, cert, key)
	if !stop() {
		<-stopped
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
