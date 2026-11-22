package controller

import (
	"bytes"
	"context"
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
)

type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type Operation struct {
	Migration   Migration    `json:"migration"`
	JobID       string       `json:"jobId"`
	Kind        string       `json:"kind"`
	Phase       string       `json:"phase"`
	Metrics     Metrics      `json:"metrics"`
	Credentials *Credentials `json:"credentials,omitempty"`
}

type Runner interface {
	Ready(string) bool
	Run(context.Context, Operation) (Metrics, error)
}

type Hooks map[string]string

type hookFailure string

var hookFailures = map[hookFailure]string{
	"target_not_stopped": "la VM cible doit être arrêtée avant cette étape",
	"disk_binding":       "le disque Proxmox ne correspond plus à la cible configurée",
	"network_isolation":  "la configuration de la VM ne garantit pas son isolement",
	"target_agent":       "l’agent d’écriture sur Proxmox est absent ou inexécutable",
	"target_staging":     "le répertoire de préparation Proxmox est indisponible",
	"final_hash":         "le SHA-256 de la partition finale ne correspond pas à l’empreinte attendue",
	"rehearsal_seed":     "restaurer le disque de départ de la VM de répétition",
	"rehearsal_empty":    "la dernière précopie ne contient aucun secteur modifié à rejouer",
	"source_connection":  "la connexion au service de capture Windows a échoué",
	"source_capture":     "la capture Windows a échoué, vérifier le volume et sa référence",
	"source_transfer":    "le transfert depuis Windows a échoué",
	"transfer_staging":   "le récepteur n’a pas fourni les fichiers de la génération attendue",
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
	if output.Len() == 0 {
		return Metrics{}, nil
	}
	var result Metrics
	if err = json.Unmarshal(output.Bytes(), &result); err != nil {
		return Metrics{}, errors.New("métriques invalides")
	}
	return result, nil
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
		return Metrics{Inventory: &InventorySummary{Windows: "Windows Server 2025", Architecture: "x64", DiskBytes: 80 << 30, Compatible: true}}, nil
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
	store      Store
	runner     Runner
	simulation bool
	secrets    sync.Map
	wake       chan struct{}
}

func NewEngine(store Store, runner Runner, simulation bool) *Engine {
	return &Engine{store: store, runner: runner, simulation: simulation, wake: make(chan struct{}, 1)}
}

func (e *Engine) Recover(ctx context.Context) error {
	return e.store.Update(ctx, func(s *state) error {
		for _, j := range s.Jobs {
			if j.State == "running" {
				j.requireReconciliation(time.Now().UTC(), "le contrôleur a été interrompu pendant cette étape")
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
			if j.State == "queued" && (selected == nil || j.StartedAt.Before(selected.StartedAt)) {
				selected = j
			}
		}
		if selected == nil {
			return nil
		}
		j := selected
		m := s.Migrations[j.MigrationID]
		phase := workflows[j.Kind][j.Step].Key
		if j.Kind == "deploy" && !e.simulation {
			value, ok := e.secrets.Load(j.ID)
			if !ok {
				missingCredentials = true
				j.fail(m, now, "ressaisir les identifiants et relancer le déploiement")
				return nil
			}
			op.Credentials = value.(*Credentials)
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
	phaseCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	metrics, runErr := e.runner.Run(phaseCtx, op)
	cancel()
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if runErr == nil {
		runErr = checkMetrics(op.Phase, metrics)
	}
	err = e.store.Update(ctx, func(s *state) error {
		j := s.Jobs[op.JobID]
		if j == nil || j.State != "running" {
			return nil
		}
		m := s.Migrations[j.MigrationID]
		now := time.Now().UTC()
		if runErr != nil {
			reason := "étape en échec, vérifier l’adaptateur et l’état de la cible"
			var failure hookFailure
			if errors.As(runErr, &failure) {
				reason = failure.Error()
			}
			switch op.Phase {
			case "transfer", "transfer_final", "apply", "apply_final", "verify", "verify_final",
				"rehearse_delta", "boot_rehearsal", "stop_rehearsal", "boot_target", "isolate_target":
				j.requireReconciliation(now, reason)
			default:
				j.fail(m, now, reason)
			}
		} else if op.Phase == "check_cutover" && metrics.EstimatedDowntimeMillis > int64(m.BudgetSeconds)*1000 {
			mergeMetrics(&j.Metrics, metrics)
			j.fail(m, now, "l’estimation du dernier cycle dépasse le budget de coupure")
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

func checkMetrics(phase string, m Metrics) error {
	if (phase == "inventory") != (m.Inventory != nil) {
		return problem{"inventaire absent ou inattendu"}
	}
	if m.BytesRead < 0 || m.BytesChanged < 0 || m.BytesSent < 0 || m.BytesWritten < 0 ||
		m.PartitionTailBytes < 0 || m.EstimatedDowntimeMillis < 0 {
		return problem{"métriques invalides"}
	}
	if phase == "check_cutover" && m.EstimatedDowntimeMillis == 0 {
		return problem{"estimation requise"}
	}
	if m.SHA256 == "" && phase != "verify" && phase != "verify_final" {
		return nil
	}
	if len(m.SHA256) != 64 || strings.ContainsFunc(m.SHA256, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F')
	}) {
		return problem{"empreinte SHA-256 requise"}
	}
	return nil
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
	if m.SHA256 != "" {
		dst.SHA256 = m.SHA256
	}
	if m.EstimatedDowntimeMillis > 0 {
		dst.EstimatedDowntimeMillis = m.EstimatedDowntimeMillis
	}
	if m.Inventory != nil {
		dst.Inventory = m.Inventory
	}
}

func (e *Engine) ready(kind string) error {
	for _, phase := range workflows[kind] {
		if phase.Prompt == "" && !e.runner.Ready(phase.Key) {
			return problem{"adaptateur non configuré pour " + phase.Label}
		}
	}
	return nil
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
