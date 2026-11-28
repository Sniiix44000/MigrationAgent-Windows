package controller

import (
	"cmp"
	"mime"
	"net/http"
	"slices"
	"time"
)

type migrationReport struct {
	Version     int                `json:"version"`
	GeneratedAt time.Time          `json:"generatedAt"`
	Simulation  bool               `json:"simulation"`
	Migration   Migration          `json:"migration"`
	Operations  []Job              `json:"operations"`
	Audit       []Event            `json:"audit"`
	Workflows   map[string][]Phase `json:"workflows"`
}

func (e *Engine) downloadMigrationReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	report := migrationReport{
		Version: 1, GeneratedAt: time.Now().UTC(), Simulation: e.simulation,
		Operations: []Job{}, Audit: []Event{}, Workflows: map[string][]Phase{},
	}
	err := e.store.View(r.Context(), func(s *state) error {
		m := s.Migrations[id]
		if m == nil {
			return errMissing
		}
		report.Migration = *m
		report.Migration.Procedures = Procedures{}
		report.Migration.Inventory = nil
		for _, job := range s.Jobs {
			if job.MigrationID != id {
				continue
			}
			item := *job
			item.WindowsProfileID = ""
			item.Metrics.Inventory = nil
			report.Operations = append(report.Operations, item)
			report.Workflows[item.Kind] = workflows[item.Kind]
		}
		for _, event := range s.Audit {
			if event.Step == id {
				report.Audit = append(report.Audit, event)
			}
		}
		return nil
	})
	if err != nil {
		sendError(w, err)
		return
	}
	slices.SortFunc(report.Operations, func(a, b Job) int {
		if order := a.StartedAt.Compare(b.StartedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "migration-" + id + ".json"}))
	respond(w, http.StatusOK, report)
}
