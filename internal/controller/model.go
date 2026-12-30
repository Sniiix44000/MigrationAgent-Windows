package controller

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Migration struct {
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Source             string            `json:"source"`
	SourcePlatform     string            `json:"sourcePlatform,omitempty"`
	Target             string            `json:"target"`
	Storage            string            `json:"storage"`
	ProxmoxTarget      *ProxmoxTarget    `json:"proxmoxTarget,omitempty"`
	BudgetSeconds      int               `json:"budgetSeconds"`
	IntervalMinutes    int               `json:"intervalMinutes"`
	Procedures         Procedures        `json:"procedures"`
	CreatedAt          time.Time         `json:"createdAt"`
	NextCopyAt         *time.Time        `json:"nextCopyAt,omitempty"`
	Generation         *Generation       `json:"generation,omitempty"`
	AgentReady         bool              `json:"agentReady"`
	Inventory          *InventorySummary `json:"inventory,omitempty"`
	LastRehearsal      *Rehearsal        `json:"lastRehearsal,omitempty"`
	SourceFenced       bool              `json:"sourceFenced"`
	ProductionOnTarget bool              `json:"productionOnTarget"`
	ActiveJob          string            `json:"activeJob,omitempty"`
}

type operationReadiness struct {
	Kind  string `json:"kind"`
	Issue string `json:"issue,omitempty"`
}

// ProxmoxTarget identifies a VM across the nodes of one connection and optionally its system disk.
type ProxmoxTarget struct {
	ConnectionID string      `json:"connectionId"`
	Node         string      `json:"node"`
	VMID         int         `json:"vmId"`
	Disk         proxmoxDisk `json:"disk,omitzero"`
}

func (target ProxmoxTarget) sameVM(other ProxmoxTarget) bool {
	return target.ConnectionID == other.ConnectionID && target.VMID == other.VMID
}

type Procedures struct {
	Fence    string `json:"fence"`
	Validate string `json:"validate"`
	Traffic  string `json:"traffic"`
}

type Generation struct {
	At                       time.Time `json:"at"`
	JobID                    string    `json:"jobId"`
	Final                    bool      `json:"final"`
	Metrics                  Metrics   `json:"metrics"`
	CaptureAndTransferMillis int64     `json:"captureAndTransferMillis,omitempty"`
}

type Rehearsal struct {
	At      time.Time `json:"at"`
	JobID   string    `json:"jobId"`
	Seconds float64   `json:"seconds"`
}

