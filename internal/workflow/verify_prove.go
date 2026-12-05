package workflow

import (
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// prove runs the verify.prove action (M20, D217, D251): a Verify run on the
// issue's branch, whose feature map the mapper just wrote, walks one journey of
// it. The step passes when that journey passed. When none did, the map goes back
// to its writer with what the verifier saw, as onFail says (a gate's way of
// looping, with the step's own loop count); when Frankie could not run the
// verifier at all, the run fails, because a map cannot be fixed for that.
//
// The Verify run is a child workflow, so the run's history holds its start and
// its end and nothing of what happens inside it; its row, status and report
// live in Postgres like any Verify run's.
func (it *interpreter) prove(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if workflow.GetVersion(ctx, "verify-prove", workflow.DefaultVersion, 1) < 1 {
		return 0, "this run cannot prove a feature map"
	}
	if it.session.Branch == "" || it.session.CommitSHA == "" {
		return 0, "no agent step has pushed a feature map to prove"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return 0, err.Error()
	}
	var input activities.VerifyRunInput
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.StartVerifyProof, it.in.Issue, it.session.Branch).Get(ctx, &input)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "the proof run could not start: " + err.Error()
	}
	child := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            "verify/" + input.VerifyRunID,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		ParentClosePolicy:     enumspb.PARENT_CLOSE_POLICY_TERMINATE,
	})
	var res VerifyRunResult
	if err = workflow.ExecuteChildWorkflow(child, VerifyRun, input).Get(ctx, &res); err != nil {
		// The run's own workflow ends it; one that never started, or was
		// canceled with this run, would leave its target busy.
		cleanup, _ := workflow.NewDisconnectedContext(ctx)
		cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
		_ = workflow.ExecuteActivity(cleanup, it.a.FinishVerifyRun, activities.VerifyFinish{VerifyRunID: input.VerifyRunID,
			Status: domain.VerifyError, Summary: "the proof run did not finish: " + err.Error()}).Get(cleanup, nil)
		it.finishStep(ctx, stepRunID, false)
		return 0, "the proof run did not finish: " + err.Error()
	}
	var proof activities.VerifyProof
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.JudgeVerifyProof, input.VerifyRunID).Get(ctx, &proof)
	it.finishStep(ctx, stepRunID, err == nil && proof.Passed)
	switch {
	case err != nil:
		return 0, "reading the proof run failed: " + err.Error()
	case proof.Passed:
		return pc + 1, ""
	case proof.Error:
		return 0, proof.Summary
	}
	return it.sendBackTo(ctx, s.ID, s.OnFail, "the proof run: "+proof.Summary, fmt.Sprintf("The `%s` step proved your draft map and it failed.\n\n%s", s.ID, proof.Feedback), false)
}
