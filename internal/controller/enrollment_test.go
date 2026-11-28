package controller

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"migrationagent-windows/internal/enrollment"
)

func TestEnrollmentVerificationResumesWithoutWindowsCredentials(t *testing.T) {
	ctx := context.Background()
	store := new(MemoryStore)
	runner := new(recordingRunner)
	e := NewEngine(store, runner, false)
	const origin = "https://controller.example"
	if err := e.SetAgentOrigin(origin); err != nil {
		t.Fatal(err)
	}
	tlsServer := httptest.NewTLSServer(nil)
	defer tlsServer.Close()
	trustPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw}))
	if err := e.SetAgentTrustPEM(trustPEM); err != nil {
		t.Fatal(err)
	}
	accounts := map[string]Account{"admin": {Password: "test-password-admin", Role: "admin"}}
	h := NewHandler(e, accounts, false)
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "admin", http.StatusCreated))
	enrollmentPath := "/v1/migrations/" + m.ID + "/agent-enrollment"
	manual := fromJSON[enrollment.Configuration](t, request(t, h, "POST", enrollmentPath, "", "", "admin", http.StatusCreated))
	if manual.TrustPEM != trustPEM {
		t.Fatal("downloaded enrollment configuration did not contain the configured certificate")
	}
	request(t, h, "DELETE", enrollmentPath, "", "", "admin", http.StatusOK)
	job := fromJSON[Job](t, request(t, h, "POST", "/v1/migrations/"+m.ID+"/jobs",
		`{"kind":"deploy","credentials":{"username":"lab-account","password":"lab-password"}}`, "deploy", "admin", http.StatusAccepted))
	for range 3 {
		if worked, err := e.work(ctx); err != nil || !worked {
			t.Fatalf("deployment did not reach enrollment verification: %v", err)
		}
	}
	setup := runner.calls[2].Enrollment
	if setup == nil || setup.Origin != origin || setup.TrustPEM != trustPEM {
		t.Fatal("installer was not given an enrollment configuration")
	}
	if err := store.Update(ctx, func(s *state) error {
		s.Jobs[job.ID].State = "running"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	resumedRunner := new(recordingRunner)
	restarted := NewEngine(store, resumedRunner, false)
	if err := restarted.SetAgentOrigin(origin); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	h = NewHandler(restarted, accounts, false)
	identity := enrollment.Secret()
	report := fmt.Sprintf(`{"migrationId":%q,"identity":%q,"inventory":{"schemaVersion":1,"host":{"windowsCaption":"Windows Server 2025"},"disks":[{"number":0,"size":85899345920}],"partitions":[{"diskNumber":0,"number":1,"isEfi":true}],"volumes":[{"driveLetter":"C","fileSystem":"NTFS"}],"networkAdapters":[{"addresses":["192.0.2.20"]}]}}`, m.ID, identity)
	r := httptest.NewRequest(http.MethodPost, enrollment.ReportPath, strings.NewReader(report))
	r.Header.Set("Authorization", "Bearer "+setup.Code)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("enrollment report returned %d", w.Code)
	}

	path := "/v1/jobs/" + job.ID + "/decision"
	request(t, h, "POST", path, `{"step":"verify_enrollment","action":"retry"}`, "", "admin", http.StatusOK)
	runQueued(t, restarted)
	dashboard := fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "admin", http.StatusOK))
	if dashboard.Jobs[0].State != "succeeded" || !dashboard.Migrations[0].AgentReady || len(resumedRunner.calls) != 0 {
		t.Fatal("verification must complete from the agent report without invoking a Windows adapter")
	}
	details := dashboard.Migrations[0].Inventory.Details
	if details == nil || len(details.Disks) != 1 || len(details.Partitions) != 1 || !details.Partitions[0].IsEFI ||
		len(details.Volumes) != 1 || details.Volumes[0].FileSystem != "NTFS" ||
		len(details.NetworkAdapters) != 1 || strings.Join(details.NetworkAdapters[0].Addresses, ",") != "192.0.2.20" {
		t.Fatalf("inventory details did not reach the dashboard: %+v", details)
	}
	exportPath := "/v1/migrations/" + m.ID + "/inventory"
	request(t, h, "GET", exportPath, "", "", "", http.StatusUnauthorized)
	export := request(t, h, "GET", exportPath, "", "", "admin", http.StatusOK)
	download := fromJSON[struct {
		MigrationID string           `json:"migrationId"`
		Inventory   InventorySummary `json:"inventory"`
	}](t, export)
	if download.MigrationID != m.ID || download.Inventory.ObservedAt == nil ||
		download.Inventory.Details == nil || !strings.HasPrefix(export.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatal("inventory download must include the source report and its timestamp")
	}
	log := request(t, h, "GET", "/v1/jobs/"+job.ID+"/log", "", "", "admin", http.StatusOK).Body.String()
	if !strings.Contains(log, "[CONTROLLER_INTERRUPTED]") || strings.Contains(log, identity) || strings.Contains(log, setup.Code) {
		t.Fatal("the journal must retain the interruption without containing enrollment secrets")
	}
}
