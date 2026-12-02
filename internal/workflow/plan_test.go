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

const planDefinition = `
name: plan
version: 1
steps:
  - id: plan
    agent: {role: planner}
`

func planSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	w, err := config.ParseWorkflow([]byte(planDefinition))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolvePlanRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base"}
}

// planFixture is the Interpret fixture plus the planning's own Activities.
type planFixture struct {
	*interpretFixture
	started bool
	outcome *activities.PlanOutcome
	verdict string // what FinishPlan answers
}

func newPlanFixture(t *testing.T, opts ...func(*interpretFixture)) *planFixture {
	t.Helper()
	f := &planFixture{interpretFixture: newInterpretFixture(t, opts...)}
	var a *activities.Activities
	f.env.OnActivity(a.StartPlan, mock.Anything, testInput, mock.Anything).Return(func(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
		f.started = true
		return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
	})
	f.env.OnActivity(a.FinishPlan, mock.Anything, mock.Anything).Return(func(_ context.Context, out activities.PlanOutcome) (string, error) {
		f.outcome = &out
		return f.verdict, nil
	})
	return f
}

func (f *planFixture) run(t *testing.T, snap snapshot.Snapshot) PlanResult {
	t.Helper()
	f.env.ExecuteWorkflow(Plan, PlanInput{Issue: testInput, Snapshot: snap})
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var out PlanResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	if !f.started || f.outcome == nil || out.RunID != testRun.RunID {
		t.Fatalf("started %v, outcome %+v, result %+v", f.started, f.outcome, out)
	}
	return out
}

// D178: the planner runs as a read-only agent step, can be asked and steered,
// and its result goes to FinishPlan.
func TestPlanRunsThePlanner(t *testing.T) {
	f := newPlanFixture(t)
	out := f.run(t, planSnapshot(t))
	if !out.Succeeded || out.Reason != "" {
		t.Fatalf("result = %+v", out)
	}
	if f.stepIDs() != "plan/1" || len(f.sessions) != 1 {
		t.Fatalf("steps %s, sessions %d", f.stepIDs(), len(f.sessions))
	}
	s := f.sessions[0].Step
	if s.Role != "planner" || s.Contract != config.ContractIssueBreakdown || !s.AskHuman || s.SystemPrompt == "" {
		t.Errorf("session step = %+v", s)
	}
	if !f.outcome.Succeeded || f.outcome.Result == "" || f.outcome.IssueID != testInput.IssueID || f.outcome.RunID != testRun.RunID {
		t.Errorf("outcome = %+v", f.outcome)
	}
	if ok, seen := f.ended["sr-plan-1"]; !seen || !ok {
		t.Error("the plan step was not ended as succeeded")
	}
}

func TestPlanFailures(t *testing.T) {
	t.Run("the session fails", func(t *testing.T) {
		f := newPlanFixture(t, func(f *interpretFixture) { f.sessionStatus = "failed" })
		f.verdict = "agent session failed: stopped"
		out := f.run(t, planSnapshot(t))
		if out.Succeeded || f.outcome.Succeeded || !strings.Contains(f.outcome.Reason, "stopped") || out.Reason != f.verdict {
			t.Fatalf("result %+v, outcome %+v", out, f.outcome)
		}
	})
	t.Run("the result is not a breakdown", func(t *testing.T) {
		f := newPlanFixture(t)
		f.verdict = "the planner's result is not an issue breakdown: unknown field"
		if out := f.run(t, planSnapshot(t)); out.Succeeded || out.Reason != f.verdict {
			t.Fatalf("result = %+v", out)
		}
	})
	t.Run("an invalid configuration runs nothing", func(t *testing.T) {
		f := newPlanFixture(t)
		f.verdict = "x"
		f.run(t, snapshot.Snapshot{Error: ".factory/roles/planner.yaml: bad"})
		if len(f.sessions) != 0 || f.outcome.Succeeded || f.outcome.Reason != ".factory/roles/planner.yaml: bad" {
			t.Fatalf("sessions %d, outcome %+v", len(f.sessions), f.outcome)
		}
	})
}

// The breakdown of an epic (D178) and the split of a story (D198) replay on the
// same workflow: a split only changes the planner's input, not the workflow.
func TestPlanReplaysRecordedHistories(t *testing.T) {
	for _, file := range []string{"plan_proposal_recorded.json", "plan_split_recorded.json"} {
		t.Run(file, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(Plan)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+file); err != nil {
				t.Fatal(err)
			}
		})
	}
}
