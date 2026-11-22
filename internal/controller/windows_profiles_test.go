package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

func TestWindowsProfileSurvivesControllerRestart(t *testing.T) {
	ctx := context.Background()
	store := new(MemoryStore)
	key := []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{21}, 32)))
	accounts := map[string]Account{
		"admin":   {Password: "test-password-admin", Role: "admin"},
		"deploy":  {Password: "test-password-deploy", Role: "deploy"},
		"observe": {Password: "test-password-observe", Role: "observe"},
	}
	e := NewEngine(store, Simulator{}, false)
	if err := e.SetWindowsProfileKey(key); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e, accounts, false)
	const create = `{"name":"Labo","username":"labo-admin","password":"example-only-secret","makeDefault":true}`
	request(t, h, "POST", "/v1/windows-profiles", create, "", "deploy", 403)
	profileResponse := request(t, h, "POST", "/v1/windows-profiles", create, "", "admin", 201)
	profile := fromJSON[windowsProfile](t, profileResponse)
	request(t, h, "GET", "/v1/windows-profiles", "", "", "observe", 403)
	list := request(t, h, "GET", "/v1/windows-profiles", "", "", "deploy", 200)
	if strings.Contains(profileResponse.Body.String(), "password") || strings.Contains(list.Body.String(), "sealedPassword") ||
		strings.Contains(list.Body.String(), "example-only-secret") || bytes.Contains(store.data, []byte("example-only-secret")) {
		t.Fatal("profile API or persisted state contains a clear secret")
	}
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "admin", 201))
	job := fromJSON[Job](t, request(t, h, "POST", "/v1/migrations/"+m.ID+"/jobs",
		`{"kind":"deploy","windowsProfileId":"default"}`, "profile-job", "deploy", 202))
	if job.WindowsProfileID != profile.ID {
		t.Fatal("job did not retain the selected profile reference")
	}
	if err := store.Update(ctx, func(s *state) error {
		s.Jobs[job.ID].State = "running"
		s.DefaultWindowsProfile = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runner := new(recordingRunner)
	restarted := NewEngine(store, runner, false)
	if err := restarted.SetWindowsProfileKey(key); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	resumed := NewHandler(restarted, accounts, false)
	request(t, resumed, "POST", "/v1/jobs/"+job.ID+"/decision",
		`{"step":"check_agent_access","action":"retry"}`, "", "deploy", 200)
	runQueued(t, restarted)
	if len(runner.calls) != 4 {
		t.Fatalf("expected four phases after restart, got %d", len(runner.calls))
	}
	for _, call := range runner.calls {
		if call.Credentials == nil || call.Credentials.Username != "labo-admin" || call.Credentials.Password != "example-only-secret" {
			t.Fatal("resumed deployment did not use the profile selected at launch")
		}
	}
}
