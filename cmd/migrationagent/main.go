package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"migrationagent-windows/internal/diagnostics"
	"migrationagent-windows/internal/inventory"
)

var agentVersion = "0.0.2"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Fprintln(os.Stdout, agentVersion)
		return
	}
	step := commandName(args)
	start := time.Now()
	logs := agentLogDirectory()
	_ = diagnostics.Write(logs, "agent", step, "OPERATION_STARTED", operationStartedMessage(step), 0)
	if code := run(ctx, args, os.Stdout, os.Stderr, inventory.NewLocalProvider(os.Stderr)); code != 0 {
		failure, message := commandFailure(step)
		if code == 2 {
			failure, message = "OPERATION_INVALID_ARGUMENTS", "Vérifier la syntaxe et les paramètres de la commande."
		}
		fmt.Fprintf(os.Stderr, "migrationagent [%s/%s] %s\n", step, failure, message)
		_ = diagnostics.Write(logs, "agent", step, failure, message, time.Since(start))
		os.Exit(code)
	}
	_ = diagnostics.Write(logs, "agent", step, "OPERATION_COMPLETED", "Opération terminée.", time.Since(start))
}

func operationStartedMessage(step string) string {
	switch step {
	case "etw-identity-watch":
		return "Observation de l’identité disque démarrée."
	case "capture", "capture-system", "snapshot-info":
		return "Capture ou contrôle du cliché démarré."
	case "delta", "gpt-delta", "gpt-delta-offline", "gpt-delta-cbt", "gpt-block-manifest":
		return "Calcul du delta démarré."
	case "send", "receive":
		return "Opération de transfert démarrée."
	case "apply", "gpt-apply", "gpt-apply-direct", "gpt-apply-offline":
		return "Application du delta démarrée."
	case "install-service", "upgrade-service", "remove-service":
		return "Cycle de vie du service démarré."
	default:
		return "Opération démarrée."
	}
}

func commandFailure(step string) (string, string) {
	switch step {
	case "etw-identity-watch":
		return "CBT_IDENTITY_FAILED", "Vérifier le rapport d’identité et les événements de périphérique ; conserver le repli par scan intégral."
	case "etw-qualify":
		return "CBT_COMPARE_FAILED", "Vérifier le rapport du témoin, la carte ETW ou les pertes de collecte."
	case "inventory":
		return "INVENTORY_FAILED", "La collecte a échoué. Vérifier les droits et les services d’inventaire Windows."
	case "serve", "service":
		return "AGENT_SERVICE_FAILED", "Le service de l’agent a échoué. Vérifier sa configuration et son journal."
	case "install-service":
		return "AGENT_SERVICE_INSTALL_FAILED", "Vérifier les droits administrateur, la configuration et l’état du service."
	case "remove-service":
		return "AGENT_SERVICE_REMOVE_FAILED", "Vérifier l’arrêt des opérations et le nettoyage des clichés VSS de l’agent."
	case "capture", "capture-system", "snapshot-info":
		return "CAPTURE_FAILED", "Vérifier le volume source, le cliché VSS et l’espace de travail."
	case "send", "receive":
		return "TRANSFER_FAILED", "Vérifier le réseau, les accès HTTPS et l’espace du récepteur."
	case "gpt-info", "gpt-partition-hash":
		return "DISK_VERIFY_FAILED", "Vérifier le disque, la géométrie GPT et la partition sélectionnée."
	case "delta", "gpt-delta", "gpt-delta-offline", "gpt-delta-cbt", "gpt-block-manifest":
		return "DELTA_FAILED", "Vérifier la capture et l’image de référence du delta."
	case "compare-cbt":
		return "CBT_COMPARE_FAILED", "Vérifier les captures et les plages candidates du suivi des écritures."
	case "apply", "gpt-apply", "gpt-apply-direct", "gpt-apply-offline":
		return "DISK_APPLY_FAILED", "Vérifier le disque cible, le delta et son empreinte."
	default:
		return "OPERATION_FAILED", "Opération en échec. Consulter le diagnostic de la commande."
	}
}

func commandName(args []string) string {
	if len(args) != 0 {
		switch args[0] {
		case "inventory", "serve", "snapshot-info", "capture", "capture-system", "delta", "apply", "compare-cbt", "etw-qualify", "etw-identity-watch", "mft-report-offline", "mft-diff-offline", "usn-checkpoint", "file-extents", "send", "receive",
			"gpt-info", "gpt-extract", "gpt-partition-hash", "gpt-assemble", "gpt-delta", "gpt-delta-offline", "gpt-block-manifest", "gpt-apply",
			"gpt-apply-direct", "gpt-apply-offline", "gpt-delta-cbt", "service", "install-service", "remove-service", "upgrade-service":
			return args[0]
		}
	}
	return "invalid-command"
}

func agentLogDirectory() string {
	if directory := os.Getenv("MIGRATION_AGENT_LOG_DIR"); directory != "" {
		return directory
	}
	if state, err := serviceStateDirectory(); err == nil {
		logs := filepath.Join(state, "Logs")
		if info, err := os.Stat(logs); err == nil && info.IsDir() {
			return logs
		}
	}
	return ""
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, provider inventory.Provider) int {
	if len(args) > 0 {
		switch args[0] {
		case "service", "install-service", "remove-service", "upgrade-service":
			return runService(ctx, args, stderr, provider)
		case "snapshot-info":
			return runSnapshotInfo(ctx, args[1:], stdout, stderr)
		case "capture", "delta", "apply", "compare-cbt", "usn-checkpoint", "file-extents":
			return runCopy(ctx, args, stdout, stderr)
		case "etw-qualify":
			return runETWQualification(ctx, args[1:], stdout, stderr)
		case "etw-identity-watch":
			return runETWIdentityWatch(ctx, args[1:], stdout, stderr)
		case "capture-system":
			return runCaptureSystem(ctx, args[1:], stdout, stderr)
		case "send", "receive":
			return runTransfer(ctx, args, stdout, stderr)
		case "mft-report-offline":
			return runMFTReportOffline(ctx, args[1:], stdout, stderr)
		case "mft-diff-offline":
			return runMFTDiffOffline(ctx, args[1:], stdout, stderr)
		case "gpt-delta-offline":
			return runOfflineDelta(ctx, args[1:], stdout, stderr)
		case "gpt-delta-cbt":
			return runCBTDelta(ctx, args[1:], stdout, stderr)
		case "gpt-block-manifest":
			return runBlockManifest(ctx, args[1:], stdout, stderr)
		case "gpt-apply-offline":
			return runOfflineApply(ctx, args[1:], stdout, stderr)
		case "gpt-info", "gpt-extract", "gpt-partition-hash", "gpt-assemble", "gpt-delta", "gpt-apply", "gpt-apply-direct":
			return runSystemDisk(ctx, args, stdout, stderr)
		}
	}
	if len(args) == 1 && args[0] == "serve" {
		return serve(ctx, stderr, provider)
	}
	if len(args) != 1 || args[0] != "inventory" {
		fmt.Fprintln(stderr, "Usage: migrationagent <inventory|serve|snapshot-info|capture|capture-system|delta|apply|compare-cbt|etw-qualify|mft-report-offline|mft-diff-offline|usn-checkpoint|file-extents|send|receive|gpt-info|gpt-extract|gpt-partition-hash|gpt-assemble|gpt-delta|gpt-delta-offline|gpt-delta-cbt|gpt-block-manifest|gpt-apply|gpt-apply-direct|gpt-apply-offline>")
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
