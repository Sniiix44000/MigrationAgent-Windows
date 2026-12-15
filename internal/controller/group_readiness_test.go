package controller

import (
	"net/http"
	"testing"
)

func TestGroupReadinessReportsMembersAndScheduledConflicts(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, true)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Migrations["ready"] = &Migration{ID: "ready", Name: "Prête", Generation: &Generation{}, LastRehearsal: &Rehearsal{Seconds: 10}, BudgetSeconds: 30}
		s.Migrations["pending"] = &Migration{ID: "pending", Name: "En attente"}
		s.Groups = map[string]*MigrationGroup{"group": {ID: "group", MigrationIDs: []string{"ready", "pending", "missing"}}}
		s.GroupSchedules = map[string]*GroupSchedule{"existing": {State: "scheduled", MigrationIDs: []string{"ready"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e, map[string]Account{"operator": {Password: "test-password-operator", Role: "cutover"}, "reader": {Password: "test-password-reader", Role: "replicate"}}, false)
	request(t, h, http.MethodGet, "/v1/groups/group/readiness", "", "", "reader", 403)
	result := fromJSON[struct {
		Members []groupReadinessMember `json:"members"`
		Issues  []string               `json:"issues"`
	}](t, request(t, h, http.MethodGet, "/v1/groups/group/readiness", "", "", "operator", 200))
	if len(result.Members) != 3 || result.Members[0].Issue != "" || result.Members[1].Issue == "" || result.Members[2].Issue == "" || len(result.Issues) != 1 {
		t.Fatalf("unexpected readiness: %+v", result)
	}
	request(t, h, http.MethodGet, "/v1/groups/absent/readiness", "", "", "operator", 404)
}
