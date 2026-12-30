package controller

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"migrationagent-windows/internal/enrollment"
	"migrationagent-windows/internal/inventory"
)

type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type Operation struct {
	Migration   Migration                 `json:"migration"`
	JobID       string                    `json:"jobId"`
	Kind        string                    `json:"kind"`
	Phase       string                    `json:"phase"`
	Metrics     Metrics                   `json:"metrics"`
	Credentials *Credentials              `json:"credentials,omitempty"`
	Enrollment  *enrollment.Configuration `json:"enrollment,omitempty"`
}

type Runner interface {
	Ready(string) bool
	Run(context.Context, Operation) (Metrics, error)
}

type Hooks map[string]string

type hookFailure string

var hookFailures = map[hookFailure]string{
	"target_not_stopped":       "la VM cible doit être arrêtée avant cette étape",
	"disk_binding":             "le disque Proxmox ne correspond plus à la cible configurée",
	"source_disk_size_missing": "la taille du disque source est inconnue. Lancez un inventaire Windows avant la précopie",
	"disk_size_mismatch":       "la capacité du disque cible diffère de celle du disque source. Vérifiez la taille exacte en octets",
	"disk_unprepared":          "la GPT ou la partition système du disque cible est invalide, ou la capacité diffère de l’inventaire source. Vérifiez le disque préparé et la version de l’agent Linux",
	"target_binding":           "la cible de l’adaptateur ne correspond pas à la connexion, au nœud, au VMID ou au disque de la migration. Vérifiez la clé de cible et la configuration de l’adaptateur",
	"disk_unconfirmed":         "l’adaptateur n’a pas confirmé le disque système enregistré. Vérifiez sa configuration et sa version",
	"network_isolation":        "la configuration de la VM ne garantit pas son isolement",
	"target_agent":             "l’agent d’écriture sur Proxmox est absent ou inexécutable",
	"target_staging":           "le répertoire de préparation Proxmox est indisponible",
	"whole_disk_hash":          "le SHA-256 du disque entier ne correspond pas à l’empreinte attendue",
	"final_hash":               "le SHA-256 de la partition finale ne correspond pas à l’empreinte attendue",
	"rehearsal_seed":           "restaurer le disque de départ de la VM de répétition",
	"rehearsal_empty":          "la dernière précopie ne contient aucun secteur modifié à rejouer",
	"source_connection":        "la connexion au service de capture Windows a échoué",
	"source_capture":           "la capture Windows a échoué, vérifier le volume et sa référence",
	"source_transfer":          "le transfert depuis Windows a échoué",
	"transfer_staging":         "le récepteur n’a pas fourni les fichiers de la génération attendue",
	"installer_integrity":      "l’empreinte de l’installateur ne correspond pas à la version approuvée",
	"deployment_source":        "aucun accès de déploiement n’est configuré pour cette source. Utiliser l’installation locale.",
	"deployment_smb":           "l’accès SMB à ADMIN$ a échoué. Vérifier l’adresse et le compte, ou installer localement.",
	"deployment_copy":          "la copie ou le nettoyage du paquet sur ADMIN$ a échoué",
	"deployment_launcher":      "le site ne dispose pas d’un lancement autorisé. Installer l’agent localement.",
	"deployment_policy":        "la politique Windows a bloqué le lancement de l’installateur",
	"deployment_install":       "l’installateur a échoué. Vérifier son journal et le service MigrationAgent.",
	"enrollment_timeout":       "aucun inventaire authentifié reçu. Vérifier le service Windows et son accès HTTPS au contrôleur.",
}

func (failure hookFailure) Error() string { return hookFailures[failure] }

