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

// enqueueSet hands the run's open change requests, the repositories listed in
// open, to the project's change set coordinator and waits for the set's outcome
// (D165, D179): every member waits in its repository's queue until all are
// green, then they merge in the declared order, or none does. A red member, or a
// merge that failed after earlier ones merged and was reverted, sends the whole
// change back to the coder. A set's completion is this one point: the run's
// repositories are all merged, and what follows a merged change hooks in here.
func (it *interpreter) enqueueSet(ctx workflow.Context, pc int, s config.Step, open []int) (int, string) {
	req := activities.SubmitSetRequest{
		Issue: it.in.Issue, RunID: it.run.RunID, WorkflowID: workflow.GetInfo(ctx).WorkflowExecution.ID,
		Gates: it.queueGates(ctx), Method: cmp.Or(it.in.Snapshot.MergeMethod, domain.MergeSquash), CILogs: it.in.Snapshot.CILogs, BatchSize: it.in.Snapshot.MergeBatchSize, BatchWait: it.in.Snapshot.MergeBatchWait,
	}
	type memberStep struct {
		repo      *repoRun
		stepRunID string
	}
	var steps []memberStep
	endAll := func(merged func(repo string) bool) {
		for _, st := range steps {
			it.finishStep(ctx, st.stepRunID, merged != nil && merged(st.repo.ref.FullName))
		}
	}
	for _, i := range open {
		r := it.repos[i]
		id := s.ID + "/" + r.dir
		stepRunID, err := it.startStep(ctx, id, domain.StepAction)
		if err != nil {
			endAll(nil)
			return 0, err.Error()
		}
		steps = append(steps, memberStep{repo: r, stepRunID: stepRunID})
		req.Members = append(req.Members, activities.SubmitMember{
			Issue: it.issueFor(r), Dir: r.dir, StepRunID: stepRunID, StepID: id, Attempt: it.attempts[id], Branch: it.run.Branch, HeadSHA: r.head,
		})
	}
	first := req.Members[0]
	var setID string
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.SubmitChangeSet, req).Get(ctx, &setID); err != nil {
		endAll(nil)
		// The set was recorded before the coordinator was signaled: end it, so it is
		// not pending for ever (invariant 8). Best effort; the run fails either way.
		cleanup, _ := workflow.NewDisconnectedContext(ctx)
		_ = workflow.ExecuteActivity(workflow.WithActivityOptions(cleanup, shortOptions), it.a.ReleaseChangeSet, activities.ReleaseSetRequest{
			RunID: it.run.RunID, StepID: first.StepID, Attempt: first.Attempt, Reason: "handing the change set over failed: " + err.Error(),
		}).Get(cleanup, nil)
		return 0, "submitting the change requests as a change set failed: " + err.Error()
	}
	out, why := it.awaitChangeSet(ctx, setID, first.StepID, first.Attempt)
	if why != "" {
		endAll(nil)
		return 0, why
	}
	endAll(func(repo string) bool {
		for _, m := range out.Members {
			if m.Repo == repo {
				return m.Merged
			}
		}
		return false
	})
	for _, st := range steps {
		for _, m := range out.Members {
			switch {
			case m.Repo != st.repo.ref.FullName:
			case m.Merged:
				st.repo.merged = true
			case m.Reverted:
				// Taken back out: the branch holds the change again, and a new change request carries it.
				st.repo.merged, st.repo.changeRequest = false, ""
				if m.RestoredHead != "" {
					// The branch was moved onto the new base with the change on top: that is its head now.
					st.repo.head = m.RestoredHead
				}
			}
		}
	}
	it.syncPrimaryChangeRequest()
	if out.Merged() {
		it.merged = true
		return pc + 1, ""
	}

	var failed activities.RepoRef
	var dir string
	for _, r := range it.repos {
		if r.ref.FullName == out.Repo {
			failed, dir = r.ref, r.dir
		}
	}
	where := cmp.Or(out.Repo, "the change set")
	switch out.Kind {
	case activities.SetOutcomeBroken:
		return 0, fmt.Sprintf("change set: the merge in %s failed (%s) and reverting what merged failed too, so a base branch holds part of the change: %s",
			where, cmp.Or(out.FailedKind, QueueOutcomeError), out.Reason)
	case activities.SetOutcomeReverted:
		reason := fmt.Sprintf("change set: the merge in %s failed after earlier members merged, and they were reverted: %s", where, out.Reason)
		return it.loopBack(ctx, s, reason, setFeedback(out, failed, dir), true)
	}
	reason := fmt.Sprintf("merge queue of %s: %s: %s", where, out.Kind, out.Reason)
	if (out.Kind != QueueOutcomeConflict && out.Kind != QueueOutcomeRed && out.Kind != QueueOutcomeTimedOut) ||
		workflow.GetVersion(ctx, "merge-queue-loop", workflow.DefaultVersion, 1) < 1 {
		return 0, reason
	}
	if out.Kind == QueueOutcomeTimedOut {
		// Nothing is known to be wrong with the change: the set did not get to merge in
		// time. The run goes back to the coder, within its loops, to push again and queue it again.
		feedback := fmt.Sprintf("None of the change requests of this issue was merged: they merge together or not at all. %s\n\n"+
			"Nothing is known to be wrong with your change; the change requests did not all pass their checks within the time allowed. "+
			"Check the change in the `%s` directory (%s) and push it again, or, if there is nothing to change, say so.", out.Reason, dir, failed.FullName)
		return it.loopBack(ctx, s, reason, feedback, true)
	}
	feedback := fmt.Sprintf("This concerns the repository in the `%s` directory (%s). None of the change requests of this issue was merged: they merge together or not at all.\n\n%s",
		dir, failed.FullName, queueFeedback(failed.BaseBranch, memberOutcome(out, out.Kind)))
	return it.loopBack(ctx, s, reason, feedback, true)
}

