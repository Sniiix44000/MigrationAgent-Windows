package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

func TestReadProxmoxVMs(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api2/json/cluster/resources?type=vm" ||
			r.Header.Get("Authorization") != "PVEAPIToken=monitor@pve!inventory=test-secret" {
			t.Error("unexpected Proxmox request")
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"data":[{"vmid":127,"type":"qemu","name":"Windows","node":"pve01","status":"running"},{"vmid":108,"type":"lxc"}]}`)
	}))
	defer server.Close()
	items, err := readProxmoxVMs(context.Background(), server.Client(), server.URL, Credentials{Username: "monitor@pve!inventory", Password: "test-secret"})
	want := []hypervisorVM{{ID: "127", Name: "Windows", Node: "pve01", Status: "running"}}
	if err != nil || !reflect.DeepEqual(items, want) {
		t.Fatalf("inventory = %+v, error = %v", items, err)
	}
}

func TestReadVMwareVMs(t *testing.T) {
	for _, tc := range []struct {
		name, sessionPath, vmPath, sessionResult, vmResult string
		rejectLogin                                        bool
	}{
		{"modern", "/api/session", "/api/vcenter/vm", `"session-id"`, `[{"vm":"vm-42","name":"Windows","power_state":"POWERED_ON"}]`, false},
		{"legacy", "/rest/com/vmware/cis/session", "/rest/vcenter/vm", `{"value":"session-id"}`, `{"value":[{"vm":"vm-42","name":"Windows","power_state":"POWERED_ON"}]}`, false},
		{"rejected", "/api/session", "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan string, 8)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.Method + " " + r.URL.Path
				switch {
				case r.Method == http.MethodPost && r.URL.Path == tc.sessionPath:
					user, password, ok := r.BasicAuth()
					if !ok || user != "monitor@example" || password != "test-secret" || tc.rejectLogin {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, tc.sessionResult)
				case r.Method == http.MethodGet && r.URL.Path == tc.vmPath && r.Header.Get("vmware-api-session-id") == "session-id":
					fmt.Fprint(w, tc.vmResult)
				case r.Method == http.MethodDelete && r.URL.Path == tc.sessionPath && r.Header.Get("vmware-api-session-id") == "session-id":
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			items, err := readVMwareVMs(context.Background(), server.Client(), server.URL, Credentials{Username: "monitor@example", Password: "test-secret"})
			server.Close()
			close(calls)
			var got []string
			for call := range calls {
				got = append(got, call)
			}
			if tc.rejectLogin {
				if err == nil || !slices.Equal(got, []string{"POST /api/session"}) {
					t.Fatalf("calls = %v, error = %v", got, err)
				}
				return
			}
			want := []hypervisorVM{{ID: "vm-42", Name: "Windows", Status: "POWERED_ON"}}
			expected := []string{"POST " + tc.sessionPath, "GET " + tc.vmPath, "DELETE " + tc.sessionPath}
			if tc.name == "legacy" {
				expected = append([]string{"POST /api/session"}, expected...)
			}
			if err != nil || !reflect.DeepEqual(items, want) || !slices.Equal(got, expected) {
				t.Fatalf("inventory = %+v, calls = %v, error = %v", items, got, err)
			}
		})
	}
}