func (h Hooks) Ready(phase string) bool {
	path := h[phase]
	if !filepath.IsAbs(path) || filepath.Ext(path) == ".bat" || filepath.Ext(path) == ".cmd" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (h Hooks) Run(ctx context.Context, op Operation) (Metrics, error) {
	for _, summary := range []**InventorySummary{&op.Migration.Inventory, &op.Metrics.Inventory} {
		if *summary != nil {
			copy := **summary
			copy.Details = nil
			*summary = &copy
		}
	}
	data, err := json.Marshal(op)
	if err != nil {
		return Metrics{}, err
	}
	cmd := exec.CommandContext(ctx, h[op.Phase])
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdin = bytes.NewReader(data)
	// Hooks have their own explicit configuration. Never inherit controller credentials.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "TMPDIR=" + os.TempDir()}
	var output boundedOutput
	cmd.Stdout = &output
	if err = cmd.Run(); err != nil {
		var report struct {
			Code hookFailure `json:"errorCode"`
		}
		if json.Unmarshal(output.Bytes(), &report) == nil && hookFailures[report.Code] != "" {
			return Metrics{}, report.Code
		}
		return Metrics{}, errors.New("adaptateur en échec ou interrompu")
	}
	return readHookMetrics(op, output.Bytes())
}

func readHookMetrics(op Operation, output []byte) (Metrics, error) {
	var result struct {
		Metrics
		VerifiedTargetDisk proxmoxDisk `json:"verifiedTargetDisk"`
	}
	if len(output) != 0 && json.Unmarshal(output, &result) != nil {
		return Metrics{}, errors.New("métriques invalides")
	}
	if target := op.Migration.ProxmoxTarget; target != nil && target.Disk != (proxmoxDisk{}) &&
		(op.Phase == "preflight" || op.Phase == "check_cutover") && result.VerifiedTargetDisk != target.Disk {
		return Metrics{}, hookFailure("disk_unconfirmed")
	}
	return result.Metrics, nil
}

type boundedOutput struct{ bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 4096 {
		return 0, errors.New("output limit")
	}
	return b.Buffer.Write(p)
}

type Simulator struct{ Delay time.Duration }

func (Simulator) Ready(string) bool { return true }
func (s Simulator) Run(ctx context.Context, op Operation) (Metrics, error) {
	timer := time.NewTimer(s.Delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return Metrics{}, ctx.Err()
	case <-timer.C:
	}
	switch op.Phase {
	case "inventory":
		summary := summarizeInventory(inventory.Inventory{
			Host: inventory.Host{WindowsCaption: "Windows Server 2025", WindowsVersion: "10.0.26100",
				WindowsBuild: "26100", Architecture: "x64", MachineType: "virtual", Model: "VM de démonstration"},
			Disks: []inventory.Disk{{FriendlyName: "Disque système", Size: 80 << 30, PartitionStyle: 2,
				BusType: 1, LogicalSectorSize: 512, PhysicalSectorSize: 4096, IsBoot: true, IsSystem: true}},
			Partitions: []inventory.Partition{
				{Number: 1, Offset: 1 << 20, Size: 100 << 20, IsEFI: true, IsSystem: true},
				{Number: 2, Offset: 101 << 20, Size: 16 << 20, GPTType: "{E3C9E316-0B5C-4DB8-817D-F92DF00215AE}"},
				{Number: 3, Offset: 117 << 20, Size: 79 << 30, IsBoot: true, AccessPaths: []string{"C:\\"}, VolumeIDs: []string{"demo-c"}},
			},
			Volumes: []inventory.Volume{{ObjectID: "demo-c", DriveLetter: "C", FileSystem: "NTFS",
				Label: "Windows", Size: 79 << 30, SizeRemaining: 42 << 30}},
			NetworkAdapters: []inventory.NetworkAdapter{{InterfaceIndex: 1, Description: "Ethernet de démonstration",
				InterfaceGUID: "{c498bc6e-233f-4718-9985-2ab23fe52b92}", ConnectionName: "Ethernet",
				PNPDeviceID: "ROOT\\NET\\0000", MACAddress: "02:00:00:00:00:20",
				IPEnabled: true, Addresses: []string{"192.0.2.20"}, Subnets: []string{"255.255.255.0"},
				Gateways: []string{"192.0.2.1"}, DNSServers: []string{"192.0.2.53"}}},
		}, time.Now().UTC())
		return Metrics{Inventory: &summary}, nil
	case "check_cutover":
		return Metrics{EstimatedDowntimeMillis: 3000}, nil
	case "capture", "capture_final", "rehearse_delta":
		return Metrics{BytesRead: 80 << 30, BytesChanged: 64 << 20}, nil
	case "transfer", "transfer_final":
		return Metrics{BytesSent: 32 << 20}, nil
	case "verify", "verify_final":
		return Metrics{SHA256: strings.Repeat("a", 64)}, nil
	}
	return Metrics{}, nil
}

type Engine struct {
	profileCipher cipher.AEAD
	store         Store
	runner        Runner
	simulation    bool
	agentOrigin   string
	agentTrustPEM string
	secrets       sync.Map
	wake          chan struct{}
	runStartedAt  time.Time
}

func NewEngine(store Store, runner Runner, simulation bool) *Engine {
	return &Engine{store: store, runner: runner, simulation: simulation, wake: make(chan struct{}, 1)}
}

func (e *Engine) SetAgentOrigin(origin string) error {
	normalized, err := enrollment.HTTPSOrigin(origin)
	if err == nil {
		e.agentOrigin = normalized
	}
	return err
}

func (e *Engine) SetAgentTrustPEM(trustPEM string) error {
	if _, err := enrollment.TrustPool(trustPEM); err != nil {
		return err
	}
	e.agentTrustPEM = trustPEM
	return nil
}

func (e *Engine) Recover(ctx context.Context) error {
	return e.store.Update(ctx, func(s *state) error {
		for _, j := range s.Jobs {
			if j.State == "running" {
				j.requireReconciliation(time.Now().UTC(), "CONTROLLER_INTERRUPTED", "le contrôleur a été interrompu. Vérifier l’état externe avant de reprendre")
			}
		}
		return nil
	})
}

func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) Run(ctx context.Context) {
	e.runStartedAt = time.Now().UTC()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		worked, err := e.work(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("controller worker transaction failed")
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-e.wake:
		}
	}
}