// memberOutcome is the failing member's queue outcome as the change set
// reports it, for the feedback the coder gets.
func memberOutcome(o ChangeSetOutcome, kind string) QueueOutcome {
	return QueueOutcome{Kind: kind, Reason: o.Reason, Feedback: o.Feedback, Conflicts: o.Conflicts, HeadSHA: o.HeadSHA}
}

// setFeedback tells the coder why a change set that merged in part was
// reverted, what became of each branch, and what to do.
func setFeedback(out ChangeSetOutcome, failed activities.RepoRef, dir string) string {
	var reverted []string
	for _, m := range out.Members {
		if m.Reverted {
			reverted = append(reverted, m.Repo)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Your change was one change set across several repositories and it did not merge as one: the merge in %s (the `%s` directory) failed after %s had merged, "+
		"so Frankie reverted what merged and none of your change is on a base branch.\n\n",
		failed.FullName, dir, strings.Join(reverted, ", "))
	for _, m := range out.Members {
		if !m.Reverted {
			continue
		}
		switch {
		case m.RestoredHead != "":
			fmt.Fprintf(&b, "- `%s` (%s): the base branch no longer has your change, and your branch was moved onto it with your change committed again on top (now at %s).\n", m.Dir, m.Repo, m.RestoredHead)
		case m.RestoreProblem != "":
			fmt.Fprintf(&b, "- `%s` (%s): the base branch no longer has your change, and Frankie could not put it back on your branch (%s). "+
				"Your branch may now hold nothing that differs from the base branch: apply your change again on top of `origin/%s` before you push.\n", m.Dir, m.Repo, m.RestoreProblem, m.BaseBranch)
		default:
			fmt.Fprintf(&b, "- `%s` (%s): your branch still holds all of your change.\n", m.Dir, m.Repo)
		}
	}
	b.WriteString("\n")
	if kind := cmp.Or(out.FailedKind, QueueOutcomeError); kind == QueueOutcomeConflict || kind == QueueOutcomeRed {
		b.WriteString(queueFeedback(failed.BaseBranch, memberOutcome(out, kind)))
	} else {
		fmt.Fprintf(&b, "What failed: %s: %s\n\nPush to the same branches again; a change request is opened in each repository that has a change.", cmp.Or(out.FailedKind, QueueOutcomeError), out.Reason)
	}
	return b.String()
}

// awaitChangeSet waits for the coordinator's outcome for the set this run handed
// over, ignoring outcomes of any other: the sets of earlier runs of the issue,
// or of earlier executions of this step, answer to other IDs.
func (it *interpreter) awaitChangeSet(ctx workflow.Context, setID, stepID string, attempt int) (ChangeSetOutcome, string) {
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
		case received && out.SetID == setID && out.StepID == stepID && out.Attempt == attempt:
			return out, ""
		}
	}
}
