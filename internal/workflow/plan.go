package workflow

import (
	"fmt"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// PlanInput is the epic to plan and what the planning executes, fixed when it
// starts (invariant 4): snapshot.ResolvePlan's plan@1.
type PlanInput struct {
	Issue    activities.IssueRunInput
	Snapshot snapshot.Snapshot
}

// PlanResult is how a planning ended. Succeeded means a breakdown waits on the
// epic for a person's decision.
type PlanResult struct {
	RunID     string
	Succeeded bool
	Reason    string
}

// Plan runs the planner on an epic a person asked to plan (D178): the plan's
// one agent step runs like any agent step of Interpret (a read-only session
// that people can steer or abort, and in which the agent can ask them), and its
// result, a breakdown into stories and tasks, is recorded on the epic for a
// person to edit and approve. The epic keeps its status. Anything else fails
// the run, with the reason.
func Plan(ctx workflow.Context, in PlanInput) (PlanResult, error) {
	var a *activities.Activities
	var run activities.StartRunResult
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartPlan, in.Issue, in.Snapshot).Get(ctx, &run); err != nil {
		return PlanResult{}, err
	}
	// Planning to split an issue is told by its input (D198), not its type
	// (D214); passing it on adds no command, so recorded histories replay.
	outcome := activities.PlanOutcome{IssueID: in.Issue.IssueID, RunID: run.RunID, Split: len(in.Issue.SplitRepos) > 0}
	switch steps := in.Snapshot.Workflow.Steps; {
	case in.Snapshot.Error != "":
		outcome.Reason = in.Snapshot.Error
	case len(steps) != 1 || steps[0].Agent == nil:
		outcome.Reason = fmt.Sprintf("planning %s must be one agent step", in.Snapshot.Version())
	default:
		it := &interpreter{in: InterpretInput(in), run: run, attempts: map[string]int{}, loops: map[string]int{}}
		session, stepRunID, reason := it.agentSession(ctx, steps[0])
		if stepRunID != "" {
			it.finishStep(ctx, stepRunID, reason == "")
		}
		outcome.Succeeded, outcome.Reason, outcome.Result = reason == "", reason, session.Result
	}

	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	var reason string
	if err := workflow.ExecuteActivity(cleanup, a.FinishPlan, outcome).Get(cleanup, &reason); err != nil {
		return PlanResult{RunID: run.RunID, Reason: outcome.Reason}, err
	}
	return PlanResult{RunID: run.RunID, Succeeded: reason == "", Reason: reason}, nil
}
