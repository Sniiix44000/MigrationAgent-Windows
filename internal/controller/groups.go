package controller

import (
	"crypto/rand"
	"net/http"
	"sort"
	"strings"
	"time"
)

type migrationGroupInput struct {
	Name         string   `json:"name"`
	MigrationIDs []string `json:"migrationIds"`
}

func (e *Engine) groupCutoverCheck(m *Migration) error {
	if m == nil {
		return problem{"la migration n’existe plus"}
	}
	if err := permitted(m, "cutover"); err != nil {
		return err
	}
	if !e.simulation && (strings.TrimSpace(m.Procedures.Fence) == "" || strings.TrimSpace(m.Procedures.Validate) == "" || strings.TrimSpace(m.Procedures.Traffic) == "") {
		return problem{"renseigner les procédures de bascule"}
	}
	return nil
}

type groupReadinessMember struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Issue string `json:"issue,omitempty"`
}

func (e *Engine) registerMigrationGroups(mux *http.ServeMux, accounts map[string]Account, anonymousDemo bool) {
	mux.HandleFunc("GET /v1/groups/{id}/readiness", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		result := struct {
			Members []groupReadinessMember `json:"members"`
			Issues  []string               `json:"issues"`
		}{Members: []groupReadinessMember{}, Issues: []string{}}
		err := e.store.View(r.Context(), func(s *state) error {
			group := s.Groups[r.PathValue("id")]
			if group == nil {
				return errMissing
			}
			for _, id := range group.MigrationIDs {
				m := s.Migrations[id]
				member := groupReadinessMember{ID: id, Name: id}
				if m != nil {
					member.Name = m.Name
				}
				if err := e.groupCutoverCheck(m); err != nil {
					member.Issue = err.Error()
				}
				result.Members = append(result.Members, member)
				for _, existing := range s.GroupSchedules {
					if existing.State != "scheduled" {
						continue
					}
					for _, scheduledID := range existing.MigrationIDs {
						if scheduledID == id {
							result.Issues = append(result.Issues, member.Name+" : bascule déjà planifiée.")
							break
						}
					}
				}
			}
			if err := e.ready("cutover"); err != nil {
				result.Issues = append(result.Issues, err.Error())
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, result)
	})
	mux.HandleFunc("GET /v1/groups", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		groups := []MigrationGroup{}
		if err := e.store.View(r.Context(), func(s *state) error {
			for _, group := range s.Groups {
				groups = append(groups, *group)
			}
			return nil
		}); err != nil {
			sendError(w, err)
			return
		}
		sort.Slice(groups, func(i, j int) bool {
			left, right := strings.ToLower(groups[i].Name), strings.ToLower(groups[j].Name)
			if left == right {
				return groups[i].ID < groups[j].ID
			}
			return left < right
		})
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, groups)
	})

	mux.HandleFunc("POST /v1/groups", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		var input migrationGroupInput
		if !decode(w, r, &input) {
			return
		}
		if err := validateGroupInput(input); err != nil {
			sendError(w, err)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || len(key) > 100 || strings.Contains(key, "|") {
			sendError(w, problem{"clé d’idempotence requise"})
			return
		}
		var group *MigrationGroup
		err := e.store.Update(r.Context(), func(s *state) error {
			if s.Groups == nil {
				s.Groups = map[string]*MigrationGroup{}
			}
			requestKey := "group|" + a.name + "|" + key
			if s.Requests == nil {
				s.Requests = map[string]string{}
			}
			if id := s.Requests[requestKey]; id != "" {
				group = s.Groups[id]
				return nil
			}
			if err := checkGroupMigrations(s, input.MigrationIDs); err != nil {
				return err
			}
			now := time.Now().UTC()
			group = &MigrationGroup{ID: rand.Text(), Name: strings.TrimSpace(input.Name), MigrationIDs: append([]string(nil), input.MigrationIDs...), CreatedAt: now, UpdatedAt: now}
			s.Groups[group.ID] = group
			s.Requests[requestKey] = group.ID
			s.Audit = append(s.Audit, Event{At: now, Actor: a.name, Step: group.ID, Action: "migration_group_created"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusCreated, group)
	})

	mux.HandleFunc("PUT /v1/groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		var input migrationGroupInput
		if !decode(w, r, &input) {
			return
		}
		if err := validateGroupInput(input); err != nil {
			sendError(w, err)
			return
		}
		var group *MigrationGroup
		err := e.store.Update(r.Context(), func(s *state) error {
			group = s.Groups[r.PathValue("id")]
			if group == nil {
				return errMissing
			}
			if err := checkGroupMigrations(s, input.MigrationIDs); err != nil {
				return err
			}
			group.Name = strings.TrimSpace(input.Name)
			group.MigrationIDs = append([]string(nil), input.MigrationIDs...)
			group.UpdatedAt = time.Now().UTC()
			s.Audit = append(s.Audit, Event{At: group.UpdatedAt, Actor: a.name, Step: group.ID, Action: "migration_group_updated"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusOK, group)
	})

	mux.HandleFunc("POST /v1/groups/{id}/schedules", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		var input struct {
			ScheduledAt time.Time `json:"scheduledAt"`
		}
		if !decode(w, r, &input) {
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || len(key) > 100 || strings.Contains(key, "|") {
			sendError(w, problem{"clé d’idempotence requise"})
			return
		}
		var schedule *GroupSchedule
		status := http.StatusCreated
		err := e.store.Update(r.Context(), func(s *state) error {
			if s.GroupSchedules == nil {
				s.GroupSchedules = map[string]*GroupSchedule{}
			}
			if s.Requests == nil {
				s.Requests = map[string]string{}
			}
			requestKey := "group-schedule|" + a.name + "|" + key
			if id := s.Requests[requestKey]; id != "" {
				schedule = s.GroupSchedules[id]
				status = http.StatusOK
				return nil
			}
			now := time.Now().UTC()
			if input.ScheduledAt.IsZero() || !input.ScheduledAt.After(now.Add(30*time.Second)) || input.ScheduledAt.After(now.AddDate(1, 0, 0)) {
				return problem{"choisir une échéance entre 30 secondes et un an à partir de maintenant"}
			}
			group := s.Groups[r.PathValue("id")]
			if group == nil {
				return errMissing
			}
			if len(group.MigrationIDs) == 0 {
				return problem{"le groupe ne contient aucune migration"}
			}
			members := make(map[string]bool, len(group.MigrationIDs))
			for _, migrationID := range group.MigrationIDs {
				members[migrationID] = true
			}
			for _, existing := range s.GroupSchedules {
				if existing.State != "scheduled" {
					continue
				}
				for _, migrationID := range existing.MigrationIDs {
					if members[migrationID] {
						return problem{"une migration du groupe est déjà incluse dans une autre bascule planifiée"}
					}
				}
			}
			for _, migrationID := range group.MigrationIDs {
				migration := s.Migrations[migrationID]
				if migration == nil {
					return problem{"une migration du groupe n’existe plus"}
				}
				if err := e.groupCutoverCheck(migration); err != nil {
					return problem{migration.Name + ": " + err.Error()}
				}
			}
			if err := e.ready("cutover"); err != nil {
				return err
			}
			schedule = &GroupSchedule{ID: rand.Text(), GroupID: group.ID, MigrationIDs: append([]string(nil), group.MigrationIDs...), ScheduledAt: input.ScheduledAt.UTC(), CreatedAt: now, State: "scheduled"}
			s.GroupSchedules[schedule.ID] = schedule
			s.Requests[requestKey] = schedule.ID
			s.Audit = append(s.Audit, Event{At: now, Actor: a.name, Step: schedule.ID, Action: "group_cutover_scheduled"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		e.signal()
		respond(w, status, schedule)
	})

	mux.HandleFunc("POST /v1/group-schedules/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, anonymousDemo)
		if !a.can("cutover") {
			sendError(w, errForbidden)
			return
		}
		var schedule *GroupSchedule
		err := e.store.Update(r.Context(), func(s *state) error {
			schedule = s.GroupSchedules[r.PathValue("id")]
			if schedule == nil {
				return errMissing
			}
			if schedule.State != "scheduled" || !time.Now().UTC().Before(schedule.ScheduledAt) {
				return problem{"la planification a déjà commencé ou a été annulée"}
			}
			schedule.State = "cancelled"
			s.Audit = append(s.Audit, Event{At: time.Now().UTC(), Actor: a.name, Step: schedule.ID, Action: "group_cutover_cancelled"})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		e.signal()
		respond(w, http.StatusOK, schedule)
	})
}

func validateGroupInput(input migrationGroupInput) error {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 120 || strings.ContainsAny(name, "\r\n\x00") {
		return problem{"renseigner un nom de groupe valide"}
	}
	if len(input.MigrationIDs) == 0 || len(input.MigrationIDs) > 100 {
		return problem{"sélectionner entre 1 et 100 migrations"}
	}
	seen := map[string]bool{}
	for _, id := range input.MigrationIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return problem{"la sélection contient une migration vide ou en double"}
		}
		seen[id] = true
	}
	return nil
}

func checkGroupMigrations(s *state, ids []string) error {
	for _, id := range ids {
		if s.Migrations[id] == nil {
			return problem{"une migration sélectionnée n’existe plus"}
		}
	}
	return nil
}

func (e *Engine) runDueGroupSchedules(s *state, now time.Time) {
	for _, schedule := range s.GroupSchedules {
		if schedule.State != "scheduled" || schedule.ScheduledAt.After(now) {
			continue
		}
		if !e.runStartedAt.IsZero() && schedule.ScheduledAt.Before(e.runStartedAt) {
			schedule.State = "missed"
			s.Audit = append(s.Audit, Event{At: now, Actor: "controller", Step: schedule.ID, Action: "group_cutover_missed", Message: "le contrôleur n’était pas actif à l’échéance"})
			continue
		}
		for _, migrationID := range schedule.MigrationIDs {
			migration := s.Migrations[migrationID]
			var refusal error
			if migration == nil {
				refusal = problem{"la migration a été supprimée"}
			} else if err := e.groupCutoverCheck(migration); err != nil {
				refusal = err
			} else if err := e.ready("cutover"); err != nil {
				refusal = err
			}
			key := "group-schedule|" + schedule.ID + "|" + migrationID
			if refusal == nil {
				job := e.start(s, migration, "cutover", key, "scheduler", now)
				schedule.JobIDs = append(schedule.JobIDs, job.ID)
				continue
			}
			job := &Job{ID: rand.Text(), MigrationID: migrationID, Kind: "cutover", State: "failed", StartedAt: now, FinishedAt: &now, FailureCode: "SCHEDULE_PREFLIGHT", Failure: refusal.Error()}
			job.record(now, "scheduler", "check_cutover", "failed")
			job.Events[len(job.Events)-1].Code = job.FailureCode
			job.Events[len(job.Events)-1].Message = job.Failure
			s.Jobs[job.ID] = job
			schedule.JobIDs = append(schedule.JobIDs, job.ID)
		}
		schedule.State = "triggered"
		s.Audit = append(s.Audit, Event{At: now, Actor: "controller", Step: schedule.ID, Action: "group_cutover_triggered"})
	}
}

func refreshGroupScheduleStates(s *state, now time.Time) {
	for _, schedule := range s.GroupSchedules {
		if schedule.State != "triggered" || len(schedule.JobIDs) == 0 {
			continue
		}
		terminal, succeeded, failed := 0, 0, 0
		for _, id := range schedule.JobIDs {
			job := s.Jobs[id]
			if job == nil {
				terminal++
				failed++
				continue
			}
			switch job.State {
			case "succeeded":
				terminal++
				succeeded++
			case "failed":
				terminal++
				failed++
			}
		}
		if terminal != len(schedule.JobIDs) {
			continue
		}
		switch {
		case failed == 0:
			schedule.State = "completed"
		case succeeded == 0:
			schedule.State = "failed"
		default:
			schedule.State = "partial_failure"
		}
		action := "group_cutover_completed"
		if schedule.State == "failed" || schedule.State == "partial_failure" {
			action = "group_cutover_failed"
		}
		s.Audit = append(s.Audit, Event{At: now, Actor: "controller", Step: schedule.ID, Action: action})
	}
}
