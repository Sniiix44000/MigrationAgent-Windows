package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const migrationBody = `{"name":"Labo","source":"windows","target":"pve/127","storage":"lvm","budgetSeconds":1200,"intervalMinutes":0}`

func request(t *testing.T, h http.Handler, method, path, body, key, user string, code int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if user != "" {
		r.SetBasicAuth(user, "test-password-"+user)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("%s %s: got %d, want %d, body %s", method, path, w.Code, code, w.Body.String())
	}
	return w
}

func fromJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func runQueued(t *testing.T, e *Engine) {
	t.Helper()
	for range 20 {
		worked, err := e.work(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("workflow did not reach a stable state")
}

func TestCutoverWorkflow(t *testing.T) {
	e := NewEngine(new(MemoryStore), Simulator{}, true)
	h := NewHandler(e, nil, true)
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "", 201))
	path := "/v1/migrations/" + m.ID + "/jobs"
	start := func(kind, key string, code int) *httptest.ResponseRecorder {
		return request(t, h, "POST", path, `{"kind":"`+kind+`"}`, key, "", code)
	}
	decide := func(id, step, action string, code int) {
		request(t, h, "POST", "/v1/jobs/"+id+"/decision", `{"step":"`+step+`","action":"`+action+`"}`, "", "", code)
	}
	start("cutover", "too-early", 409)
	copy := fromJSON[Job](t, start("precopy", "copy", 202))
	if duplicate := fromJSON[Job](t, start("precopy", "copy", 202)); duplicate.ID != copy.ID {
		t.Fatal("duplicate request changed job ID")
	}
	start("precopy", "other", 409)
	runQueued(t, e)
	rehearsal := fromJSON[Job](t, start("rehearsal", "rehearsal", 202))
	runQueued(t, e)
	decide(rehearsal.ID, "validate_rehearsal", "confirm", 200)
	runQueued(t, e)
	cut := fromJSON[Job](t, start("cutover", "cutover", 202))
	if cut.State != "queued" || cut.StartedAt.IsZero() {
		t.Fatal("cutover did not immediately start clock and queue readiness checks")
	}
	runQueued(t, e)
	decide(cut.ID, "fence_source", "confirm", 200)
	decide(cut.ID, "fence_source", "confirm", 409)
	runQueued(t, e)
	decide(cut.ID, "validate_service", "confirm", 200)
	decide(cut.ID, "open_traffic", "abort", 409)
	decide(cut.ID, "open_traffic", "confirm", 200)
	start("rollback", "rollback-after-writes", 409)
	data := fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	target := data.Migrations[0]
	if !target.ProductionOnTarget || !target.SourceFenced || target.ActiveJob != "" || !target.Generation.Final ||
		target.Generation.Metrics.SHA256 == "" || data.Jobs[0].FinishedAt == nil {
		t.Fatalf("invalid completed migration: %+v", target)
	}
}

func TestRecoveryAndRoles(t *testing.T) {
	ctx := context.Background()
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, true)
	h := NewHandler(e, map[string]Account{
		"reader":     {Password: "test-password-reader", Role: "observe"},
		"replicator": {Password: "test-password-replicator", Role: "replicate"},
	}, false)
	request(t, h, "GET", "/v1/dashboard", "", "", "", 401)
	request(t, h, "POST", "/v1/migrations", migrationBody, "", "reader", 403)
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "replicator", 201))
	path := "/v1/migrations/" + m.ID + "/jobs"
	request(t, h, "POST", path, `{"kind":"cutover"}`, "cutover", "replicator", 403)
	job := fromJSON[Job](t, request(t, h, "POST", path, `{"kind":"precopy"}`, "copy", "replicator", 202))
	if err := store.Update(ctx, func(s *state) error { s.Jobs[job.ID].State = "running"; return nil }); err != nil {
		t.Fatal(err)
	}
	restarted := NewEngine(store, Simulator{}, true)
	if err := restarted.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	h = NewHandler(restarted, nil, true)
	runQueued(t, restarted)
	data := fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	if data.Jobs[0].State != "reconcile" || data.Jobs[0].FailureCode != "CONTROLLER_INTERRUPTED" {
		t.Fatal("interrupted operation was silently replayed")
	}
	request(t, h, "POST", "/v1/jobs/"+job.ID+"/decision", `{"step":"preflight","action":"retry"}`, "", "", 200)
	runQueued(t, restarted)
	data = fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	if data.Jobs[0].State != "succeeded" || data.Jobs[0].FinishedAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatal("explicit recovery did not finish")
	}
}

type expensiveRunner struct{ Simulator }

func (s expensiveRunner) Run(ctx context.Context, op Operation) (Metrics, error) {
	if op.Phase == "check_cutover" {
		return Metrics{EstimatedDowntimeMillis: 5000}, nil
	}
	return s.Simulator.Run(ctx, op)
}

