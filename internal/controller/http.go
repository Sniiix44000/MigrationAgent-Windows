package controller

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"

	"migrationagent-windows/internal/enrollment"
)

//go:embed web/*
var assets embed.FS

type Account struct {
	Password string
	Role     string
}

type actor struct{ name, role string }

func (a actor) can(role string) bool { return a.role == role || a.role == "admin" }

type Dashboard struct {
	ServerTime      time.Time          `json:"serverTime"`
	WindowsProfiles bool               `json:"windowsProfiles,omitempty"`
	Simulation      bool               `json:"simulation"`
	Enrollment      bool               `json:"enrollment"`
	Role            string             `json:"role"`
	Groups          []MigrationGroup   `json:"groups"`
	GroupSchedules  []GroupSchedule    `json:"groupSchedules"`
	Migrations      []*Migration       `json:"migrations"`
	Jobs            []*Job             `json:"jobs"`
	Audit           []Event            `json:"audit"`
	Workflows       map[string][]Phase `json:"workflows"`
}

type migrationInput struct {
	Name            string         `json:"name"`
	Source          string         `json:"source"`
	SourcePlatform  *string        `json:"sourcePlatform,omitempty"`
	Target          string         `json:"target"`
	Storage         string         `json:"storage"`
	ProxmoxTarget   *ProxmoxTarget `json:"proxmoxTarget,omitempty"`
	BudgetSeconds   int            `json:"budgetSeconds"`
	IntervalMinutes int            `json:"intervalMinutes"`
	Procedures      Procedures     `json:"procedures"`
}

type requestJob struct {
	Kind             string       `json:"kind"`
	Credentials      *Credentials `json:"credentials,omitempty"`
	WindowsProfileID string       `json:"windowsProfileId,omitempty"`
}

var jobRoles = map[string]string{"inventory": "replicate", "deploy": "deploy", "precopy": "replicate", "rehearsal": "replicate", "cutover": "cutover", "rollback": "cutover"}

