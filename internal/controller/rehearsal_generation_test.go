package controller

import (
	"testing"
	"time"
)

func TestNewPrecopyInvalidatesPreviousRehearsal(t *testing.T) {
	m := &Migration{Generation: &Generation{JobID: "old"}, LastRehearsal: &Rehearsal{Seconds: 10}, BudgetSeconds: 30}
	j := &Job{ID: "new", Kind: "precopy", Step: len(workflows["precopy"])}
	j.enter(m, time.Now().UTC())
	if m.Generation == nil || m.Generation.JobID != "new" || m.LastRehearsal != nil {
		t.Fatalf("unexpected generation or rehearsal: %+v", m)
	}
	if permitted(m, "cutover") == nil {
		t.Fatal("cutover must require a new rehearsal")
	}
}
