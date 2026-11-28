package controller

import (
	"net/http"
	"strings"
	"testing"
)

func TestProxmoxTargetReservation(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, false)
	h := NewHandler(e, map[string]Account{
		"admin":      {Password: "test-password-admin", Role: "admin"},
		"replicator": {Password: "test-password-replicator", Role: "replicate"},
	}, false)
	if err := store.Update(t.Context(), func(s *state) error {
		s.Connections = append(s.Connections, storedConnection{
			hypervisorConnection: hypervisorConnection{ID: "cluster", Platform: "proxmox", HasCredentials: true},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := strings.TrimSuffix(migrationBody, "}") + `,"proxmoxTarget":{"connectionId":"cluster","node":"pve01","vmId":127}}`
	request(t, h, http.MethodPost, "/v1/migrations", body, "", "replicator", 403)
	m := fromJSON[Migration](t, request(t, h, http.MethodPost, "/v1/migrations", body, "", "admin", 201))
	if m.ProxmoxTarget == nil || m.ProxmoxTarget.VMID != 127 {
		t.Fatalf("target not saved: %+v", m.ProxmoxTarget)
	}
	other := strings.NewReplacer("pve01", "pve02", "windows", "other", "pve/127", "other-label").Replace(body)
	request(t, h, http.MethodPost, "/v1/migrations", other, "", "admin", 409)
	request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, strings.Replace(body, "pve01", "pve02", 1), "", "admin", 409)
	updated := fromJSON[Migration](t, request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, migrationBody, "", "replicator", 200))
	if updated.ProxmoxTarget == nil || *updated.ProxmoxTarget != *m.ProxmoxTarget {
		t.Fatal("editing through existing API discarded the target")
	}
}
