package activities

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

func (f *rolloutFixture) end(t *testing.T, req EndFlagRolloutRequest) {
	t.Helper()
	for range 2 { // a retry is harmless
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.EndFlagRollout, req); err != nil {
			t.Fatalf("EndFlagRollout: %v", err)
		}
	}
}

// M13, D161: a rollout that stopped short holds the flag with the reason, ends
// the step in flight and fails the run; the flag keeps its state.
func TestEndFlagRolloutHoldsTheFlag(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	flagID := uuid.MustParse(in.FlagID)
	if _, err := f.a.Store.SetFlagState(t.Context(), flagID, domain.RolloutInternal, 0); err != nil {
		t.Fatal(err)
	}
	s := f.flagStep(in, started, 1) // test-pool, no gate
	s.StepRunID = f.openStep(t, s)

	f.end(t, EndFlagRolloutRequest{FlagID: in.FlagID, RunID: started.RunID, StepRunID: s.StepRunID, Status: domain.ExecFailed,
		HeldReason: "step test-pool: the flag was rolled back"})

	fl, _ := f.a.Store.GetFlagByID(t.Context(), flagID)
	if fl.State != domain.RolloutInternal || fl.HeldReason != "step test-pool: the flag was rolled back" {
		t.Errorf("flag = %+v, want internal and held", fl)
	}
	run, _ := f.a.Store.GetRun(t.Context(), uuid.MustParse(started.RunID))
	if run.Status != domain.ExecFailed {
		t.Errorf("run = %s, want failed", run.Status)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(s.StepRunID))
	if step.Status != domain.ExecFailed {
		t.Errorf("step = %s, want failed", step.Status)
	}
}

// A rollout that reached its last step succeeds and holds nothing; a canceled
// one is canceled.
func TestEndFlagRolloutSucceededAndCanceled(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	f.end(t, EndFlagRolloutRequest{FlagID: in.FlagID, RunID: started.RunID, Status: domain.ExecSucceeded})
	run, _ := f.a.Store.GetRun(t.Context(), uuid.MustParse(started.RunID))
	fl, _ := f.a.Store.GetFlagByID(t.Context(), uuid.MustParse(in.FlagID))
	if run.Status != domain.ExecSucceeded || fl.HeldReason != "" {
		t.Errorf("run = %s, flag = %+v", run.Status, fl)
	}

	// A new execution, canceled while waiting.
	run2, err := f.a.Store.CreateRun(t.Context(), store.NewRun{FlagID: uuid.MustParse(in.FlagID), WorkflowSnapshot: json.RawMessage(`{}`),
		WorkflowVersion: "flag-rollout", TemporalWorkflowID: "flag/gc/new-ui", TemporalRunID: "second"})
	if err != nil {
		t.Fatal(err)
	}
	f.end(t, EndFlagRolloutRequest{FlagID: in.FlagID, RunID: run2.ID.String(), Status: domain.ExecCanceled, HeldReason: "step internal: canceled while waiting for a human decision"})
	if run2, _ = f.a.Store.GetRun(t.Context(), run2.ID); run2.Status != domain.ExecCanceled {
		t.Errorf("run = %s, want canceled", run2.Status)
	}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EndFlagRollout, EndFlagRolloutRequest{FlagID: in.FlagID, RunID: "nope", Status: domain.ExecFailed}); err == nil {
		t.Error("a bad run id was accepted")
	}
}
