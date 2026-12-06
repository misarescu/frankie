package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
	"github.com/misarescu/frankie/roles"
)

const triageDefinition = `
name: triage
version: 1
steps:
  - id: triage
    agent: {role: triage}
`

func triageSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	w, err := config.ParseWorkflow([]byte(triageDefinition))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveTriageRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: config.ApplyRoleDefaults(w, rs), Roles: rs, Source: "built-in", BaseSHA: "base"}
}

// triageInput is the issue as the scheduler hands it to triage. The fixture's
// Activities match the issue input exactly, so it carries no candidates here;
// the recorded history (TestRecordTriageHistories) has them.
func triageInput(t *testing.T) TriageInput {
	t.Helper()
	return TriageInput{Issue: testInput, Snapshot: triageSnapshot(t), Fallback: "feature"}
}

// triageFixture is the Interpret fixture plus the triage's own Activities.
type triageFixture struct {
	*interpretFixture
	started bool
	outcome *activities.TriageOutcome
	verdict string // what FinishTriage answers
}

func newTriageFixture(t *testing.T, opts ...func(*interpretFixture)) *triageFixture {
	t.Helper()
	f := &triageFixture{interpretFixture: newInterpretFixture(t, opts...)}
	var a *activities.Activities
	f.env.OnActivity(a.StartTriage, mock.Anything, mock.Anything, mock.Anything).Return(func(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
		f.started = true
		return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
	})
	f.env.OnActivity(a.FinishTriage, mock.Anything, mock.Anything).Return(func(_ context.Context, out activities.TriageOutcome) (string, error) {
		f.outcome = &out
		return f.verdict, nil
	})
	return f
}

func (f *triageFixture) run(t *testing.T, in TriageInput) TriageResult {
	t.Helper()
	f.env.ExecuteWorkflow(Triage, in)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var out TriageResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	if !f.started || f.outcome == nil || out.RunID != testRun.RunID {
		t.Fatalf("started %v, outcome %+v, result %+v", f.started, f.outcome, out)
	}
	return out
}

// M21 (D270): triage runs as a read-only agent step on its own role, can be
// asked and steered, and its result goes to FinishTriage with the fallback.
func TestTriageRunsTheTriageRole(t *testing.T) {
	f := newTriageFixture(t)
	out := f.run(t, triageInput(t))
	if !out.Succeeded || out.Reason != "" {
		t.Fatalf("result = %+v", out)
	}
	if f.stepIDs() != "triage/1" || len(f.sessions) != 1 {
		t.Fatalf("steps %s, sessions %d", f.stepIDs(), len(f.sessions))
	}
	s := f.sessions[0].Step
	if s.Role != "triage" || s.Contract != config.ContractTriagePick || s.Harness != "antigravity" || !s.AskHuman || s.SystemPrompt == "" {
		t.Errorf("session step = %+v", s)
	}
	if !f.outcome.Succeeded || f.outcome.Result == "" || f.outcome.IssueID != testInput.IssueID || f.outcome.RunID != testRun.RunID || f.outcome.Fallback != "feature" {
		t.Errorf("outcome = %+v", f.outcome)
	}
	if ok, seen := f.ended["sr-triage-1"]; !seen || !ok {
		t.Error("the triage step was not ended as succeeded")
	}
}

func TestTriageFailures(t *testing.T) {
	t.Run("the session fails", func(t *testing.T) {
		f := newTriageFixture(t, func(f *interpretFixture) { f.sessionStatus = "failed" })
		f.verdict = "agent session failed: stopped"
		out := f.run(t, triageInput(t))
		if out.Succeeded || f.outcome.Succeeded || !strings.Contains(f.outcome.Reason, "stopped") || out.Reason != f.verdict || f.outcome.Fallback != "feature" {
			t.Fatalf("result %+v, outcome %+v", out, f.outcome)
		}
	})
	t.Run("the result is not a pick", func(t *testing.T) {
		f := newTriageFixture(t)
		f.verdict = "the triage result is not a usable pick: unknown field"
		if out := f.run(t, triageInput(t)); out.Succeeded || out.Reason != f.verdict {
			t.Fatalf("result = %+v", out)
		}
	})
	t.Run("an invalid configuration runs nothing and still ends the triage", func(t *testing.T) {
		f := newTriageFixture(t)
		f.verdict = "x"
		in := triageInput(t)
		in.Snapshot = snapshot.Snapshot{Error: ".factory/roles/triage.yaml: bad"}
		f.run(t, in)
		if len(f.sessions) != 0 || f.outcome.Succeeded || f.outcome.Reason != ".factory/roles/triage.yaml: bad" || f.outcome.Fallback != "feature" {
			t.Fatalf("sessions %d, outcome %+v", len(f.sessions), f.outcome)
		}
	})
}

func TestTriageReplaysRecordedHistories(t *testing.T) {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(Triage)
	if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/triage_pick_recorded.json"); err != nil {
		t.Fatal(err)
	}
}
