package workflow

import (
	"fmt"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/workflow/activities"
)

// RevertIssueResult is how a person's revert of a merged issue ended (D228).
type RevertIssueResult struct {
	RunID     string `json:",omitempty"`
	Succeeded bool
	Reason    string `json:",omitempty"`
	// Number is the revert's change request, once one was opened.
	Number int `json:",omitempty"`
}

// RevertIssue takes a merged issue's change request back out of its base
// branch when a person asks (D228). It records a run of the issue whose one
// step makes the revert the way a change set's does (D179): a git-only pod
// commits the inverse of the merge on a new agent branch, a change request is
// opened for it, and it takes the repository's merge queue like any other,
// where the issue's command gates and the repository's CI check it before it
// merges and asks for a release. Once it merged, the change request it took out
// reads reverted. A revert that cannot be made, or does not merge, fails the
// run with the reason; the merged change stays.
func RevertIssue(ctx workflow.Context, in activities.RevertIssueInput) (RevertIssueResult, error) {
	var a *activities.Activities
	var st activities.RevertStarted
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartRevert, in).Get(ctx, &st); err != nil {
		return RevertIssueResult{}, err
	}
	if st.RunID == "" {
		return RevertIssueResult{Reason: st.Refused}, nil
	}
	out := RevertIssueResult{RunID: st.RunID}
	finish := activities.RevertFinish{RunID: st.RunID, StepRunID: st.Request.StepRunID, ChangeRequestID: in.ChangeRequestID, Reason: st.Refused}
	if st.Refused == "" {
		finish.Succeeded, finish.Reason, out.Number = revertThroughQueue(ctx, st.Request)
	}

	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	if err := workflow.ExecuteActivity(cleanup, a.FinishRevert, finish).Get(cleanup, nil); err != nil {
		return out, err
	}
	out.Succeeded, out.Reason = finish.Succeeded, finish.Reason
	return out, nil
}

// revertThroughQueue makes the revert and waits for the merge queue to merge
// it; it says whether it merged, why not, and the revert's change request.
func revertThroughQueue(ctx workflow.Context, req activities.RevertRequest) (bool, string, int) {
	var a *activities.Activities
	var r activities.RevertResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, updateOptions), a.RevertMerged, req).Get(ctx, &r)
	switch {
	case err != nil:
		return false, "the revert could not be made: " + err.Error(), 0
	case r.Outcome == activities.RevertNothing:
		// The base branch no longer holds the change: nothing is left to take out.
		return true, r.Reason, 0
	case r.Outcome != activities.RevertEnqueued:
		return false, r.Reason, 0
	}
	ch := workflow.GetSignalChannel(ctx, MergeQueueOutcomeSignal)
	timer := workflow.NewTimer(ctx, queueOutcomeTimeout)
	for {
		var o QueueOutcome
		received, expired := false, false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(ch, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &o); received = true })
		sel.AddFuture(timer, func(workflow.Future) { expired = true })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		switch {
		case ctx.Err() != nil:
			return false, "canceled while queued", r.Number
		case expired:
			return false, fmt.Sprintf("the merge queue gave no outcome within %s", queueOutcomeTimeout), r.Number
		case !received || o.StepID != req.StepID || o.Attempt != req.Attempt || (o.RunID != "" && o.RunID != req.RunID):
			continue
		case o.Kind == QueueOutcomeMerged:
			return true, "", r.Number
		}
		reason := fmt.Sprintf("the revert's change request #%d %s", r.Number, o.Kind)
		if o.Reason != "" {
			reason += ": " + o.Reason
		}
		return false, reason, r.Number
	}
}
