package controller

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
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
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve01/network" && r.URL.Query().Get("type") == "any_bridge" {
			_, _ = w.Write([]byte(`{"data":[{"iface":"vmbr0","active":1},{"iface":"vmbr1","active":false}]}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve01/storage" {
			_, _ = w.Write([]byte(`{"data":[{"storage":"fast","type":"lvmthin","active":1,"avail":85899345920},{"storage":"local","type":"dir","active":1}]}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api2/json/nodes/pve01/qemu" ||
			r.Header.Get("Authorization") != "PVEAPIToken=operator@pve!migration=secret" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		posts.Add(1)
		expected := map[string]string{"vmid": "127", "name": "windows", "cores": "2", "memory": "4096", "start": "0", "onboot": "0"}
		if r.PostForm.Get("vmid") == "128" {
			expected["vmid"] = "128"
			expected["net0"] = "virtio,bridge=vmbr0,link_down=1"
		}
		if r.PostForm.Get("vmid") == "129" {
			expected["vmid"] = "129"
			expected["bios"] = "ovmf"
			expected["machine"] = "q35"
			expected["boot"] = "order=sata0"
			expected["sata0"] = "fast:72,format=raw"
			expected["efidisk0"] = "fast:1,format=raw,efitype=4m,pre-enrolled-keys=0"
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
	vm.Node, vm.ID, vm.Bridge = "pve01", 129, ""
	vm.Storage, vm.DiskGiB = "fast", 72
	if got, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm); err != nil || got != task {
		t.Fatalf("createProxmoxVM with disk = %q, %v", got, err)
	}
	for _, invalid := range []struct {
		storage string
		size    int
	}{{"", 72}, {"fast", 0}, {"fast", 80}, {"local", 72}, {"fast:72", 72}} {
		vm.Storage, vm.DiskGiB = invalid.storage, invalid.size
		if _, err := createProxmoxVM(t.Context(), server.Client(), server.URL, credentials, vm); err == nil {
			t.Fatalf("invalid disk accepted: %+v", invalid)
		}
	}
	if got := posts.Load(); got != 3 {
		t.Fatalf("unexpected number of creation requests: %d", got)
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
