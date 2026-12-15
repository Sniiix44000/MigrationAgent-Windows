package controller

import (
	"net/http"
	"testing"
)

func TestOperationReadinessUsesRoleAndCurrentMigrationState(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, true)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Migrations["m"] = &Migration{ID: "m", Name: "Serveur", BudgetSeconds: 30}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e, map[string]Account{
		"replicate": {Password: "test-password-replicate", Role: "replicate"},
		"cutover":   {Password: "test-password-cutover", Role: "cutover"},
		"deploy":    {Password: "test-password-deploy", Role: "deploy"},
	}, false)
	type report struct {
		Operations []operationReadiness `json:"operations"`
	}
	got := fromJSON[report](t, request(t, h, http.MethodGet, "/v1/migrations/m/readiness", "", "", "replicate", 200))
	if len(got.Operations) != 2 || got.Operations[0].Kind != "precopy" || got.Operations[0].Issue != "" || got.Operations[1].Kind != "rehearsal" || got.Operations[1].Issue == "" {
		t.Fatalf("unexpected: %+v", got)
	}
	got = fromJSON[report](t, request(t, h, http.MethodGet, "/v1/migrations/m/readiness", "", "", "cutover", 200))
	if len(got.Operations) != 1 || got.Operations[0].Kind != "cutover" || got.Operations[0].Issue == "" {
		t.Fatalf("unexpected: %+v", got)
	}
	request(t, h, http.MethodGet, "/v1/migrations/m/readiness", "", "", "deploy", 403)
	request(t, h, http.MethodGet, "/v1/migrations/missing/readiness", "", "", "replicate", 404)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Migrations["m"].Generation = &Generation{}
		s.Migrations["m"].LastRehearsal = &Rehearsal{Seconds: 20}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got = fromJSON[report](t, request(t, h, http.MethodGet, "/v1/migrations/m/readiness", "", "", "cutover", 200))
	if got.Operations[0].Issue != "" {
		t.Fatalf("unexpected: %+v", got)
	}
}
