package controller

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProxmoxTargetReservation(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, false)
	if err := e.SetWindowsProfileKey([]byte(base64.StdEncoding.EncodeToString(make([]byte, 32)))); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			_, _ = w.Write([]byte(`{"data":[{"type":"qemu","vmid":127,"node":"pve01","status":"running"}]}`))
		case "/api2/json/nodes/pve01/storage":
			_, _ = w.Write([]byte(`{"data":[{"storage":"lvm","active":1}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	previous := hypervisorClient
	hypervisorClient = server.Client()
	t.Cleanup(func() { hypervisorClient = previous })
	h := NewHandler(e, map[string]Account{
		"admin":      {Password: "test-password-admin", Role: "admin"},
		"replicator": {Password: "test-password-replicator", Role: "replicate"},
	}, false)
	sealed, err := e.sealConnectionCredentials("cluster", &Credentials{Username: "test@pve!inventory", Password: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(t.Context(), func(s *state) error {
		s.Connections = append(s.Connections, storedConnection{
			hypervisorConnection: hypervisorConnection{ID: "cluster", Platform: "proxmox", HasCredentials: true, Endpoint: server.URL},
			SealedCredentials:    sealed,
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := strings.TrimSuffix(migrationBody, "}") + `,"proxmoxTarget":{"connectionId":"cluster","node":"pve01","vmId":127}}`
	request(t, h, http.MethodPost, "/v1/migrations", body, "", "replicator", 403)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(body, "pve01", "pve02", 1), "", "admin", 409)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(body, "lvm", "missing", 1), "", "admin", 409)
	m := fromJSON[Migration](t, request(t, h, http.MethodPost, "/v1/migrations", body, "", "admin", 201))
	if m.ProxmoxTarget == nil || m.ProxmoxTarget.VMID != 127 {
		t.Fatalf("target not saved: %+v", m.ProxmoxTarget)
	}
	other := strings.NewReplacer("windows", "other", "pve/127", "other-label").Replace(body)
	request(t, h, http.MethodPost, "/v1/migrations", other, "", "admin", 409)
	request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, strings.Replace(body, "pve01", "pve02", 1), "", "admin", 409)
	updated := fromJSON[Migration](t, request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, migrationBody, "", "replicator", 200))
	if updated.ProxmoxTarget == nil || *updated.ProxmoxTarget != *m.ProxmoxTarget {
		t.Fatal("editing through existing API discarded the target")
	}
}

func TestInspectProxmoxTarget(t *testing.T) {
	for _, tc := range []struct {
		name, node, vmStatus, storage string
		wantIssues                    int
	}{
		{"ready", "pve01", "stopped", "local", 0},
		{"moved", "pve02", "stopped", "local", 1},
		{"running and storage absent", "pve01", "running", "removed", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api2/json/cluster/resources":
					_, _ = w.Write([]byte(`{"data":[{"type":"qemu","vmid":127,"node":"` + tc.node + `","status":"` + tc.vmStatus + `"}]}`))
				case "/api2/json/nodes/pve01/storage":
					if tc.node != "pve01" {
						t.Error("storage queried after detecting a moved VM")
					}
					_, _ = w.Write([]byte(`{"data":[{"storage":"local","active":1,"avail":2048}]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			target := ProxmoxTarget{ConnectionID: "cluster", Node: "pve01", VMID: 127}
			report, err := inspectProxmoxTarget(t.Context(), server.Client(), server.URL, Credentials{Username: "test@pve!inventory"}, target, tc.storage)
			if err != nil || len(report.Issues) != tc.wantIssues || report.VM == nil || report.VM.Node != tc.node {
				t.Fatalf("inspection = %+v, %v", report, err)
			}
			if tc.wantIssues == 0 && (report.Storage == nil || report.Storage.Free == nil || *report.Storage.Free != 2048) {
				t.Fatalf("storage not inspected: %+v", report.Storage)
			}
		})
	}
}

func TestLinkedTargetBlocksPrecopyBeforeAdapter(t *testing.T) {
	store := new(MemoryStore)
	runner := new(recordingRunner)
	e := NewEngine(store, runner, false)
	if err := store.Update(t.Context(), func(s *state) error {
		m := &Migration{ID: "migration", ProxmoxTarget: &ProxmoxTarget{ConnectionID: "missing", Node: "pve01", VMID: 127}}
		s.Migrations[m.ID] = m
		e.start(s, m, "precopy", "key", "test", time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runQueued(t, e)
	if len(runner.calls) != 0 {
		t.Fatal("the site adapter must not run when target verification fails")
	}
	if err := store.View(t.Context(), func(s *state) error {
		for _, job := range s.Jobs {
			if job.State != "failed" || job.FailureCode != "PROXMOX_TARGET_CHECK_FAILED" {
				t.Fatalf("job was not stopped at preflight: %+v", job)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
