package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"migrationagent-windows/internal/controller"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	demo := flag.Bool("demo", false, "use simulated stages, bind to loopback")
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP(S) listen address")
	hookFile := flag.String("hooks", "", "path to JSON phase-to-executable configuration")
	agentFile := flag.String("agents", "", "path to approved source inventory endpoints")
	agentOrigin := flag.String("agent-origin", "", "public HTTPS origin for enrolled Windows agents")
	agentTrust := flag.String("agent-trust-cert", os.Getenv("MIGRATION_CONTROLLER_AGENT_TRUST_CERT"), "PEM trust certificate provisioned only to enrolled agents")
	profileKey := flag.String("windows-profile-key", os.Getenv("MIGRATION_CONTROLLER_WINDOWS_PROFILE_KEY_FILE"), "file containing the base64-encoded Windows profile encryption key")
	cert := flag.String("tls-cert", "", "TLS certificate chain")
	key := flag.String("tls-key", "", "TLS private key")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if (*cert == "") != (*key == "") {
		return errors.New("provide both TLS certificate and key")
	}
	if *agentTrust != "" && *agentOrigin == "" {
		return errors.New("agent trust requires an agent HTTPS origin")
	}
	if *demo && (*hookFile != "" || *agentFile != "" || *agentOrigin != "") {
		return errors.New("demo does not use live adapters")
	}
	if *demo {
		host, _, err := net.SplitHostPort(*listen)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			return errors.New("demo requires a numeric loopback address")
		}
	} else if *cert == "" || *hookFile == "" {
		return errors.New("live mode requires TLS and a hook configuration")
	}

	accounts := map[string]controller.Account{}
	if !*demo {
		used := map[string]bool{}
		for _, role := range []string{"observe", "deploy", "replicate", "cutover", "admin"} {
			password := os.Getenv("MIGRATION_CONTROLLER_PASSWORD_" + strings.ToUpper(role))
			if password == "" {
				continue
			}
			if len(password) < 16 || used[password] {
				return errors.New("controller passwords must be at least 16 characters and distinct")
			}
			used[password] = true
			accounts[role] = controller.Account{Password: password, Role: role}
		}
		if len(accounts) == 0 {
			return errors.New("configure controller accounts using MIGRATION_CONTROLLER_PASSWORD_<ROLE>")
		}
	}

	var runner controller.Runner = controller.Simulator{Delay: 650 * time.Millisecond}
	if !*demo {
		hooks, err := readHooks(*hookFile)
		if err != nil {
			return err
		}
		runner = hooks
		if *agentFile != "" {
			var agents map[string]controller.AgentEndpoint
			if err = readConfig(*agentFile, &agents); err != nil {
				return err
			}
			runner = controller.AgentRunner{Fallback: hooks, Sources: agents}
		}
	}
	var store controller.Store = new(controller.MemoryStore)
	dsn := os.Getenv("MIGRATION_CONTROLLER_DATABASE_URL")
	if !*demo || dsn != "" {
		if dsn == "" {
			return errors.New("MIGRATION_CONTROLLER_DATABASE_URL is required")
		}
		dbCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		db, err := controller.OpenPostgres(dbCtx, dsn)
		if err != nil {
			return errors.New("cannot initialize PostgreSQL")
		}
		defer db.Close()
		lock, err := db.Lock(dbCtx)
		if err != nil {
			return errors.New("cannot obtain the PostgreSQL controller lock")
		}
		defer lock.Close()
		if err = db.CheckMode(dbCtx, *demo); err != nil {
			return err
		}
		store = db
	}
	engine := controller.NewEngine(store, runner, *demo)
	if *profileKey != "" {
		key, err := os.ReadFile(*profileKey)
		if err != nil {
			return errors.New("cannot read the Windows profile key file")
		}
		err = engine.SetWindowsProfileKey(key)
		clear(key)
		if err != nil {
			return err
		}
	}
	if *agentOrigin != "" {
		if err := engine.SetAgentOrigin(*agentOrigin); err != nil {
			return err
		}
	}
	if *agentTrust != "" {
		trusted, err := os.ReadFile(*agentTrust)
		if err != nil {
			return errors.New("cannot read the agent trust certificate")
		}
		if err := engine.SetAgentTrustPEM(string(trusted)); err != nil {
			return err
		}
	}
	if err := engine.Recover(ctx); err != nil {
		return errors.New("cannot recover persisted jobs")
	}
	handler := controller.NewHandler(engine, accounts, *demo)
	server := &http.Server{
		Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 16 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	workerCtx, cancelWorker := context.WithCancel(ctx)
	defer cancelWorker()
	done := make(chan struct{})
	go func() { defer close(done); engine.Run(workerCtx) }()
	shutdown := context.AfterFunc(ctx, func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(stopCtx)
	})
	defer shutdown()
	slog.Info("migration controller listening", "address", listener.Addr(), "simulation", *demo)
	if *cert != "" {
		err = server.ServeTLS(listener, *cert, *key)
	} else {
		err = server.Serve(listener)
	}
	cancelWorker()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func readHooks(path string) (controller.Hooks, error) {
	var hooks controller.Hooks
	err := readConfig(path, &hooks)
	return hooks, err
}

func readConfig(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open adapter configuration: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 64<<10))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(value); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid adapter configuration JSON")
	}
	return nil
}
