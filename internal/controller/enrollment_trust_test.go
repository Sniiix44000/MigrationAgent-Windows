package controller

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"migrationagent-windows/internal/enrollment"
)

func TestEnrollmentProvisionsControllerTrust(t *testing.T) {
	store := new(MemoryStore)
	runner := new(recordingRunner)
	engine := NewEngine(store, runner, false)
	const origin = "https://controller.example"
	if err := engine.SetAgentOrigin(origin); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	trustPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	if err := engine.SetAgentTrustPEM(trustPEM); err != nil {
		t.Fatal(err)
	}
	accounts := map[string]Account{"admin": {Password: "test-password-admin", Role: "admin"}}
	handler := NewHandler(engine, accounts, false)
	migration := fromJSON[Migration](t, request(t, handler, "POST", "/v1/migrations", migrationBody, "", "admin", http.StatusCreated))
	path := "/v1/migrations/" + migration.ID + "/agent-enrollment"
	manual := fromJSON[enrollment.Configuration](t, request(t, handler, "POST", path, "", "", "admin", http.StatusCreated))
	if manual.Origin != origin || manual.TrustPEM != trustPEM {
		t.Fatal("manual enrollment did not include the configured origin and trust")
	}
	request(t, handler, "DELETE", path, "", "", "admin", http.StatusOK)
	request(t, handler, "POST", "/v1/migrations/"+migration.ID+"/jobs",
		`{"kind":"deploy","credentials":{"username":"lab-account","password":"lab-password"}}`,
		"deploy", "admin", http.StatusAccepted)
	for range 3 {
		if worked, err := engine.work(context.Background()); err != nil || !worked {
			t.Fatalf("deployment did not reach enrollment verification: %v", err)
		}
	}
	setup := runner.calls[2].Enrollment
	if setup == nil || setup.Origin != origin || setup.TrustPEM != trustPEM {
		t.Fatal("deployment enrollment did not include the configured origin and trust")
	}
}