func NewHandler(e *Engine, accounts map[string]Account, anonymousDemo bool) http.Handler {
	mux := http.NewServeMux()
	e.registerMigrationGroups(mux, accounts, anonymousDemo)
	e.registerWindowsProfiles(mux, accounts, anonymousDemo)
	e.registerConnections(mux, accounts, anonymousDemo)
	if e.agentOrigin != "" {
		mux.HandleFunc("POST "+enrollment.ReportPath, e.receiveAgentReport)
	}
	content, _ := fs.Sub(assets, "web")
	mux.Handle("GET /", http.FileServerFS(content))
	mux.HandleFunc("GET /v1/audit", e.readAudit)
	mux.HandleFunc("GET /v1/migrations/{id}/report", e.downloadMigrationReport)
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		if err := e.store.View(r.Context(), func(*state) error { return nil }); err != nil {
			respond(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		respond(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/dashboard", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		out := Dashboard{ServerTime: time.Now().UTC(), Simulation: e.simulation, Enrollment: e.agentOrigin != "", WindowsProfiles: e.profileCipher != nil, Role: a.role, Workflows: workflows, Groups: []MigrationGroup{}, GroupSchedules: []GroupSchedule{}, Migrations: []*Migration{}, Jobs: []*Job{}, Audit: []Event{}}
		err := e.store.View(r.Context(), func(s *state) error {
			for _, group := range s.Groups {
				out.Groups = append(out.Groups, *group)
			}
			for _, schedule := range s.GroupSchedules {
				out.GroupSchedules = append(out.GroupSchedules, *schedule)
			}
			for _, m := range s.Migrations {
				out.Migrations = append(out.Migrations, m)
			}
			for _, j := range s.Jobs {
				out.Jobs = append(out.Jobs, j)
			}
			out.Audit = append(out.Audit, s.Audit[max(0, len(s.Audit)-30):]...)
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		sort.Slice(out.Migrations, func(i, j int) bool {
			if out.Migrations[i].CreatedAt.Equal(out.Migrations[j].CreatedAt) {
				return out.Migrations[i].ID < out.Migrations[j].ID
			}
			return out.Migrations[i].CreatedAt.After(out.Migrations[j].CreatedAt)
		})
		sort.Slice(out.Jobs, func(i, j int) bool {
			if out.Jobs[i].StartedAt.Equal(out.Jobs[j].StartedAt) {
				return out.Jobs[i].ID < out.Jobs[j].ID
			}
			return out.Jobs[i].StartedAt.After(out.Jobs[j].StartedAt)
		})
		sort.Slice(out.Groups, func(i, j int) bool {
			left, right := strings.ToLower(out.Groups[i].Name), strings.ToLower(out.Groups[j].Name)
			if left == right {
				return out.Groups[i].ID < out.Groups[j].ID
			}
			return left < right
		})
		sort.Slice(out.GroupSchedules, func(i, j int) bool {
			if out.GroupSchedules[i].ScheduledAt.Equal(out.GroupSchedules[j].ScheduledAt) {
				return out.GroupSchedules[i].ID < out.GroupSchedules[j].ID
			}
			return out.GroupSchedules[i].ScheduledAt.Before(out.GroupSchedules[j].ScheduledAt)
		})
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /v1/migrations", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("replicate") {
			sendError(w, errForbidden)
			return
		}
		var input migrationInput
		if !decode(w, r, &input) {
			return
		}
		now := time.Now().UTC()
		m := &Migration{ID: rand.Text(), Name: input.Name, Source: input.Source, Target: input.Target, Storage: input.Storage, BudgetSeconds: input.BudgetSeconds, IntervalMinutes: input.IntervalMinutes, Procedures: input.Procedures, CreatedAt: now}
		if input.SourcePlatform != nil {
			m.SourcePlatform = *input.SourcePlatform
		}
		if target := input.ProxmoxTarget; target != nil {
			if !a.can("admin") || e.simulation {
				sendError(w, errForbidden)
				return
			}
			if target.ConnectionID == "" || !proxmoxName.MatchString(target.Node) || target.VMID < 100 || target.VMID > 999999999 {
				sendError(w, problem{"référence de cible Proxmox invalide"})
				return
			}
			m.ProxmoxTarget = target
		}
		if err := checkMigration(m); err != nil {
			sendError(w, err)
			return
		}
		if target := m.ProxmoxTarget; target != nil {
			if target.Disk != (proxmoxDisk{}) && !target.Disk.belongsTo(target.VMID, m.Storage) {
				sendError(w, problem{"référence de disque Proxmox invalide pour cette VM et ce stockage"})
				return
			}
			report, err := e.inspectTarget(r.Context(), *m, false)
			if err != nil {
				sendError(w, err)
				return
			}
			if report.VM == nil || report.VM.Node != target.Node || report.Storage == nil {
				sendError(w, problem{strings.Join(report.Issues, " ")})
				return
			}
			if report.DiskIssue != "" {
				sendError(w, problem{report.DiskIssue})
				return
			}
		}
		if m.IntervalMinutes > 0 {
			next := now.Add(time.Duration(m.IntervalMinutes) * time.Minute)
			m.NextCopyAt = &next
		}
		err := e.store.Update(r.Context(), func(s *state) error {
			if target := m.ProxmoxTarget; target != nil {
				found := false
				for _, connection := range s.Connections {
					if connection.ID == target.ConnectionID && connection.Platform == "proxmox" && connection.HasCredentials {
						found = true
						break
					}
				}
				if !found {
					return problem{"sélectionnez une connexion Proxmox disposant d’un accès API"}
				}
			}
			for _, other := range s.Migrations {
				if strings.EqualFold(other.Source, m.Source) || strings.EqualFold(other.Target, m.Target) {
					return problem{"la source ou la cible est déjà attribuée à une migration"}
				}
				if m.ProxmoxTarget != nil && other.ProxmoxTarget != nil && m.ProxmoxTarget.sameVM(*other.ProxmoxTarget) {
					return problem{"cette VM Proxmox est déjà associée à une migration"}
				}
			}
			s.Migrations[m.ID] = m
			s.Audit = append(s.Audit, Event{At: now, Actor: a.name, Step: m.ID, Action: "migration_created"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusCreated, m)
	})
	mux.HandleFunc("GET /v1/migrations/{id}/inventory", func(w http.ResponseWriter, r *http.Request) {
		var report struct {
			MigrationID    string            `json:"migrationId"`
			Name           string            `json:"name"`
			Source         string            `json:"source"`
			SourcePlatform string            `json:"sourcePlatform,omitempty"`
			Simulation     bool              `json:"simulation"`
			Inventory      *InventorySummary `json:"inventory"`
		}
		err := e.store.View(r.Context(), func(s *state) error {
			m := s.Migrations[r.PathValue("id")]
			if m == nil || m.Inventory == nil {
				return errMissing
			}
			report.MigrationID, report.Name, report.Source = m.ID, m.Name, m.Source
			report.SourcePlatform, report.Inventory, report.Simulation = m.SourcePlatform, m.Inventory, e.simulation
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "inventaire-" + report.MigrationID + ".json"}))
		respond(w, http.StatusOK, report)
	})
	mux.HandleFunc("GET /v1/migrations/{id}/readiness", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("replicate") && !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		var report struct {
			ObservedAt time.Time            `json:"observedAt"`
			Operations []operationReadiness `json:"operations"`
		}
		report.ObservedAt = time.Now().UTC()
		err := e.store.View(r.Context(), func(s *state) error {
			m := s.Migrations[r.PathValue("id")]
			if m == nil {
				return errMissing
			}
			for _, kind := range []string{"precopy", "rehearsal", "cutover"} {
				role := "replicate"
				if kind == "cutover" {
					role = "cutover"
				}
				if !a.can(role) {
					continue
				}
				item := operationReadiness{Kind: kind}
				if kind == "cutover" {
					if err := e.groupCutoverCheck(m); err != nil {
						item.Issue = err.Error()
					}
				} else if err := permitted(m, kind); err != nil {
					item.Issue = err.Error()
				}
				if item.Issue == "" {
					if err := e.ready(kind); err != nil {
						item.Issue = err.Error()
					}
				}
				report.Operations = append(report.Operations, item)
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, report)
	})
	mux.HandleFunc("GET /v1/migrations/{id}/target", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if e.simulation || (!a.can("replicate") && !a.can("cutover")) {
			sendError(w, errForbidden)
			return
		}
		var migration Migration
		err := e.store.View(r.Context(), func(s *state) error {
			m := s.Migrations[r.PathValue("id")]
			if m == nil || m.ProxmoxTarget == nil {
				return errMissing
			}
			migration = *m
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		report, err := e.inspectTarget(r.Context(), migration, true)
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, report)
	})
	mux.HandleFunc("PUT /v1/migrations/{id}", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("replicate") {
			sendError(w, errForbidden)
			return
		}
		var input migrationInput
		if !decode(w, r, &input) {
			return
		}
		var m *Migration
		err := e.store.Update(r.Context(), func(s *state) error {
			m = s.Migrations[r.PathValue("id")]
			if m == nil {
				return errMissing
			}
			if m.ActiveJob != "" || m.SourceFenced || m.ProductionOnTarget {
				return problem{"la migration est active ou a déjà basculé"}
			}
			if m.Source != input.Source || m.Target != input.Target || m.Storage != input.Storage {
				return problem{"les paramètres de disque d’une migration sont fixes"}
			}
			if input.ProxmoxTarget != nil && (m.ProxmoxTarget == nil || *input.ProxmoxTarget != *m.ProxmoxTarget) {
				return problem{"la référence de cible Proxmox est fixe"}
			}
			now := time.Now().UTC()
			if m.Procedures != input.Procedures {
				m.LastRehearsal = nil
			}
			if m.IntervalMinutes != input.IntervalMinutes {
				m.NextCopyAt = nil
				if input.IntervalMinutes > 0 {
					next := now.Add(time.Duration(input.IntervalMinutes) * time.Minute)
					m.NextCopyAt = &next
				}
			}
			m.Name, m.BudgetSeconds, m.IntervalMinutes, m.Procedures = input.Name, input.BudgetSeconds, input.IntervalMinutes, input.Procedures
			if input.SourcePlatform != nil {
				m.SourcePlatform = *input.SourcePlatform
			}
			if err := checkMigration(m); err != nil {
				return err
			}
			s.Audit = append(s.Audit, Event{At: now, Actor: a.name, Step: m.ID, Action: "migration_updated"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusOK, m)
	})
	mux.HandleFunc("POST /v1/migrations/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		var input requestJob
		if !decode(w, r, &input) {
			return
		}
		role, known := jobRoles[input.Kind]
		if !known {
			sendError(w, problem{"opération inconnue"})
			return
		}
		if !a.can(role) {
			sendError(w, errForbidden)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || len(key) > 100 || strings.Contains(key, "|") {
			sendError(w, problem{"clé d’idempotence requise"})
			return
		}
		if input.Credentials != nil && (input.Kind != "deploy" || len(input.Credentials.Username) > 160 || len(input.Credentials.Password) > 1024) {
			sendError(w, problem{"identifiants invalides"})
			return
		}
		if input.WindowsProfileID != "" && (input.Kind != "deploy" || input.Credentials != nil || e.profileCipher == nil) {
			sendError(w, problem{"profil Windows invalide pour cette opération"})
			return
		}
		var job *Job
		var retained bool
		err := e.store.Update(r.Context(), func(s *state) error {
			m := s.Migrations[r.PathValue("id")]
			if m == nil {
				return errMissing
			}
			if existing := s.Requests[requestKey(m.ID, input.Kind, key, a.name)]; existing != "" {
				job = s.Jobs[existing]
				return nil
			}
			if err := permitted(m, input.Kind); err != nil {
				return err
			}
			if input.Kind == "deploy" && e.agentOrigin != "" && m.AgentReady {
				return problem{"l’agent est déjà enrôlé pour cette source"}
			}
			if input.Kind == "cutover" && !e.simulation && (strings.TrimSpace(m.Procedures.Fence) == "" || strings.TrimSpace(m.Procedures.Validate) == "" || strings.TrimSpace(m.Procedures.Traffic) == "") {
				return problem{"renseigner les procédures de bascule avant de démarrer"}
			}
			if err := e.ready(input.Kind); err != nil {
				return err
			}
			profileID := input.WindowsProfileID
			if profileID == "default" {
				profileID = s.DefaultWindowsProfile
				if profileID == "" {
					return problem{"aucun profil Windows par défaut"}
				}
			}
			if profileID != "" {
				if _, err := e.profileCredentials(s, profileID); err != nil {
					return err
				}
			} else if input.Kind == "deploy" && !e.simulation && (input.Credentials == nil || input.Credentials.Username == "" || input.Credentials.Password == "") {
				return problem{"identifiants Windows requis"}
			}
			job = e.start(s, m, input.Kind, key, a.name, time.Now().UTC())
			job.WindowsProfileID = profileID
			if input.Credentials != nil {
				e.secrets.Store(job.ID, input.Credentials)
				retained = true
			}
			return nil
		})
		if err != nil {
			if retained {
				e.secrets.Delete(job.ID)
			}
			sendError(w, err)
			return
		}
		e.signal()
		respond(w, http.StatusAccepted, job)
	})
	mux.HandleFunc("POST /v1/jobs/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		var input struct {
			Step          string       `json:"step"`
			Action        string       `json:"action"`
			TransactionAt *time.Time   `json:"transactionAt,omitempty"`
			Credentials   *Credentials `json:"credentials,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		var job *Job
		var previousCredentials any
		var replacedCredentials bool
		err := e.store.Update(r.Context(), func(s *state) error {
			job = s.Jobs[r.PathValue("id")]
			if job == nil {
				return errMissing
			}
			if !a.can(jobRoles[job.Kind]) {
				return errForbidden
			}
			steps := workflows[job.Kind]
			if job.Step >= len(steps) || steps[job.Step].Key != input.Step {
				return problem{"l’étape a déjà changé"}
			}
			deploymentRetry := input.Action == "retry" && e.needsWindowsCredentials(job.Kind, input.Step)
			if input.Credentials != nil && !deploymentRetry {
				return problem{"identifiants inattendus pour cette décision"}
			}
			m := s.Migrations[job.MigrationID]
			now := time.Now().UTC()
			switch input.Action {
			case "confirm":
				if job.State != "waiting" {
					return problem{"cette étape n’attend pas de validation"}
				}
				return job.advance(m, now, a.name, input.TransactionAt)
			case "retry":
				if job.State != "reconcile" || input.TransactionAt != nil {
					return problem{"aucune étape interrompue à réconcilier"}
				}
				if deploymentRetry && job.WindowsProfileID != "" {
					if input.Credentials != nil {
						return problem{"cette tâche utilise un profil Windows enregistré"}
					}
					if _, err := e.profileCredentials(s, job.WindowsProfileID); err != nil {
						return err
					}
				} else if deploymentRetry {
					c := input.Credentials
					if c == nil || strings.TrimSpace(c.Username) == "" || c.Password == "" || len(c.Username) > 160 || len(c.Password) > 1024 {
						return problem{"identifiants Windows valides requis pour reprendre le déploiement"}
					}
					previousCredentials, _ = e.secrets.Swap(job.ID, c)
					replacedCredentials = true
				}
				// The operator verifies the external state before explicitly rerunning.
				job.State, job.Failure, job.FailureCode = "queued", "", ""
				job.record(now, a.name, input.Step, "safe_retry_confirmed")
			case "abort":
				if job.State != "waiting" && job.State != "queued" && job.State != "reconcile" || input.TransactionAt != nil {
					return problem{"l’étape est en cours ou déjà terminée"}
				}
				if input.Step == "open_traffic" {
					return problem{"confirmer l’ouverture du trafic ou sa fermeture avant le retour"}
				}
				job.record(now, a.name, input.Step, "abort_requested")
				if job.Kind == "rehearsal" && (input.Step == "boot_rehearsal" || input.Step == "validate_rehearsal" || input.Step == "stop_rehearsal") {
					job.CancelAfterCleanup, job.Failure, job.FailureCode = true, "", ""
					job.Step = len(steps) - 1
					job.enter(m, now)
					return nil
				}
				job.fail(m, now, "OPERATOR_ABORTED", "opération arrêtée par l’opérateur")
			case "traffic_closed":
				if job.State != "waiting" || input.Step != "open_traffic" || input.TransactionAt != nil {
					return problem{"aucune mise en trafic à annuler"}
				}
				job.record(now, a.name, input.Step, "target_writes_never_opened")
				job.fail(m, now, "TARGET_TRAFFIC_CLOSED", "l’opérateur confirme que les écritures cible sont restées fermées")
			default:
				return problem{"décision inconnue"}
			}
			return nil
		})
		if err != nil {
			if replacedCredentials {
				if previousCredentials == nil {
					e.secrets.CompareAndDelete(job.ID, input.Credentials)
				} else {
					e.secrets.CompareAndSwap(job.ID, input.Credentials, previousCredentials)
				}
			}
			sendError(w, err)
			return
		}
		if job.State == "failed" {
			e.secrets.Delete(job.ID)
		}
		e.signal()
		respond(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /v1/jobs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		var report strings.Builder
		err := e.store.View(r.Context(), func(s *state) error {
			job := s.Jobs[r.PathValue("id")]
			if job == nil {
				return errMissing
			}
			fmt.Fprintf(&report, "Tâche %s | %s\n", job.ID, job.Kind)
			for _, event := range job.Events {
				label := event.Step
				for _, phase := range workflows[job.Kind] {
					if phase.Key == event.Step {
						label = phase.Label
						break
					}
				}
				fmt.Fprintf(&report, "%s | %s | %s | %s", event.At.Format(time.RFC3339), label, eventLabel(event.Action), event.Actor)
				if event.Code != "" {
					fmt.Fprintf(&report, " [%s] %s", event.Code, event.Message)
				}
				report.WriteByte('\n')
			}
			if job.Failure != "" && (len(job.Events) == 0 || job.Events[len(job.Events)-1].Code == "") {
				if job.FailureCode != "" {
					fmt.Fprintf(&report, "Échec [%s] %s\n", job.FailureCode, job.Failure)
				} else {
					fmt.Fprintf(&report, "Échec %s\n", job.Failure)
				}
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"journal-migration.txt\"")
		_, _ = io.WriteString(w, report.String())
	})
	agentEnrollment := func(w http.ResponseWriter, r *http.Request) {
		if e.agentOrigin == "" {
			sendError(w, errMissing)
			return
		}
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("deploy") {
			sendError(w, errForbidden)
			return
		}
		var config *enrollment.Configuration
		err := e.store.Update(r.Context(), func(s *state) error {
			m := s.Migrations[r.PathValue("id")]
			if m == nil {
				return errMissing
			}
			if m.ActiveJob != "" {
				return problem{"terminer les tâches actives avant de modifier l’enrôlement"}
			}
			now := time.Now().UTC()
			if r.Method == http.MethodDelete {
				delete(s.Enrollments, m.ID)
				m.AgentReady = false
				s.Audit = append(s.Audit, Event{At: now, Actor: a.name, Step: m.ID, Action: "agent_revoked"})
				return nil
			}
			var err error
			config, err = e.issueEnrollment(s, m, now)
			return err
		})
		if err != nil {
			sendError(w, err)
			return
		}
		if config == nil {
			respond(w, http.StatusOK, map[string]string{"status": "revoked"})
			return
		}
		respond(w, http.StatusCreated, config)
	}
	mux.HandleFunc("POST /v1/migrations/{id}/agent-enrollment", agentEnrollment)
	mux.HandleFunc("DELETE /v1/migrations/{id}/agent-enrollment", agentEnrollment)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method == http.MethodPost && r.URL.Path == enrollment.ReportPath && e.agentOrigin != "" {
			mux.ServeHTTP(w, r)
			return
		}
		if _, ok := authenticate(r, accounts, anonymousDemo); !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="Migration Controller", charset="UTF-8"`)
			respond(w, http.StatusUnauthorized, map[string]string{"error": "authentification requise"})
			return
		}
		if (r.Method == "POST" || r.Method == "PUT" || r.Method == "DELETE") && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			sendError(w, errForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func eventLabel(action string) string {
	if label := operatorEvents[action]; label != "" {
		return label
	}
	return action
}

var operatorEvents = map[string]string{
	"requested": "Demandée", "entered": "Étape ouverte", "started": "Démarrée",
	"verified": "Validée", "completed": "Terminée", "failed": "Échec",
	"interrupted": "Interrompue", "safe_retry_confirmed": "Reprise autorisée",
	"abort_requested": "Arrêt demandé", "cancelled_after_cleanup": "Annulée après nettoyage",
	"target_writes_never_opened": "Écritures cible restées fermées",
	"group_cutover_scheduled":    "Bascule de groupe planifiée", "group_cutover_cancelled": "Bascule de groupe annulée",
	"group_cutover_triggered": "Bascule de groupe déclenchée", "group_cutover_missed": "Bascule de groupe manquée",
	"group_cutover_completed": "Bascule de groupe terminée", "group_cutover_failed": "Résultat de bascule de groupe incomplet",
}

func authenticate(r *http.Request, accounts map[string]Account, demo bool) (actor, bool) {
	if demo {
		return actor{name: "demo", role: "admin"}, true
	}
	username, password, basic := r.BasicAuth()
	account, exists := accounts[username]
	got, expected := sha256.Sum256([]byte(password)), sha256.Sum256([]byte(account.Password))
	ok := subtle.ConstantTimeCompare(got[:], expected[:]) == 1
	return actor{name: username, role: account.Role}, basic && exists && ok && account.Password != ""
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	content, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if content != "application/json" {
		respond(w, http.StatusUnsupportedMediaType, map[string]string{"error": "corps JSON requis"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil || decoder.Decode(new(any)) != io.EOF {
		respond(w, http.StatusBadRequest, map[string]string{"error": "corps JSON invalide"})
		return false
	}
	return true
}

func sendError(w http.ResponseWriter, err error) {
	code, text := http.StatusInternalServerError, "erreur interne du contrôleur"
	var p problem
	switch {
	case errors.Is(err, errMissing):
		code, text = http.StatusNotFound, err.Error()
	case errors.Is(err, errForbidden):
		code, text = http.StatusForbidden, err.Error()
	case errors.As(err, &p):
		code, text = http.StatusConflict, p.Error()
	}
	respond(w, code, map[string]string{"error": text})
}

func respond(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
