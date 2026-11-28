package controller

import (
	"net/http"
	"strconv"
	"testing"
)

func TestAuditPagination(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, false)
	h := NewHandler(e, map[string]Account{"reader": {Password: "test-password-reader", Role: "observe"}}, false)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Migrations["a"] = &Migration{ID: "a", Name: "Serveur A"}
		s.Audit = append(s.Audit, Event{Step: "a", Action: "migration_created"}, Event{Step: "a", Action: "migration_updated"},
			Event{Step: "b", Action: "migration_created"}, Event{Step: "a", Action: "migration_updated"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	request(t, h, http.MethodGet, "/v1/audit", "", "", "", 401)
	path := "/v1/audit?limit=2&migration=a"
	first := fromJSON[auditPage](t, request(t, h, http.MethodGet, path, "", "", "reader", 200))
	if len(first.Entries) != 2 || first.NextBefore == 0 || first.Entries[0].MigrationName != "Serveur A" {
		t.Fatalf("first page: %+v", first)
	}
	if err := store.Update(t.Context(), func(s *state) error {
		s.Audit = append(s.Audit, Event{Step: "a", Action: "agent_enrolled"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second := fromJSON[auditPage](t, request(t, h, http.MethodGet, path+"&before="+strconv.Itoa(first.NextBefore), "", "", "reader", 200))
	if len(second.Entries) != 1 || second.Entries[0].Action != "migration_created" || second.NextBefore != 0 {
		t.Fatalf("second page: %+v", second)
	}
	request(t, h, http.MethodGet, "/v1/audit?limit=101", "", "", "reader", 409)
}
