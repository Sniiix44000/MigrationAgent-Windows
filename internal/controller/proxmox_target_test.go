package controller

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxmoxTargetReservation(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, false)
	if err := e.SetWindowsProfileKey([]byte(base64.StdEncoding.EncodeToString(make([]byte, 32)))); err != nil {
		t.Fatal(err)
	}
	var diskMoved, stopped atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			status := "running"
			if stopped.Load() {
				status = "stopped"
			}
			_, _ = w.Write([]byte(`{"data":[{"type":"qemu","vmid":127,"node":"pve01","status":"` + status + `"}]}`))
		case "/api2/json/nodes/pve01/storage":
			_, _ = w.Write([]byte(`{"data":[{"storage":"lvm","active":1}]}`))
		case "/api2/json/nodes/pve01/qemu/127/config":
			if r.Method != http.MethodGet || r.URL.Query().Get("current") != "1" {
				t.Error("expected a read of the current VM configuration")
			}
			slot := "scsi0"
			if diskMoved.Load() {
				slot = "scsi3"
			}
			_, _ = w.Write([]byte(`{"data":{"net2":"virtio=00:11:22:33:44:55,bridge=vmbr1","net0":"virtio=00:11:22:33:44:56,bridge=vmbr0,tag=20,link_down=1","cores":2,"` + slot + `":"lvm:vm-127-disk-0,size=72G","scsi1":"other:vm-127-disk-1","scsi2":"lvm:vm-128-disk-0","sata0":"lvm:vm-127-disk-2,media=cdrom","unused0":"lvm:vm-127-disk-3","efidisk0":"lvm:vm-127-disk-4"}}`))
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
	networkPath := "/v1/connections/cluster/nodes/pve01/vms/127/network"
	request(t, h, http.MethodGet, networkPath, "", "", "replicator", 403)
	request(t, h, http.MethodGet, strings.Replace(networkPath, "/127/", "/99/", 1), "", "", "admin", 409)
	preview := fromJSON[[]proxmoxNIC](t, request(t, h, http.MethodGet, networkPath, "", "", "admin", 200))
	if len(preview) != 2 || preview[0].Bridge != "vmbr0" || !preview[0].LinkDown {
		t.Fatalf("unexpected network preview: %+v", preview)
	}
	disksPath := "/v1/connections/cluster/nodes/pve01/vms/127/disks"
	request(t, h, http.MethodGet, disksPath+"?storage=lvm", "", "", "replicator", 403)
	request(t, h, http.MethodGet, disksPath, "", "", "admin", 409)
	disks := fromJSON[[]proxmoxDisk](t, request(t, h, http.MethodGet, disksPath+"?storage=lvm", "", "", "admin", 200))
	if len(disks) != 1 || disks[0] != (proxmoxDisk{Slot: "scsi0", Volume: "lvm:vm-127-disk-0"}) {
		t.Fatalf("unexpected disk preview: %+v", disks)
	}
	empty := fromJSON[[]proxmoxDisk](t, request(t, h, http.MethodGet, disksPath+"?storage=empty", "", "", "admin", 200))
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected empty disk inventory: %+v", empty)
	}
	request(t, h, http.MethodPost, "/v1/migrations", body, "", "replicator", 403)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(body, "pve01", "pve02", 1), "", "admin", 409)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(body, "lvm", "missing", 1), "", "admin", 409)
	withDisk := strings.Replace(body, `"vmId":127`, `"vmId":127,"disk":{"slot":"scsi0","volume":"lvm:vm-127-disk-0"}`, 1)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(withDisk, "vm-127-disk", "vm-128-disk", 1), "", "admin", 409)
	request(t, h, http.MethodPost, "/v1/migrations", strings.Replace(withDisk, "scsi0", "scsi3", 1), "", "admin", 409)
	m := fromJSON[Migration](t, request(t, h, http.MethodPost, "/v1/migrations", withDisk, "", "admin", 201))
	if m.ProxmoxTarget == nil || m.ProxmoxTarget.VMID != 127 ||
		m.ProxmoxTarget.Disk != (proxmoxDisk{Slot: "scsi0", Volume: "lvm:vm-127-disk-0"}) {
		t.Fatalf("target not saved: %+v", m.ProxmoxTarget)
	}
	report := fromJSON[proxmoxTargetReport](t, request(t, h, http.MethodGet, "/v1/migrations/"+m.ID+"/target", "", "", "replicator", 200))
	if report.TargetName != m.Target || report.ConnectionID != "cluster" || report.VM == nil || report.VM.ID != "127" {
		t.Fatalf("unexpected adapter target identity: %+v", report)
	}
	if report.NetworkIssue != "" || report.Network == nil || len(*report.Network) != 2 {
		t.Fatalf("network missing from target report: %+v", report)
	}
	nics := *report.Network
	if report.DiskIssue != "" || report.SelectedDisk != m.ProxmoxTarget.Disk || report.Disks == nil || len(*report.Disks) != 1 ||
		(*report.Disks)[0] != (proxmoxDisk{Slot: "scsi0", Volume: "lvm:vm-127-disk-0"}) {
		t.Fatalf("unexpected adapter disks: %+v", report)
	}
	if report.DiskSizes["scsi0"] != 72 << 30 {
		t.Fatalf("configured disk size missing: %+v", report.DiskSizes)
	}
	if nics[0] != (proxmoxNIC{ID: "net0", Bridge: "vmbr0", VLAN: "20", LinkDown: true}) ||
		nics[1] != (proxmoxNIC{ID: "net2", Bridge: "vmbr1"}) {
		t.Fatalf("unexpected network interfaces: %+v", nics)
	}
	other := strings.NewReplacer("windows", "other", "pve/127", "other-label").Replace(body)
	request(t, h, http.MethodPost, "/v1/migrations", other, "", "admin", 409)
	request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, strings.Replace(body, "pve01", "pve02", 1), "", "admin", 409)
	request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, strings.Replace(withDisk, "scsi0", "scsi3", 1), "", "admin", 409)
	updated := fromJSON[Migration](t, request(t, h, http.MethodPut, "/v1/migrations/"+m.ID, migrationBody, "", "replicator", 200))
	if updated.ProxmoxTarget == nil || *updated.ProxmoxTarget != *m.ProxmoxTarget {
		t.Fatal("editing through existing API discarded the target")
	}
	stopped.Store(true)
	op := Operation{Migration: m, Phase: "preflight"}
	if err := e.checkLinkedTarget(t.Context(), op); err != nil {
		t.Fatalf("preflight with original disk: %v", err)
	}
	diskMoved.Store(true)
	report = fromJSON[proxmoxTargetReport](t, request(t, h, http.MethodGet, "/v1/migrations/"+m.ID+"/target", "", "", "replicator", 200))
	if report.DiskIssue == "" || report.SelectedDisk != m.ProxmoxTarget.Disk || report.Disks == nil ||
		len(*report.Disks) != 1 || (*report.Disks)[0].Slot != "scsi3" {
		t.Fatalf("report did not distinguish the registered disk from the current slot: %+v", report)
	}
	for _, phase := range []string{"preflight", "check_cutover"} {
		op.Phase = phase
		if err := e.checkLinkedTarget(t.Context(), op); err == nil || !strings.Contains(err.Error(), "emplacement") {
			t.Fatalf("%s with moved disk: %v", phase, err)
		}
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

func TestReadHookMetricsRequiresLinkedDiskConfirmation(t *testing.T) {
	disk := proxmoxDisk{Slot: "sata0", Volume: "lvm:vm-127-disk-0"}
	op := Operation{Migration: Migration{ProxmoxTarget: &ProxmoxTarget{Disk: disk}}}
	for _, phase := range []string{"preflight", "check_cutover"} {
		op.Phase = phase
		for _, output := range []string{
			"",
			`{"estimatedDowntimeMillis":2000}`,
			`{"verifiedTargetDisk":{"slot":"sata1","volume":"lvm:vm-127-disk-0"}}`,
			`{"verifiedTargetDisk":{"slot":"sata0","volume":"lvm:vm-127-disk-1"}}`,
		} {
			if _, err := readHookMetrics(op, []byte(output)); err != hookFailure("disk_unconfirmed") {
				t.Fatalf("%s accepted unconfirmed disk in %q: %v", phase, output, err)
			}
		}
		metrics, err := readHookMetrics(op, []byte(`{"verifiedTargetDisk":{"slot":"sata0","volume":"lvm:vm-127-disk-0"},"estimatedDowntimeMillis":2000}`))
		if err != nil || metrics.EstimatedDowntimeMillis != 2000 {
			t.Fatalf("%s rejected confirmed disk or lost hook metrics: %+v, %v", phase, metrics, err)
		}
	}
	op.Phase = "verify"
	if _, err := readHookMetrics(op, []byte(`{}`)); err != nil {
		t.Fatalf("verification should not require a preflight receipt: %v", err)
	}
	op.Phase = "preflight"
	op.Migration.ProxmoxTarget.Disk = proxmoxDisk{}
	if _, err := readHookMetrics(op, nil); err != nil {
		t.Fatalf("legacy target without explicit disk: %v", err)
	}
}