func (e *Engine) work(ctx context.Context) (bool, error) {
	var op Operation
	var missingCredentials bool
	err := e.store.Update(ctx, func(s *state) error {
		now := time.Now().UTC()
		e.runDueGroupSchedules(s, now)
		refreshGroupScheduleStates(s, now)
		for _, m := range s.Migrations {
			if m.NextCopyAt == nil || m.NextCopyAt.After(now) || permitted(m, "precopy") != nil || e.ready("precopy") != nil {
				continue
			}
			key := m.NextCopyAt.Format(time.RFC3339Nano)
			next := now.Add(time.Duration(m.IntervalMinutes) * time.Minute)
			m.NextCopyAt = &next
			e.start(s, m, "precopy", key, "scheduler", now)
		}
		var selected *Job
		for _, j := range s.Jobs {
			if j.State == "queued" && (selected == nil || j.StartedAt.Before(selected.StartedAt) || (j.StartedAt.Equal(selected.StartedAt) && j.ID < selected.ID)) {
				selected = j
			}
		}
		if selected == nil {
			return nil
		}
		j := selected
		m := s.Migrations[j.MigrationID]
		phase := workflows[j.Kind][j.Step].Key
		if e.needsWindowsCredentials(j.Kind, phase) {
			if j.WindowsProfileID != "" {
				credentials, profileErr := e.profileCredentials(s, j.WindowsProfileID)
				if profileErr != nil {
					missingCredentials = true
					j.requireReconciliation(now, "WINDOWS_PROFILE_UNAVAILABLE", profileErr.Error())
					return nil
				}
				op.Credentials = credentials
			} else if value, ok := e.secrets.Load(j.ID); ok {
				op.Credentials = value.(*Credentials)
			} else {
				missingCredentials = true
				j.requireReconciliation(now, "WINDOWS_CREDENTIALS_REQUIRED", "ressaisir le compte Windows pour reprendre cette étape")
				return nil
			}
			if phase == "install_agent" && e.agentOrigin != "" {
				config, issueErr := e.issueEnrollment(s, m, now)
				if issueErr != nil {
					missingCredentials = true
					j.fail(m, now, "AGENT_ALREADY_ENROLLED", issueErr.Error())
					e.secrets.Delete(j.ID)
					return nil
				}
				op.Enrollment = config
			}
		}
		j.State = "running"
		j.record(now, "controller", phase, "started")
		op.Migration, op.JobID, op.Kind, op.Phase = *m, j.ID, j.Kind, phase
		op.Metrics = j.Metrics
		return nil
	})
	if err != nil || op.JobID == "" {
		return missingCredentials, err
	}
	started := time.Now()
	attributes := []any{"job", op.JobID, "kind", op.Kind, "phase", op.Phase}
	slog.Info("migration phase started", attributes...)
	phaseCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	var metrics Metrics
	var runErr error
	if runErr = e.checkLinkedTarget(phaseCtx, op); runErr != nil {
		// Stop before invoking the site adapter when the selected target cannot be verified.
	} else if op.Phase == "verify_enrollment" && e.agentOrigin != "" {
		metrics, runErr = e.waitForEnrollment(phaseCtx, op.Migration.ID)
	} else if op.Phase == "inventory" && e.agentOrigin != "" && op.Migration.AgentReady && op.Migration.Inventory != nil {
		metrics.Inventory = op.Migration.Inventory
	} else {
		metrics, runErr = e.runner.Run(phaseCtx, op)
	}
	logCode := "PHASE_COMPLETED"
	var reason string
	if runErr != nil {
		logCode, reason = phaseFailure(runErr)
	} else if op.Phase != "verify_enrollment" || e.agentOrigin == "" {
		if err := checkMetrics(op.Phase, metrics); err != nil {
			logCode, reason = "PHASE_METRICS_INVALID", err.Error()+". Vérifier la réponse de l’adaptateur"
		}
	}
	if errors.Is(phaseCtx.Err(), context.DeadlineExceeded) {
		logCode, reason = "PHASE_TIMEOUT", "le délai de l’étape est dépassé. Vérifier l’adaptateur et l’état de la cible"
	}
	cancel()
	if ctx.Err() != nil {
		logCode = "CONTROLLER_INTERRUPTED"
	} else if reason == "" && op.Phase == "check_cutover" && metrics.EstimatedDowntimeMillis > int64(op.Migration.BudgetSeconds)*1000 {
		logCode, reason = "CUTOVER_BUDGET_EXCEEDED", "l’estimation du dernier cycle dépasse le budget de coupure"
	}
	slog.Info("migration phase finished", append(attributes, "code", logCode, "elapsed_ms", time.Since(started).Milliseconds())...)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	err = e.store.Update(ctx, func(s *state) error {
		j := s.Jobs[op.JobID]
		if j == nil || j.State != "running" {
			return nil
		}
		m := s.Migrations[j.MigrationID]
		now := time.Now().UTC()
		if logCode == "CUTOVER_BUDGET_EXCEEDED" {
			mergeMetrics(&j.Metrics, metrics)
			j.fail(m, now, logCode, reason)
		} else if reason != "" {
			switch op.Phase {
			case "transfer", "transfer_final", "apply", "apply_final", "verify", "verify_final",
				"rehearse_delta", "boot_rehearsal", "stop_rehearsal", "boot_target", "isolate_target":
				j.requireReconciliation(now, logCode, reason)
			default:
				j.fail(m, now, logCode, reason)
			}
		} else {
			mergeMetrics(&j.Metrics, metrics)
			if err := j.advance(m, now, "controller", nil); err != nil {
				return err
			}
		}
		if j.State == "succeeded" || j.State == "failed" {
			e.secrets.Delete(j.ID)
		}
		return nil
	})
	return true, err
}

