package controller

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMigrationReportIncludesOnlyRequestedHistory(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, true)
	h := NewHandler(e, map[string]Account{"reader": {Password: "test-password-reader", Role: "observe"}}, false)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Migrations["a"] = &Migration{ID: "a", Procedures: Procedures{Fence: "private runbook"}, Inventory: &InventorySummary{}}
		s.Jobs["late"] = &Job{ID: "late", MigrationID: "a", StartedAt: time.Unix(20, 0), WindowsProfileID: "private profile"}
		s.Jobs["early"] = &Job{ID: "early", MigrationID: "a", Kind: "precopy", StartedAt: time.Unix(10, 0), Metrics: Metrics{BytesSent: 10}}
		s.Jobs["elsewhere"] = &Job{ID: "elsewhere", MigrationID: "b"}
		s.Audit = []Event{{Step: "a", Action: "migration_created"}, {Step: "b", Action: "migration_updated"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := "/v1/migrations/a/report"
	request(t, h, http.MethodGet, path, "", "", "", 401)
	w := request(t, h, http.MethodGet, path, "", "", "reader", 200)
	result := fromJSON[migrationReport](t, w)
	if result.Version != 1 || !result.Simulation || len(result.Operations) != 2 ||
		result.Operations[0].ID != "early" || result.Operations[0].Metrics.BytesSent != 10 ||
		len(result.Audit) != 1 || result.Migration.Inventory != nil || result.Workflows["precopy"] == nil {
		t.Fatalf("report = %+v", result)
	}
	for _, forbidden := range []string{"elsewhere", "private runbook", "private profile"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Errorf("report contains %q", forbidden)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Disposition"), "migration-a.json") {
		t.Fatalf("unexpected response headers: %v", w.Header())
	}
}
