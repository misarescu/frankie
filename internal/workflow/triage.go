package workflow

import (
	"fmt"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// TriageInput is the issue to triage and what the triage executes, fixed when
// it starts (invariant 4): snapshot.ResolveTriage's triage@1. The issue's
// TriageCandidates are the workflows it chooses among.
type TriageInput struct {
	Issue    activities.IssueRunInput
	Snapshot snapshot.Snapshot
	// Fallback is the workflow the issue runs when the triage fails.
	Fallback string
}

// TriageResult is how a triage ended. Succeeded means a workflow was picked.
type TriageResult struct {
	RunID     string
	Succeeded bool
	Reason    string
}

// Triage runs the triage role on an issue about to start (D220, D270): the
// triage's one agent step runs like any agent step of Interpret (a read-only
// session that people can steer or abort, and in which the agent can ask
// them), and its result, the workflow it picks with a reason, is recorded on
// the issue, where the scheduler reads it. The issue keeps its status. Whatever
// else happens, the issue is left able to run: a failed triage records the
// workflow the issue would have run without it.
func Triage(ctx workflow.Context, in TriageInput) (TriageResult, error) {
	var a *activities.Activities
	var run activities.StartRunResult
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartTriage, in.Issue, in.Snapshot).Get(ctx, &run); err != nil {
		return TriageResult{}, err
	}
	outcome := activities.TriageOutcome{IssueID: in.Issue.IssueID, RunID: run.RunID, Fallback: in.Fallback}
	switch steps := in.Snapshot.Workflow.Steps; {
	case in.Snapshot.Error != "":
		outcome.Reason = in.Snapshot.Error
	case len(steps) != 1 || steps[0].Agent == nil:
		outcome.Reason = fmt.Sprintf("triage %s must be one agent step", in.Snapshot.Version())
	default:
		it := &interpreter{in: InterpretInput{Issue: in.Issue, Snapshot: in.Snapshot}, run: run, attempts: map[string]int{}, loops: map[string]int{}}
		session, stepRunID, reason := it.agentSession(ctx, steps[0])
		if stepRunID != "" {
			it.finishStep(ctx, stepRunID, reason == "")
		}
		outcome.Succeeded, outcome.Reason, outcome.Result = reason == "", reason, session.Result
	}

	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	var reason string
	if err := workflow.ExecuteActivity(cleanup, a.FinishTriage, outcome).Get(cleanup, &reason); err != nil {
		return TriageResult{RunID: run.RunID, Reason: outcome.Reason}, err
	}
	return TriageResult{RunID: run.RunID, Succeeded: reason == "", Reason: reason}, nil
}