func phaseFailure(err error) (code, reason string) {
	var targetFailure targetCheckFailure
	if errors.As(err, &targetFailure) {
		return "PROXMOX_TARGET_CHECK_FAILED", targetFailure.Error()
	}
	var failure hookFailure
	if errors.As(err, &failure) && failure.Error() != "" {
		return strings.ToUpper(string(failure)), failure.Error()
	}
	return "PHASE_FAILED", "étape en échec, vérifier l’adaptateur et l’état de la cible"
}

func checkMetrics(phase string, m Metrics) error {
	if (phase == "inventory") != (m.Inventory != nil) {
		return problem{"inventaire absent ou inattendu"}
	}
	if m.BytesRead < 0 || m.BytesChanged < 0 || m.BytesSent < 0 || m.BytesWritten < 0 ||
		m.PartitionTailBytes < 0 || m.EstimatedDowntimeMillis < 0 {
		return problem{"métriques invalides"}
	}
	if report := m.MFTValidation; report != nil {
		if (phase != "capture" && phase != "verify") || report.GenerationSource != "full_scan" ||
			report.ActualBlocks < 0 || report.CandidateBlocks < 0 || report.MissedBlocks < 0 ||
			report.FalsePositiveBlocks < 0 || report.MissedBlocks > report.ActualBlocks ||
			report.FalsePositiveBlocks > report.CandidateBlocks {
			return problem{"résumé de validation MFT invalide ou inattendu"}
		}
		switch report.Status {
		case "matched", "mismatch":
			hasDifferences := report.MissedBlocks != 0 || report.FalsePositiveBlocks != 0
			if (report.Status == "mismatch") != hasDifferences ||
				report.ActualBlocks-report.MissedBlocks != report.CandidateBlocks-report.FalsePositiveBlocks {
				return problem{"résumé de validation MFT incohérent"}
			}
		case "unavailable":
			if report.CandidateBlocks != 0 || report.MissedBlocks != 0 || report.FalsePositiveBlocks != 0 {
				return problem{"résumé de validation MFT incohérent"}
			}
		default:
			return problem{"résultat de validation MFT inconnu"}
		}
	}
	if phase == "check_cutover" && m.EstimatedDowntimeMillis == 0 {
		return problem{"estimation requise"}
	}
	if m.DiskManifestSHA256 != "" {
		if m.SHA256 != "" || (phase != "verify" && phase != "verify_final") || !validSHA256(m.DiskManifestSHA256) {
			return problem{"empreinte du manifeste disque invalide ou inattendue"}
		}
		return nil
	}
	if m.SHA256 == "" && phase != "verify" && phase != "verify_final" {
		return nil
	}
	if !validSHA256(m.SHA256) {
		return problem{"empreinte SHA-256 requise"}
	}
	return nil
}