func TestCutoverBudgetBlocksBeforeFencing(t *testing.T) {
	ctx := context.Background()
	e := NewEngine(new(MemoryStore), expensiveRunner{}, true)
	now := time.Now().UTC()
	m := &Migration{ID: "lab", BudgetSeconds: 4, Generation: &Generation{At: now}, LastRehearsal: &Rehearsal{At: now, Seconds: 2}}
	var jobID string
	if err := e.store.Update(ctx, func(s *state) error {
		s.Migrations[m.ID] = m
		jobID = e.start(s, m, "cutover", "test", "test", now).ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runQueued(t, e)
	if err := e.store.View(ctx, func(s *state) error {
		m := s.Migrations["lab"]
		j := s.Jobs[jobID]
		if m.SourceFenced || m.ActiveJob != "" || j.State != "failed" || j.Step != 0 || j.FailureCode != "CUTOVER_BUDGET_EXCEEDED" {
			t.Fatalf("invalid budget rejection: %+v, %+v", m, j)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type recordingRunner struct {
	Simulator
	failFirst string
	calls     []Operation
}

func (s *recordingRunner) Run(ctx context.Context, op Operation) (Metrics, error) {
	s.calls = append(s.calls, op)
	if s.failFirst == op.Phase {
		s.failFirst = ""
		return Metrics{}, errors.New("test interruption")
	}
	return s.Simulator.Run(ctx, op)
}

func TestTransferRetryRetainsCaptureAndJobID(t *testing.T) {
	runner := &recordingRunner{failFirst: "transfer"}
	e := NewEngine(new(MemoryStore), runner, true)
	h := NewHandler(e, nil, true)
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "", 201))
	j := fromJSON[Job](t, request(t, h, "POST", "/v1/migrations/"+m.ID+"/jobs", `{"kind":"precopy"}`, "copy", "", 202))
	runQueued(t, e)
	dashboard := fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	if dashboard.Jobs[0].State != "reconcile" || dashboard.Migrations[0].ActiveJob != j.ID {
		t.Fatal("failed transfer must retain its capture and stay active for reconciliation")
	}
	request(t, h, "POST", "/v1/jobs/"+j.ID+"/decision", `{"step":"transfer","action":"retry"}`, "", "", 200)
	runQueued(t, e)
	dashboard = fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	if dashboard.Jobs[0].State != "succeeded" || dashboard.Migrations[0].Generation.CaptureAndTransferMillis <= 0 {
		t.Fatal("retry did not publish the verified generation and source-phase duration")
	}
	if dashboard.Jobs[0].FailureCode != "" || !slices.ContainsFunc(dashboard.Jobs[0].Events, func(event Event) bool {
		return event.Step == "transfer" && event.Action == "interrupted" && event.Code == "PHASE_FAILED" && event.Message != ""
	}) {
		t.Fatal("the completed job must retain the original failure only in its history")
	}
	log := request(t, h, "GET", "/v1/jobs/"+j.ID+"/log", "", "", "", 200).Body.String()
	if !strings.Contains(log, "[PHASE_FAILED]") || strings.Contains(log, "test interruption") {
		t.Fatal("the exported journal must preserve the public failure code without exposing the adapter error")
	}
	captures, transfers := 0, 0
	for _, op := range runner.calls {
		if op.JobID != j.ID {
			t.Fatal("retry changed the job ID")
		}
		switch op.Phase {
		case "capture":
			captures++
		case "transfer":
			transfers++
		}
	}
	if captures != 1 || transfers != 2 {
		t.Fatalf("capture calls=%d, transfer calls=%d", captures, transfers)
	}
}

func TestAbortedRehearsalStopsTheTestVMBeforeRelease(t *testing.T) {
	runner := &recordingRunner{}
	e := NewEngine(new(MemoryStore), runner, true)
	h := NewHandler(e, nil, true)
	m := fromJSON[Migration](t, request(t, h, "POST", "/v1/migrations", migrationBody, "", "", 201))
	path := "/v1/migrations/" + m.ID + "/jobs"
	request(t, h, "POST", path, `{"kind":"precopy"}`, "copy", "", 202)
	runQueued(t, e)
	j := fromJSON[Job](t, request(t, h, "POST", path, `{"kind":"rehearsal"}`, "rehearsal", "", 202))
	runQueued(t, e)
	cancelled := fromJSON[Job](t, request(t, h, "POST", "/v1/jobs/"+j.ID+"/decision",
		`{"step":"validate_rehearsal","action":"abort"}`, "", "", 200))
	if cancelled.State != "queued" || !cancelled.CancelAfterCleanup {
		t.Fatal("operator cancellation did not queue cleanup")
	}
	runQueued(t, e)
	dashboard := fromJSON[Dashboard](t, request(t, h, "GET", "/v1/dashboard", "", "", "", 200))
	index := slices.IndexFunc(dashboard.Jobs, func(job *Job) bool { return job.ID == j.ID })
	if index < 0 || dashboard.Jobs[index].State != "failed" || dashboard.Migrations[0].ActiveJob != "" || dashboard.Migrations[0].LastRehearsal != nil ||
		runner.calls[len(runner.calls)-1].Phase != "stop_rehearsal" {
		t.Fatal("the cancellation must stop the test VM before releasing the migration")
	}
}
