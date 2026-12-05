package workflow

import (
	"cmp"
	"fmt"
	"strings"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// jointResubmitLimit bounds how often a change request whose change set was
// released because another member failed takes its place in the set again,
// before the run gives up on waiting for the others.
const jointResubmitLimit = 10

// enqueueJoint hands the run's change request to the change set it is a member
// of and waits for the set's outcome (D191, D199): the sub-issues of one story
// that are joined by `together` dependencies merge as one, in the project's
// repository order, only when every member is green, and none merges otherwise.
// The change request waits in the issue's queue state until the other members
// have reached it too. A member whose own change failed goes back to its coder,
// as one that merges alone does (D89); one that was merged and reverted with the
// set goes back too, to apply its change on the reverted base branch; one
// whose change is as it was, released only because another member failed, takes
// its place in the set again and waits for that member to come back.
func (it *interpreter) enqueueJoint(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if it.changeRequest == "" {
		return 0, "no change request was opened to enqueue"
	}
	me := it.in.Issue.IssueID
	for waits := 0; ; waits++ {
		stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
		if err != nil {
			return 0, err.Error()
		}
		attempt := it.attempts[s.ID]
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.SubmitJointPart, activities.JointPartRequest{
			Issue: it.in.Issue, RunID: it.run.RunID, StepRunID: stepRunID, WorkflowID: workflow.GetInfo(ctx).WorkflowExecution.ID,
			StepID: s.ID, Attempt: attempt, Branch: it.session.Branch, HeadSHA: it.session.CommitSHA,
			Gates: it.queueGates(ctx), Method: cmp.Or(it.in.Snapshot.MergeMethod, domain.MergeSquash), CILogs: it.in.Snapshot.CILogs, BatchSize: it.in.Snapshot.MergeBatchSize, BatchWait: it.in.Snapshot.MergeBatchWait,
		}).Get(ctx, nil)
		if err != nil {
			it.finishStep(ctx, stepRunID, false)
			return 0, "handing the change request over to its change set failed: " + err.Error()
		}
		out, why := it.awaitJoint(ctx, s.ID, attempt)
		it.finishStep(ctx, stepRunID, why == "" && out.Merged())
		if why != "" {
			return 0, why
		}
		if out.Merged() {
			it.merged = true
			return pc + 1, ""
		}
		self := memberResult(out, me)
		culprit := out.FailedIssue == me
		where := cmp.Or(out.Repo, "the change set")
		switch {
		case out.Kind == activities.SetOutcomeBroken:
			return 0, fmt.Sprintf("change set: the merge in %s failed (%s) and reverting what merged failed too, so a base branch holds part of the change: %s",
				where, cmp.Or(out.FailedKind, QueueOutcomeError), out.Reason)
		case culprit || self.Reverted:
			return it.jointBack(ctx, s, out, self, culprit)
		case waits >= jointResubmitLimit:
			return 0, fmt.Sprintf("change set: it was released %d times because other members failed (last: %s: %s)", waits+1, where, out.Reason)
		}
		// Its own change is as it was: it goes back into the set and waits for the
		// member that failed to come back with a new change request.
	}
}

// memberResult is what became of the member of issue issueID, zero when none.
func memberResult(out ChangeSetOutcome, issueID string) activities.MemberResult {
	for _, m := range out.Members {
		if m.IssueID == issueID {
			return m
		}
	}
	return activities.MemberResult{}
}