func validSHA256(value string) bool {
	return len(value) == 64 && !strings.ContainsFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F')
	})
}

func mergeMetrics(dst *Metrics, m Metrics) {
	if m.BytesRead > 0 {
		dst.BytesRead = m.BytesRead
	}
	if m.BytesChanged > 0 {
		dst.BytesChanged = m.BytesChanged
	}
	if m.BytesSent > 0 {
		dst.BytesSent = m.BytesSent
	}
	if m.BytesWritten > 0 {
		dst.BytesWritten = m.BytesWritten
	}
	if m.PartitionTailBytes > 0 {
		dst.PartitionTailBytes = m.PartitionTailBytes
	}
	if m.SHA256 != "" || m.DiskManifestSHA256 != "" {
		dst.SHA256, dst.DiskManifestSHA256 = m.SHA256, m.DiskManifestSHA256
	}
	if m.EstimatedDowntimeMillis > 0 {
		dst.EstimatedDowntimeMillis = m.EstimatedDowntimeMillis
	}
	if m.Inventory != nil {
		dst.Inventory = m.Inventory
	}
	if m.MFTValidation != nil {
		report := *m.MFTValidation
		dst.MFTValidation = &report
	}
}

func (e *Engine) ready(kind string) error {
	for _, phase := range workflows[kind] {
		if e.agentOrigin != "" && (phase.Key == "verify_enrollment" || phase.Key == "inventory") {
			continue
		}
		if phase.Prompt == "" && !e.runner.Ready(phase.Key) {
			return problem{"adaptateur non configuré pour " + phase.Label}
		}
	}
	return nil
}

func (e *Engine) needsWindowsCredentials(kind, phase string) bool {
	return kind == "deploy" && !e.simulation && (phase != "verify_enrollment" || e.agentOrigin == "")
}

func (e *Engine) start(s *state, m *Migration, kind, key, actor string, now time.Time) *Job {
	job := &Job{ID: rand.Text(), MigrationID: m.ID, Kind: kind, StartedAt: now}
	s.Jobs[job.ID] = job
	s.Requests[requestKey(m.ID, kind, key, actor)] = job.ID
	m.ActiveJob = job.ID
	job.record(now, actor, "", "requested")
	job.enter(m, now)
	return job
}

func requestKey(migration, kind, key, actor string) string {
	return migration + "|" + kind + "|" + actor + "|" + key
}