// MigrationGroup collects existing migrations for coordinated operations.
type MigrationGroup struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	MigrationIDs []string  `json:"migrationIds"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type GroupSchedule struct {
	ID           string    `json:"id"`
	GroupID      string    `json:"groupId"`
	MigrationIDs []string  `json:"migrationIds"`
	ScheduledAt  time.Time `json:"scheduledAt"`
	CreatedAt    time.Time `json:"createdAt"`
	State        string    `json:"state"`
	JobIDs       []string  `json:"jobIds,omitempty"`
}

type MFTValidationSummary struct {
	Status              string `json:"status"`
	GenerationSource    string `json:"generationSource"`
	ActualBlocks        int64  `json:"actualBlocks"`
	CandidateBlocks     int64  `json:"candidateBlocks"`
	MissedBlocks        int64  `json:"missedBlocks"`
	FalsePositiveBlocks int64  `json:"falsePositiveBlocks"`
}

type Metrics struct {
	BytesRead               int64                 `json:"bytesRead,omitempty"`
	BytesChanged            int64                 `json:"bytesChanged,omitempty"`
	BytesSent               int64                 `json:"bytesSent,omitempty"`
	BytesWritten            int64                 `json:"bytesWritten,omitempty"`
	PartitionTailBytes      int64                 `json:"partitionTailBytes,omitempty"`
	SHA256                  string                `json:"sha256,omitempty"`
	DiskManifestSHA256      string                `json:"diskManifestSha256,omitempty"`
	EstimatedDowntimeMillis int64                 `json:"estimatedDowntimeMillis,omitempty"`
	MFTValidation           *MFTValidationSummary `json:"mftValidation,omitempty"`
	Inventory               *InventorySummary     `json:"inventory,omitempty"`
}

type Job struct {
	ID                   string     `json:"id"`
	MigrationID          string     `json:"migrationId"`
	Kind                 string     `json:"kind"`
	State                string     `json:"state"`
	Step                 int        `json:"step"`
	StartedAt            time.Time  `json:"startedAt"`
	FinishedAt           *time.Time `json:"finishedAt,omitempty"`
	Failure              string     `json:"failure,omitempty"`
	FailureCode          string     `json:"failureCode,omitempty"`
	Events               []Event    `json:"events"`
	Metrics              Metrics    `json:"metrics"`
	SourceLastSuccess    *time.Time `json:"sourceLastSuccess,omitempty"`
	TargetFirstSuccess   *time.Time `json:"targetFirstSuccess,omitempty"`
	RehearsalStartedAt   *time.Time `json:"rehearsalStartedAt,omitempty"`
	RehearsalValidatedAt *time.Time `json:"rehearsalValidatedAt,omitempty"`
	CancelAfterCleanup   bool       `json:"cancelAfterCleanup,omitempty"`
	WindowsProfileID     string     `json:"windowsProfileId,omitempty"`
}

type Event struct {
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Step    string    `json:"step"`
	Action  string    `json:"action"`
	Code    string    `json:"code,omitempty"`
	Message string    `json:"message,omitempty"`
}

type Phase struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Prompt string `json:"prompt,omitempty"`
}

var workflows = map[string][]Phase{
	"inventory": {{Key: "inventory", Label: "Collecter et qualifier l’inventaire Windows"}},
	"deploy": {
		{Key: "check_agent_access", Label: "Vérifier l’accès SMB"},
		{Key: "copy_installer", Label: "Copier le paquet vérifié"},
		{Key: "install_agent", Label: "Installer le service Windows"},
		{Key: "verify_enrollment", Label: "Vérifier l’enrôlement et nettoyer"},
	},
	"precopy": {
		{Key: "preflight", Label: "Vérifier la source, la cible et la capacité"},
		{Key: "capture", Label: "Capturer la source"},
		{Key: "transfer", Label: "Transférer les données"},
		{Key: "apply", Label: "Appliquer les blocs sur la cible arrêtée"},
		{Key: "verify", Label: "Vérifier la génération"},
	},
	"rehearsal": {
		{Key: "prepare_rehearsal", Label: "Préparer une copie de répétition isolée"},
		{Key: "rehearse_delta", Label: "Répéter le dernier cycle de réplication"},
		{Key: "boot_rehearsal", Label: "Démarrer la copie isolée"},
		{Key: "validate_rehearsal", Label: "Valider le service", Prompt: "Confirmer la transaction de référence sur la copie isolée."},
		{Key: "stop_rehearsal", Label: "Arrêter la copie de répétition"},
	},
	"cutover": {
		{Key: "check_cutover", Label: "Vérifier la préparation et le budget"},
		{Key: "fence_source", Label: "Arrêter les écritures sur la source", Prompt: "Confirmer que la source est hors trafic et que ses écritures sont bloquées."},
		{Key: "capture_final", Label: "Capturer le delta final"},
		{Key: "transfer_final", Label: "Transférer le delta final"},
		{Key: "apply_final", Label: "Appliquer le delta final"},
		{Key: "verify_final", Label: "Vérifier le disque cible"},
		{Key: "boot_target", Label: "Démarrer la cible isolée"},
		{Key: "validate_service", Label: "Valider le service sur la cible", Prompt: "Confirmer la transaction de référence avec l’accès de production fermé."},
		{Key: "open_traffic", Label: "Rediriger le trafic", Prompt: "Confirmer que le trafic est redirigé et que les écritures de production sont autorisées sur la cible."},
	},
	"rollback": {
		{Key: "isolate_target", Label: "Isoler et arrêter la cible"},
		{Key: "restore_source", Label: "Rétablir la source", Prompt: "Vérifier que la cible est isolée et confirmer la remise en service de la source."},
	},
}

type state struct {
	Connections           []storedConnection              `json:"connections,omitempty"`
	WindowsProfiles       map[string]storedWindowsProfile `json:"windowsProfiles,omitempty"`
	DefaultWindowsProfile string                          `json:"defaultWindowsProfile,omitempty"`
	Enrollments           map[string]agentIdentity        `json:"enrollments,omitempty"`
	Migrations            map[string]*Migration           `json:"migrations"`
	Jobs                  map[string]*Job                 `json:"jobs"`
	Groups                map[string]*MigrationGroup      `json:"groups,omitempty"`
	GroupSchedules        map[string]*GroupSchedule       `json:"groupSchedules,omitempty"`
	Requests              map[string]string               `json:"requests"`
	Audit                 []Event                         `json:"audit"`
}

func emptyState() *state {
	return &state{Migrations: map[string]*Migration{}, Jobs: map[string]*Job{}, Groups: map[string]*MigrationGroup{}, GroupSchedules: map[string]*GroupSchedule{}, Requests: map[string]string{}, Enrollments: map[string]agentIdentity{}}
}

var errMissing = errors.New("ressource introuvable")
var errForbidden = errors.New("autorisation insuffisante")

type problem struct{ message string }

func (e problem) Error() string { return e.message }

func checkMigration(m *Migration) error {
	switch m.SourcePlatform {
	case "", "physical", "proxmox", "vmware", "hyperv", "other":
	default:
		return problem{"type de source invalide"}
	}
	m.Name, m.Source, m.Target, m.Storage = strings.TrimSpace(m.Name), strings.TrimSpace(m.Source), strings.TrimSpace(m.Target), strings.TrimSpace(m.Storage)
	for _, field := range []string{m.Name, m.Source, m.Target, m.Storage} {
		if field == "" || len(field) > 160 || strings.ContainsAny(field, "\r\n\x00") {
			return problem{"renseigner le nom, la source, la cible et le stockage"}
		}
	}
	if m.BudgetSeconds < 1 || m.BudgetSeconds > 86400 || m.IntervalMinutes < 0 || m.IntervalMinutes > 10080 {
		return problem{"budget ou intervalle de précopie invalide"}
	}
	for _, text := range []string{m.Procedures.Fence, m.Procedures.Validate, m.Procedures.Traffic} {
		if len(text) > 1200 || strings.ContainsRune(text, 0) {
			return problem{"procédure trop longue ou invalide"}
		}
	}
	return nil
}

func permitted(m *Migration, kind string) error {
	if m.ActiveJob != "" {
		return problem{"une opération est déjà active sur cette migration"}
	}
	if kind == "inventory" {
		return nil
	}
	if m.ProductionOnTarget {
		return problem{"les écritures de production sont ouvertes sur la cible, une réconciliation est requise"}
	}
	if m.SourceFenced && kind != "rollback" {
		return problem{"la source est isolée, terminer le retour avant toute nouvelle opération"}
	}
	if (kind == "precopy" || kind == "rehearsal" || kind == "cutover") && m.Inventory != nil && !m.Inventory.Compatible {
		return problem{"l’inventaire de la source ne répond pas aux prérequis du pilote"}
	}
	switch kind {
	case "deploy", "precopy":
		return nil
	case "rehearsal", "cutover":
		if m.Generation == nil {
			return problem{"une génération vérifiée est requise"}
		}
		if kind == "cutover" && (m.LastRehearsal == nil || m.LastRehearsal.Seconds > float64(m.BudgetSeconds)) {
			return problem{"une répétition dans le budget est requise"}
		}
	case "rollback":
		if !m.SourceFenced {
			return problem{"aucune bascule avec source isolée"}
		}
	default:
		return problem{"opération inconnue"}
	}
	return nil
}

func (j *Job) record(now time.Time, actor, phase, action string) {
	j.Events = append(j.Events, Event{At: now, Actor: actor, Step: phase, Action: action})
}

func (j *Job) enter(m *Migration, now time.Time) {
	steps := workflows[j.Kind]
	if j.Step < len(steps) {
		j.State = "queued"
		if steps[j.Step].Prompt != "" {
			j.State = "waiting"
		}
		j.record(now, "controller", steps[j.Step].Key, "entered")
		if steps[j.Step].Key == "rehearse_delta" {
			j.RehearsalStartedAt = &now
		}
		return
	}
	j.State, j.FinishedAt, m.ActiveJob = "succeeded", &now, ""
	if j.CancelAfterCleanup {
		j.State, j.Failure = "failed", "répétition annulée, VM de test arrêtée"
		j.record(now, "controller", "", "cancelled_after_cleanup")
		return
	}
	j.record(now, "controller", "", "completed")
	switch j.Kind {
	case "inventory":
		report := j.Metrics.Inventory
		if report != nil && (m.Inventory == nil || m.Inventory.ObservedAt == nil ||
			report.ObservedAt != nil && !report.ObservedAt.Before(*m.Inventory.ObservedAt)) {
			m.Inventory = report
		}
	case "deploy":
		m.AgentReady = true
	case "precopy", "cutover":
		m.Generation = &Generation{At: now, JobID: j.ID, Final: j.Kind == "cutover", Metrics: j.Metrics}
		if j.Kind == "precopy" {
			m.LastRehearsal = nil
			m.Generation.CaptureAndTransferMillis = precopiedSourceMillis(j.Events)
		}
	case "rehearsal":
		if j.RehearsalStartedAt != nil && j.RehearsalValidatedAt != nil {
			m.LastRehearsal = &Rehearsal{At: now, JobID: j.ID, Seconds: j.RehearsalValidatedAt.Sub(*j.RehearsalStartedAt).Seconds()}
		}
	case "rollback":
		m.SourceFenced = false
		m.Generation, m.LastRehearsal = nil, nil
	}
}

func precopiedSourceMillis(events []Event) int64 {
	var begin, end time.Time
	for _, event := range events {
		if event.Step == "capture" && event.Action == "started" && begin.IsZero() {
			begin = event.At
		}
		if event.Step == "transfer" && event.Action == "verified" {
			end = event.At
		}
	}
	if begin.IsZero() || end.IsZero() || end.Before(begin) {
		return 0
	}
	return max(1, int64((end.Sub(begin)-1)/time.Millisecond)+1)
}

func (j *Job) fail(m *Migration, now time.Time, code, reason string) {
	if j.Kind == "precopy" && slices.ContainsFunc(j.Events, func(e Event) bool { return e.Step == "apply" && e.Action == "started" }) {
		m.Generation, m.LastRehearsal = nil, nil
	}
	j.State, j.FinishedAt, m.ActiveJob = "failed", &now, ""
	j.recordFailure(now, "failed", code, reason)
}

func (j *Job) requireReconciliation(now time.Time, code, reason string) {
	j.State = "reconcile"
	j.recordFailure(now, "interrupted", code, reason)
}

func (j *Job) recordFailure(now time.Time, action, code, reason string) {
	j.FailureCode, j.Failure = code, reason
	j.Events = append(j.Events, Event{
		At: now, Actor: "controller", Step: workflows[j.Kind][j.Step].Key,
		Action: action, Code: code, Message: reason,
	})
}

func (j *Job) advance(m *Migration, now time.Time, actor string, marker *time.Time) error {
	key := workflows[j.Kind][j.Step].Key
	switch key {
	case "fence_source":
		if marker != nil && marker.After(now) {
			return problem{"horodatage source dans le futur"}
		}
		m.SourceFenced, j.SourceLastSuccess = true, marker
	case "validate_rehearsal":
		if marker != nil {
			return problem{"horodatage inattendu pour la répétition"}
		}
		j.RehearsalValidatedAt = &now
	case "open_traffic":
		if marker != nil && (marker.After(now) || j.SourceLastSuccess != nil && marker.Before(*j.SourceLastSuccess)) {
			return problem{"horodatage cible incohérent"}
		}
		m.ProductionOnTarget, j.TargetFirstSuccess = true, marker
		m.NextCopyAt = nil
	default:
		if marker != nil {
			return problem{fmt.Sprintf("horodatage inattendu pour %s", key)}
		}
	}
	j.record(now, actor, key, "verified")
	j.Step++
	j.enter(m, now)
	return nil
}
