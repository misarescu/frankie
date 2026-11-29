package activities

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// startRun records the flag and starts the run of its rollout, as the workflow
// does first.
func (f *rolloutFixture) startRun(t *testing.T) (FlagRolloutInput, FlagRolloutStarted) {
	t.Helper()
	f.startRollouts(t)
	in := f.starter.started[0]
	v, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRolloutRun, in)
	if err != nil {
		t.Fatalf("StartFlagRolloutRun: %v", err)
	}
	var started FlagRolloutStarted
	if err := v.Get(&started); err != nil {
		t.Fatal(err)
	}
	return in, started
}

// M13, D161: a rollout is a run of the flag, running, with what it runs with.
func TestStartFlagRolloutRun(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)

	runs, err := f.a.Store.ListFlagRuns(t.Context(), uuid.MustParse(in.FlagID))
	if err != nil || len(runs) != 1 || runs[0].ID.String() != started.RunID {
		t.Fatalf("runs = %+v, %v; started %+v", runs, err, started)
	}
	run := runs[0]
	if run.Status != domain.ExecRunning || run.FlagID.String() != in.FlagID || run.WorkflowVersion != "flag-rollout" || run.TemporalWorkflowID != "default-test-workflow-id" ||
		run.TemporalRunID != "default-test-run-id" || run.IssueID != uuid.Nil {
		t.Errorf("run = %+v", run)
	}
	var snap struct {
		FlagRollout FlagRolloutInput `json:"flagRollout"`
	}
	if err := json.Unmarshal(run.WorkflowSnapshot, &snap); err != nil || snap.FlagRollout.Key != "new-ui" || len(snap.FlagRollout.Stage.Steps) != 4 {
		t.Errorf("snapshot = %s, %v; want the rollout with its stage", run.WorkflowSnapshot, err)
	}

	// A retry of the Activity finds the run of its execution.
	v, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRolloutRun, in)
	var again FlagRolloutStarted
	if err != nil || v.Get(&again) != nil || again != started {
		t.Errorf("retry = %+v, %v; want %+v", again, err, started)
	}
	if runs, _ := f.a.Store.ListFlagRuns(t.Context(), uuid.MustParse(in.FlagID)); len(runs) != 1 {
		t.Errorf("runs after a retry = %d, want 1", len(runs))
	}
}

// A rollout that runs does not wait for anyone, so the flag is not held; a run
// an earlier execution left open is ended, as nothing runs it.
func TestStartFlagRolloutRunResumesAHeldFlag(t *testing.T) {
	f := newRolloutFixture(t)
	f.startRollouts(t)
	in := f.starter.started[0]
	flagID := uuid.MustParse(in.FlagID)
	ctx := t.Context()

	stale, err := f.a.Store.CreateRun(ctx, store.NewRun{FlagID: flagID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "flag-rollout",
		TemporalWorkflowID: "flag/gc/new-ui", TemporalRunID: "an-earlier-execution"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionRun(ctx, stale.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.SetFlagState(ctx, flagID, domain.RolloutTestPool, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.HoldFlag(ctx, flagID, "step percentage-25: rejected by mihai"); err != nil {
		t.Fatal(err)
	}

	in.From = 2
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRolloutRun, in); err != nil {
		t.Fatalf("StartFlagRolloutRun: %v", err)
	}
	fl, err := f.a.Store.GetFlagByID(ctx, flagID)
	if err != nil || fl.HeldReason != "" || fl.State != domain.RolloutTestPool {
		t.Errorf("flag = %+v, %v; want the state kept and the hold cleared", fl, err)
	}
	runs, _ := f.a.Store.ListFlagRuns(ctx, flagID)
	if len(runs) != 2 || runs[0].Status != domain.ExecRunning || runs[1].ID != stale.ID || runs[1].Status != domain.ExecCanceled {
		t.Errorf("runs = %+v, want the new one running and the stale one canceled", runs)
	}
}