// jointBack sends the run back to the coder after its change set failed because
// of its own change (culprit) or after its merge was reverted with the set.
func (it *interpreter) jointBack(ctx workflow.Context, s config.Step, out ChangeSetOutcome, self activities.MemberResult, culprit bool) (int, string) {
	where := cmp.Or(out.Repo, "the change set")
	switch {
	case out.Kind == activities.SetOutcomeReverted:
		reason := fmt.Sprintf("change set: the merge in %s failed after earlier members merged, and they were reverted: %s", where, out.Reason)
		return it.loopBack(ctx, s, reason, jointFeedback(out, self, it.in.Issue.BaseBranch, culprit), true)
	case culprit && (out.Kind == QueueOutcomeConflict || out.Kind == QueueOutcomeRed || out.Kind == QueueOutcomeTimedOut):
		reason := fmt.Sprintf("change set: merge queue of %s: %s: %s", where, out.Kind, out.Reason)
		return it.loopBack(ctx, s, reason, jointFeedback(out, self, it.in.Issue.BaseBranch, culprit), true)
	}
	return 0, fmt.Sprintf("change set: merge queue of %s: %s: %s", where, out.Kind, out.Reason)
}

// jointFeedback tells the coder why its change set did not merge, what became of
// its branch, and what to do.
func jointFeedback(out ChangeSetOutcome, self activities.MemberResult, base string, culprit bool) string {
	var b strings.Builder
	b.WriteString("Your change is one part of a change set across repositories: its parts merge together or not at all. ")
	switch {
	case out.Kind == activities.SetOutcomeReverted && culprit:
		fmt.Fprintf(&b, "The merge of your change failed after other parts had merged, so Frankie reverted what merged and none of the change set is on a base branch.\n\n")
		if kind := cmp.Or(out.FailedKind, QueueOutcomeError); kind == QueueOutcomeConflict || kind == QueueOutcomeRed {
			b.WriteString(queueFeedback(base, memberOutcome(out, kind)))
		} else {
			fmt.Fprintf(&b, "What failed: %s: %s\n\nPush to the same branch again; a change request is opened for it.", kind, out.Reason)
		}
	case out.Kind == activities.SetOutcomeReverted:
		fmt.Fprintf(&b, "Your part had merged when the merge in %s failed (%s), so Frankie reverted it: it is no longer on the base branch.\n\n", cmp.Or(out.Repo, "another repository"), out.Reason)
		switch {
		case self.RestoredHead != "":
			fmt.Fprintf(&b, "Your branch was moved onto the base branch with your change committed again on top (now at %s). Check it builds, then push; a new change request is opened for it.", self.RestoredHead)
		case self.RestoreProblem != "":
			fmt.Fprintf(&b, "Frankie could not put your change back on your branch (%s). It may now hold nothing that differs from the base branch: apply your change again on top of `origin/%s` before you push.", self.RestoreProblem, cmp.Or(self.BaseBranch, base))
		default:
			b.WriteString("Your branch still holds all of your change: push it again and a new change request is opened for it.")
		}
	case out.Kind == QueueOutcomeTimedOut:
		fmt.Fprintf(&b, "None of the parts was merged. %s\n\nNothing is known to be wrong with your change; the parts did not all pass their checks within the time allowed. "+
			"Check the change and push it again, or, if there is nothing to change, say so.", out.Reason)
	default:
		b.WriteString("None of the parts was merged.\n\n")
		b.WriteString(queueFeedback(base, memberOutcome(out, out.Kind)))
	}
	return b.String()
}

// awaitJoint waits for the outcome of the change set this run took part in at
// the step's execution, ignoring those of other runs and other executions.
func (it *interpreter) awaitJoint(ctx workflow.Context, stepID string, attempt int) (ChangeSetOutcome, string) {
	ch := workflow.GetSignalChannel(ctx, activities.ChangeSetOutcomeSignal)
	timer := workflow.NewTimer(ctx, queueOutcomeTimeout)
	for {
		var out ChangeSetOutcome
		received, expired := false, false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(ch, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &out); received = true })
		sel.AddFuture(timer, func(workflow.Future) { expired = true })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		switch {
		case ctx.Err() != nil:
			return ChangeSetOutcome{}, "canceled while queued"
		case expired:
			return ChangeSetOutcome{}, fmt.Sprintf("the change set gave no outcome within %s", queueOutcomeTimeout)
		case received && out.RunID == it.run.RunID && out.StepID == stepID && out.Attempt == attempt:
			return out, ""
		}
	}
}
