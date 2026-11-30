package controller

import (
	"net/http"
	"strconv"
)

type auditEntry struct {
	Event
	MigrationName string `json:"migrationName,omitempty"`
	GroupName     string `json:"groupName,omitempty"`
}

type auditPage struct {
	Entries    []auditEntry `json:"entries"`
	NextBefore int          `json:"nextBefore,omitempty"`
}

func (e *Engine) readAudit(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit, before := 30, -1
	var err error
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			sendError(w, problem{"la taille de page doit être comprise entre 1 et 100"})
			return
		}
	}
	if query.Has("before") {
		before, err = strconv.Atoi(query.Get("before"))
		if err != nil || before < 1 {
			sendError(w, problem{"curseur du journal invalide"})
			return
		}
	}
	migration, action := query.Get("migration"), query.Get("action")
	page := auditPage{Entries: make([]auditEntry, 0, limit)}
	err = e.store.View(r.Context(), func(s *state) error {
		end := len(s.Audit)
		if before >= 0 {
			end = min(end, before)
		}
		for i := end - 1; i >= 0; i-- {
			event := s.Audit[i]
			if (migration != "" && (event.Step != migration || s.Migrations[event.Step] == nil)) ||
				(action != "" && event.Action != action) {
				continue
			}
			if len(page.Entries) == limit {
				page.NextBefore = i + 1
				break
			}
			entry := auditEntry{Event: event}
			if m := s.Migrations[event.Step]; m != nil {
				entry.MigrationName = m.Name
			}
			if group := s.Groups[event.Step]; group != nil {
				entry.GroupName = group.Name
			} else if schedule := s.GroupSchedules[event.Step]; schedule != nil {
				if group := s.Groups[schedule.GroupID]; group != nil {
					entry.GroupName = group.Name
				}
			}
			page.Entries = append(page.Entries, entry)
		}
		return nil
	})
	if err != nil {
		sendError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, http.StatusOK, page)
}
