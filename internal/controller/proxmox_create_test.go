package controller

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestReadProxmoxNodes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes" ||
			r.Header.Get("Authorization") != "PVEAPIToken=operator@pve!migration=secret" {
			t.Error("unexpected request for cluster nodes")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
			{"node":"pve02","status":"online"},{"node":"pve03","status":"offline"},
			{"node":"pve01","status":"online"},{"node":"pve02","status":"online"},
			{"node":"../pve04","status":"online"}
		]}`))
	}))
	defer server.Close()

	credentials := Credentials{Username: "operator@pve!migration", Password: "secret"}
	nodes, err := readProxmoxNodes(t.Context(), server.Client(), server.URL, credentials)
	if err != nil || !slices.Equal(nodes, []string{"pve01", "pve02"}) {
		t.Fatalf("readProxmoxNodes = %v, %v", nodes, err)
	}
}

func TestCreateProxmoxVM(t *testing.T) {
	const task = "UPID:pve01:00000001:00000001:00000001:qmcreate:127:operator@pve!migration:"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve01/network" && r.URL.Query().Get("type") == "any_bridge" {
			_, _ = w.Write([]byte(`{"data":[{"iface":"vmbr0","active":1},{"iface":"vmbr1","active":false}]}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api2/json/nodes/pve01/qemu" ||
			r.Header.Get("Authorization") != "PVEAPIToken=operator@pve!migration=secret" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		expected := map[string]string{"vmid": "127", "name": "windows", "cores": "2", "memory": "4096", "start": "0", "onboot": "0"}
		if r.PostForm.Get("vmid") == "128" {
			expected["vmid"] = "128"
			expected["net0"] = "virtio,bridge=vmbr0,link_down=1"
		}
		if len(r.PostForm) != len(expected) {
			t.Errorf("unexpected VM configuration: %v", r.PostForm)
		}
		for key, value := range expected {
			if r.PostForm.Get(key) != value {
				t.Errorf("%s = %q, want %q", key, r.PostForm.Get(key), value)
			}
		}
		respond(w, http.StatusOK, map[string]string{"data": task})
	}))
	defer server.Close()

	vm := proxmoxVMInput{Node: "pve01", ID: 127, Name: "windows", Cores: 2, Memory: 4096}
	credentials := Credentials{Username: "operator@pve!migration", Password: "secret"}
	got, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm)
	if err != nil || got != task {
		t.Fatalf("createProxmoxVM = %q, %v", got, err)
	}
	vm.ID, vm.Bridge = 128, "vmbr0"
	if got, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm); err != nil || got != task {
		t.Fatalf("createProxmoxVM with bridge = %q, %v", got, err)
	}
	for _, bridge := range []string{"vmbr1", "vmbr0,link_down=0"} {
		vm.Bridge = bridge
		if _, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm); err == nil {
			t.Fatalf("invalid or inactive bridge accepted: %s", bridge)
		}
	}
	vm.Node = "../pve01"
	if _, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm); err == nil {
		t.Fatal("invalid node accepted")
	}
}

func TestReadProxmoxTaskStatus(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		want           proxmoxTaskStatus
		wantError      bool
	}{
		{"running", `{"data":{"status":"running"}}`, proxmoxTaskStatus{Status: "running"}, false},
		{"success", `{"data":{"status":"stopped","exitstatus":"OK"}}`, proxmoxTaskStatus{Status: "stopped", Result: "OK"}, false},
		{"failed", `{"data":{"status":"stopped","exitstatus":"ERROR"}}`, proxmoxTaskStatus{Status: "stopped", Result: "ERROR"}, false},
		{"missing result", `{"data":{"status":"stopped"}}`, proxmoxTaskStatus{}, true},
		{"missing status", `{"data":{}}`, proxmoxTaskStatus{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const task = "UPID:pve01:task"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes/pve01/tasks/"+task+"/status" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.response))
			}))
			defer server.Close()
			got, err := readProxmoxTaskStatus(t.Context(), server.Client(), server.URL, Credentials{}, "pve01", task)
			if (err != nil) != tc.wantError || got != tc.want {
				t.Fatalf("readProxmoxTaskStatus = %+v, %v, want %+v, error=%t", got, err, tc.want, tc.wantError)
			}
		})
	}
}
