package store

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// M20, D252: the Verify pages read a run's evidence and finding counts, spend
// and newest agent run for many runs at once; a run without any has zeros.
func TestVerifyRunStats(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	busy := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerSchedule)
	idle := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)

	run, err := s.CreateRun(ctx, NewRun{VerifyRunID: busy.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "verify", TemporalWorkflowID: "verify/" + busy.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "verify", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddStepRunUsage(ctx, sr.ID, domain.Usage{CostUSD: 0.5}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.EvidenceKind{domain.EvidenceScreenshot, domain.EvidenceLog} {
		if _, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: busy.ID, ObjectKey: "verify/x/" + uuid.NewString(), Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: busy.ID, Fingerprint: "f1", Title: "t", Action: domain.FindingOpened}); err != nil {
		t.Fatal(err)
	}

	got, err := s.VerifyRunStats(ctx, []uuid.UUID{busy.ID, idle.ID, uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("stats for %d runs, want the 2 that exist: %+v", len(got), got)
	}
	if want := (VerifyRunStat{Evidence: 2, Findings: 1, CostUSD: 0.5, RunID: run.ID}); got[busy.ID] != want {
		t.Errorf("busy run = %+v, want %+v", got[busy.ID], want)
	}
	if got[idle.ID] != (VerifyRunStat{}) {
		t.Errorf("idle run = %+v, want zeros", got[idle.ID])
	}
	one, err := s.GetRunSummary(ctx, run.ID)
	if err != nil || one.VerifyRunID == nil || *one.VerifyRunID != busy.ID || one.VerifyTarget != "staging" {
		t.Errorf("GetRunSummary = %+v, %v; want the Verify run and its target", one, err)
	}
	if none, err := s.VerifyRunStats(ctx, nil); err != nil || len(none) != 0 {
		t.Errorf("no ids = %v, %v", none, err)
	}
}
