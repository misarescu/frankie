package workflow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

type (
	ChangeSetsInput     = activities.ChangeSetsInput
	ChangeSetSubmission = activities.ChangeSetSubmission
	ChangeSetOutcome    = activities.ChangeSetOutcome
)

// ChangeSetsWorkflowID is the ID of a project's change set coordinator.
func ChangeSetsWorkflowID(projectPrefix string) string {
	return activities.ChangeSetsWorkflowID(projectPrefix)
}

// The bounds the coordinator waits within. The first two are shared with the
// queues' hold (activities.SetHoldTimeout), which must outlast them.
const (
	setCollectTimeout = activities.SetCollectTimeout
	setMergeTimeout   = activities.SetMergeTimeout
	// setReleaseTimeout bounds the wait for released members to leave their queues.
	setReleaseTimeout = 20 * time.Minute
	// setRevertTimeout bounds the wait for the revert change requests to go
	// through the queues: gates and CI, like any change request.
	setRevertTimeout = 4 * time.Hour
	// maxChangeSetsPerRun bounds a coordinator's history: it continues as new,
	// carrying what is pending, after this many sets.
	maxChangeSetsPerRun = 25
)

// revertStepSuffix is added to a member's enqueue step ID for its revert's step.
const revertStepSuffix = "-revert"

// restoreStepSuffix is added to a member's enqueue step ID for the step that
// puts its change back on its agent branch after the revert merged.
const restoreStepSuffix = "-restore"

// ChangeSets is a project's change set coordinator (M15, D165, D179). It admits
// one set at a time, so two sets cannot each hold the head of a queue the other
// needs: a set's members enter their repositories' queues only when it is
// admitted. A member that is green holds its queue's head and reports ready; when
// every member is ready the coordinator tells them to merge, one after the
// other in the project's declared order. A member that fails first, a red or
// conflicting one, or one that never reports within the bounds above, releases
// the others and the set goes back to the run. When a merge fails after earlier
// members merged, each of them is reverted by a change request that takes its
// queue like any other, and the set goes back to the run, which sends it to the
// coder. Single-repository issues never hold a head, so they never deadlock
// with a set. The workflow ends when no set is pending; the next submission
// starts it again.
func ChangeSets(ctx workflow.Context, in ChangeSetsInput) error {
	c := &coordinator{
		strictGroups: workflow.GetVersion(ctx, "joint-group-members", workflow.DefaultVersion, 1) >= 1,
		submits:      workflow.GetSignalChannel(ctx, activities.ChangeSetSubmitSignal),
		readies:      workflow.GetSignalChannel(ctx, activities.ChangeSetReadySignal),
		outcomes:     workflow.GetSignalChannel(ctx, MergeQueueOutcomeSignal),
		pending:      in.Pending,
		partials:     in.Partials,
	}
	for i := range c.partials {
		if c.partials[i].Since.IsZero() { // carried over without a time: counted from now
			c.partials[i].Since = workflow.Now(ctx)
		}
	}
	for sets := 0; ; {
		c.drainSubmissions(ctx)
		c.formJointSets(ctx)
		if len(c.pending) == 0 {
			if len(c.partials) == 0 {
				return nil
			}
			if c.waitForParts(ctx); ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		if sets == maxChangeSetsPerRun {
			return workflow.NewContinueAsNewError(ctx, ChangeSets, ChangeSetsInput{Project: in.Project, Pending: c.pending, Partials: c.partials})
		}
		sets++
		sub := c.pending[0]
		c.pending = c.pending[1:]
		out := c.run(ctx, sub)
		c.ready, c.left = nil, nil
		if sub.Joint != nil {
			c.tellMembers(ctx, sub, out)
			continue
		}
		// An issue workflow that ended (canceled, failed) no longer waits.
		_ = workflow.SignalExternalWorkflow(ctx, sub.WorkflowID, "", activities.ChangeSetOutcomeSignal, out).Get(ctx, nil)
	}
}

// coordinator is the state of a project's coordinator. Its slices are only
// indexed or ranged over in order, never maps, so execution stays deterministic.
type coordinator struct {
	submits, readies, outcomes workflow.ReceiveChannel
	pending                    []ChangeSetSubmission
	// partials are the parts of change sets across issues (D199) whose group is
	// not complete yet, one per issue, oldest first.
	partials []ChangeSetSubmission
	// strictGroups says that a group is complete only when every part names
	// the same members (D199).
	strictGroups bool
	// ready are the members' reports of being green, and left how each entry
	// left its queue (a member's merge, a release, a failure, or a revert's
	// merge), for the set under way.
	ready []activities.SetReady
	left  []QueueOutcome
}

func (c *coordinator) addPending(ctx workflow.Context, s ChangeSetSubmission) {
	if s.Joint != nil && s.SetID == "" {
		c.addPart(ctx, s)
		return
	}
	for i, p := range c.pending {
		if p.SetID == s.SetID { // submitted again: the newer replaces it
			c.pending[i] = s
			return
		}
	}
	c.pending = append(c.pending, s)
}

func (c *coordinator) drainSubmissions(ctx workflow.Context) {
	for {
		var s ChangeSetSubmission
		if !c.submits.ReceiveAsync(&s) {
			return
		}
		c.addPending(ctx, s)
	}
}

// pump takes in signals until cond holds, the bound passes or the workflow is
// canceled; it reports whether cond holds.
func (c *coordinator) pump(ctx workflow.Context, bound time.Duration, cond func() bool) bool {
	tctx, cancel := workflow.WithCancel(ctx)
	defer cancel()
	timer := workflow.NewTimer(tctx, bound)
	for !cond() {
		expired := false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(c.submits, func(ch workflow.ReceiveChannel, _ bool) {
			var s ChangeSetSubmission
			ch.Receive(ctx, &s)
			c.addPending(ctx, s)
		})
		sel.AddReceive(c.readies, func(ch workflow.ReceiveChannel, _ bool) {
			var r activities.SetReady
			ch.Receive(ctx, &r)
			c.ready = append(c.ready, r)
		})
		sel.AddReceive(c.outcomes, func(ch workflow.ReceiveChannel, _ bool) {
			var o QueueOutcome
			ch.Receive(ctx, &o)
			c.left = append(c.left, o)
		})
		sel.AddFuture(timer, func(workflow.Future) { expired = true })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		if expired || ctx.Err() != nil {
			return cond()
		}
	}
	return true
}

// readyReport is the member i's report of being green, once it sent one.
func (c *coordinator) readyReport(sub ChangeSetSubmission, i int) (activities.SetReady, bool) {
	m := sub.Members[i]
	for _, r := range c.ready {
		if r.SetID == sub.SetID && r.StepID == m.Entry.StepID && r.Attempt == m.Entry.Attempt && sameRun(r.RunID, m.Entry.RunID) {
			return r, true
		}
	}
	return activities.SetReady{}, false
}

// sameRun reports whether two run IDs name one run. The members of a set
// across issues (D199) have the same step IDs and attempts, so the reports tell
// them apart by run; a report that names none (one from before) matches any.
func sameRun(a, b string) bool { return a == "" || b == "" || a == b }

// leftOf is how the entry of step stepID, attempt attempt, of run runID, in set
// setID left its queue, once it did.
func (c *coordinator) leftOf(setID, runID, stepID string, attempt int) (QueueOutcome, bool) {
	for _, o := range c.left {
		if o.SetID == setID && o.StepID == stepID && o.Attempt == attempt && sameRun(o.RunID, runID) {
			return o, true
		}
	}
	return QueueOutcome{}, false
}

// memberLeft is leftOf for the set's member i.
func (c *coordinator) memberLeft(sub ChangeSetSubmission, i int) (QueueOutcome, bool) {
	m := sub.Members[i].Entry
	return c.leftOf(sub.SetID, m.RunID, m.StepID, m.Attempt)
}

// runOf is the run member m's step records belong to: its own for a set across
// issues, else the run that handed the set over (D199).
func runOf(sub ChangeSetSubmission, m activities.SetMember) string {
	if m.Entry.RunID != "" {
		return m.Entry.RunID
	}
	return sub.RunID
}

// workflowOf is the workflow of member m's issue.
func workflowOf(sub ChangeSetSubmission, m activities.SetMember) string {
	if m.Entry.WorkflowID != "" {
		return m.Entry.WorkflowID
	}
	return sub.WorkflowID
}

// decide tells member i's queue to merge or release it. A queue that cannot be
// reached has lost the entry: that counts as the entry having left.
func (c *coordinator) decide(ctx workflow.Context, sub ChangeSetSubmission, i int, kind, reason string) {
	m := sub.Members[i]
	d := activities.SetDecision{SetID: sub.SetID, Kind: kind, Reason: reason}
	err := workflow.SignalExternalWorkflow(ctx, MergeQueueWorkflowID(m.Repo), "", MergeQueueDecisionSignal, d).Get(ctx, nil)
	if err == nil {
		return
	}
	left := QueueOutcome{StepID: m.Entry.StepID, Attempt: m.Entry.Attempt, SetID: sub.SetID, RunID: m.Entry.RunID, Kind: QueueOutcomeReleased,
		Reason: fmt.Sprintf("the merge queue of %s no longer has the change request: %s", m.Repo, err)}
	if kind == activities.DecisionMerge {
		left.Kind = QueueOutcomeError
	}
	c.left = append(c.left, left)
}

// releaseFrom releases every member from index from on that has not left its
// queue, and waits for them to leave.
func (c *coordinator) releaseFrom(ctx workflow.Context, sub ChangeSetSubmission, from int, reason string) {
	c.releaseRange(ctx, sub, from, len(sub.Members), reason)
}

// releaseRange releases the members in [from, to) that have not left their
// queues, and waits for them to leave.
func (c *coordinator) releaseRange(ctx workflow.Context, sub ChangeSetSubmission, from, to int, reason string) {
	for i := from; i < to; i++ {
		if _, gone := c.memberLeft(sub, i); !gone {
			c.decide(ctx, sub, i, activities.DecisionRelease, reason)
		}
	}
	c.pump(ctx, setReleaseTimeout, func() bool {
		for i := from; i < to; i++ {
			if _, gone := c.memberLeft(sub, i); !gone {
				return false
			}
		}
		return true
	})
}

// firstFailure is the first member that left its queue without merging, one that
// failed rather than one that was released, when there is one.
func (c *coordinator) firstFailure(sub ChangeSetSubmission) (int, QueueOutcome, bool) {
	released := -1
	var releasedOut QueueOutcome
	for i := range sub.Members {
		o, ok := c.memberLeft(sub, i)
		switch {
		case !ok || o.Kind == QueueOutcomeMerged:
		case o.Kind != QueueOutcomeReleased:
			return i, o, true
		case released < 0:
			released, releasedOut = i, o
		}
	}
	return released, releasedOut, released >= 0
}

// allSettled reports whether every member is green or already merged: a person
// can merge a member's change request by hand while the set waits (D179).
func (c *coordinator) allSettled(sub ChangeSetSubmission) bool {
	for i := range sub.Members {
		if o, ok := c.memberLeft(sub, i); ok && o.Kind == QueueOutcomeMerged {
			continue
		}
		if _, ok := c.readyReport(sub, i); !ok {
			return false
		}
	}
	return true
}

// settle asks the provider whether member i's change request is merged, for a
// merge whose outcome is missing or cannot be believed (D179). An unreadable
// provider is an error: the member's state is then not known.
func (c *coordinator) settle(ctx workflow.Context, sub ChangeSetSubmission, i int) (activities.SettleResult, error) {
	var a *activities.Activities
	m := sub.Members[i].Entry
	head := m.HeadSHA
	if r, ok := c.readyReport(sub, i); ok {
		head = r.HeadSHA
	}
	var res activities.SettleResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.SettleMember, activities.SettleRequest{
		Issue: m.Issue, ChangeRequestID: m.ChangeRequestID, Number: m.Number, HeadSHA: head, Method: m.Method, Title: m.Title,
	}).Get(ctx, &res)
	return res, err
}

// adoptHandMerges records the members that left their queues merged before the
// coordinator told anyone to merge: a person merged the change request by hand
// (D179). They are merged all the same, and a set that then fails takes them out
// again with the others. The merge commit is read from the provider; the base
// commit it was made on is left unknown, which a revert takes from the merge's
// first parent.
func (c *coordinator) adoptHandMerges(ctx workflow.Context, sub ChangeSetSubmission, members []activities.MemberResult) {
	for i := range sub.Members {
		o, ok := c.memberLeft(sub, i)
		if !ok || o.Kind != QueueOutcomeMerged {
			continue
		}
		members[i].Merged, members[i].MergeSHA, members[i].BaseSHA = true, o.MergeSHA, o.BaseSHA
		if o.MergeSHA == "" {
			if res, err := c.settle(ctx, sub, i); err == nil {
				members[i].MergeSHA = res.MergeSHA
			}
		}
	}
}

func anyMerged(members []activities.MemberResult) bool {
	return slices.ContainsFunc(members, func(m activities.MemberResult) bool { return m.Merged })
}

// run takes one set from admission to its end and reports how it ended.
func (c *coordinator) run(ctx workflow.Context, sub ChangeSetSubmission) ChangeSetOutcome {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	n := len(sub.Members)
	members := make([]activities.MemberResult, n)
	for i, m := range sub.Members {
		members[i] = activities.MemberResult{IssueID: m.Entry.Issue.IssueID, Repo: m.Repo, Dir: m.Dir, BaseBranch: m.Entry.Issue.BaseBranch, ChangeRequestID: m.Entry.ChangeRequestID}
	}
	out := ChangeSetOutcome{SetID: sub.SetID, StepID: sub.StepID, Attempt: sub.Attempt}
	end := func(status domain.ChangeSetStatus, kind, repo, reason string) ChangeSetOutcome {
		out.Kind, out.Repo, out.Reason, out.Members = kind, repo, reason, members
		fin := activities.ChangeSetFinish{SetID: sub.SetID, Status: status, Reason: reason, Members: members}
		if err := workflow.ExecuteActivity(short, a.FinishChangeSet, fin).Get(ctx, nil); err != nil {
			out.Reason = strings.TrimSpace(out.Reason + " (recording the change set failed: " + err.Error() + ")")
		}
		return out
	}
	// failedWith keeps what the member that failed told, for the coder.
	failedWith := func(o QueueOutcome) {
		out.Feedback, out.Conflicts, out.HeadSHA = o.Feedback, o.Conflicts, o.HeadSHA
	}
	// fail ends a set that did not merge as one, reverting what merged, if
	// anything did. at is the member that failed, -1 when none did.
	fail := func(at int, kind, reason string) ChangeSetOutcome {
		repo := ""
		if at >= 0 {
			repo = sub.Members[at].Repo
			out.FailedIssue = sub.Members[at].Entry.Issue.IssueID
		}
		if anyMerged(members) {
			out.FailedKind = kind
			return c.revert(ctx, sub, members, repo, out, reason)
		}
		return end(domain.ChangeSetReleased, kind, repo, reason)
	}

	var admitted activities.AdmitResult
	if err := workflow.ExecuteActivity(short, a.AdmitChangeSet, sub).Get(ctx, &admitted); err != nil {
		return end(domain.ChangeSetReleased, QueueOutcomeError, "", "admitting the change set failed: "+err.Error())
	}
	if !admitted.Admitted {
		return ChangeSetOutcome{SetID: sub.SetID, StepID: sub.StepID, Attempt: sub.Attempt, Kind: QueueOutcomeDequeued, Reason: admitted.Reason, Members: members}
	}

	// A member a person merged before the set was formed has left its queue merged,
	// as one merged while the set waited does (D199).
	if len(admitted.Merged) > 0 && workflow.GetVersion(ctx, "joint-hand-merged", workflow.DefaultVersion, 1) >= 1 {
		for _, h := range admitted.Merged {
			for _, m := range sub.Members {
				if m.Entry.Issue.IssueID == h.IssueID {
					c.left = append(c.left, QueueOutcome{StepID: m.Entry.StepID, Attempt: m.Entry.Attempt, SetID: sub.SetID, RunID: m.Entry.RunID,
						Kind: QueueOutcomeMerged, MergeSHA: h.MergeSHA})
				}
			}
		}
	}

	// Every member must be green, and none may have left, before any merges.
	c.pump(ctx, setCollectTimeout, func() bool {
		_, _, failed := c.firstFailure(sub)
		return failed || c.allSettled(sub)
	})
	c.adoptHandMerges(ctx, sub, members)
	if at, o, failed := c.firstFailure(sub); failed || !c.allSettled(sub) {
		kind, reason := o.Kind, o.Reason
		if failed {
			failedWith(o)
		} else {
			// Nobody failed: members never turned green (their CI hangs, their
			// queue is stuck behind others) and the bound passed.
			var waiting []string
			for i, m := range sub.Members {
				if _, ok := c.readyReport(sub, i); !ok {
					if _, left := c.memberLeft(sub, i); !left {
						if len(waiting) == 0 {
							at = i
						}
						waiting = append(waiting, m.Repo)
					}
				}
			}
			at = max(at, 0)
			kind = QueueOutcomeTimedOut
			reason = fmt.Sprintf("the change request in %s did not turn green within %s", strings.Join(waiting, ", "), setCollectTimeout)
		}
		c.releaseFrom(ctx, sub, 0, "another member of the change set did not pass")
		return fail(at, kind, reason)
	}

	update := activities.ChangeSetUpdate{SetID: sub.SetID, IssueID: sub.IssueID, Status: domain.ChangeSetReady}
	var state activities.ChangeSetState
	if err := workflow.ExecuteActivity(short, a.RecordChangeSet, update).Get(ctx, &state); err != nil {
		c.releaseFrom(ctx, sub, 0, "recording the change set failed")
		return fail(-1, QueueOutcomeError, "recording the change set failed: "+err.Error())
	}
	update.Status = domain.ChangeSetMerging
	if err := workflow.ExecuteActivity(short, a.RecordChangeSet, update).Get(ctx, &state); err != nil || !state.IssueQueued {
		c.releaseFrom(ctx, sub, 0, "the issue left the queue")
		return fail(-1, QueueOutcomeDequeued, "the issue left the queue")
	}

	// Merge back to back, in the declared order.
	for i, m := range sub.Members {
		if members[i].Merged {
			continue // a person merged it by hand while the set waited
		}
		c.decide(ctx, sub, i, activities.DecisionMerge, "")
		c.pump(ctx, setMergeTimeout, func() bool { _, ok := c.memberLeft(sub, i); return ok })
		o, ok := c.memberLeft(sub, i)
		if ok && o.Kind == QueueOutcomeMerged {
			members[i].Merged, members[i].MergeSHA, members[i].BaseSHA = true, o.MergeSHA, o.BaseSHA
			continue
		}
		kind := QueueOutcomeTimedOut
		reason := fmt.Sprintf("the merge of the change request in %s did not finish within %s", m.Repo, setMergeTimeout)
		if !ok {
			// Take the word to merge back: a queue that was told and has not answered
			// must not merge it after the set has been settled.
			c.releaseRange(ctx, sub, i, i+1, reason)
		}
		if !ok || o.Kind == QueueOutcomeError {
			// The provider has the last word on whether it merged: the queue's merge
			// may have gone through after its Activity gave up, or a person merged it.
			res, err := c.settle(ctx, sub, i)
			switch {
			case err == nil && res.Merged:
				members[i].Merged, members[i].MergeSHA = true, res.MergeSHA
				if r, ready := c.readyReport(sub, i); ready {
					members[i].BaseSHA = r.BaseSHA
				}
				continue
			case err != nil:
				reason += fmt.Sprintf(" (and the change request's state on the provider could not be read: %s)", err)
			}
		}
		if ok {
			kind, reason = o.Kind, o.Reason
			failedWith(o)
		}
		c.releaseFrom(ctx, sub, i+1, "the merge of the change request in "+m.Repo+" failed")
		return fail(i, kind, reason)
	}
	return end(domain.ChangeSetMerged, activities.SetOutcomeMerged, "", "")
}

// revert takes the members that merged before the member in failedRepo failed back out:
// a revert change request for each, which takes its repository's queue like any
// other (D179). The set ends reverted when every revert merged, broken when one
// could not be made or did not merge. A member whose merge method keeps its
// commits upstream then gets its change back on its agent branch, on top of the
// reverted base branch, so that the next change request has something to merge.
func (c *coordinator) revert(ctx workflow.Context, sub ChangeSetSubmission, members []activities.MemberResult, failedRepo string, out ChangeSetOutcome, reason string) ChangeSetOutcome {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	type revertEntry struct {
		member  int
		run     string
		stepRun string
		step    string
		attempt int
	}
	var queued []revertEntry
	var problems []string
	for i := len(members) - 1; i >= 0; i-- {
		if !members[i].Merged {
			continue
		}
		m := sub.Members[i].Entry
		step := m.StepID + revertStepSuffix
		var stepRunID string
		err := workflow.ExecuteActivity(short, a.StartStep, activities.StepStart{RunID: runOf(sub, sub.Members[i]), StepID: step, Kind: domain.StepAction, Attempt: m.Attempt}).Get(ctx, &stepRunID)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %s", members[i].Repo, err))
			continue
		}
		var r activities.RevertResult
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, updateOptions), a.RevertMerged, activities.RevertRequest{
			SetID: sub.SetID, Issue: m.Issue, RunID: runOf(sub, sub.Members[i]), WorkflowID: workflowOf(sub, sub.Members[i]), Coordinator: sub.Coordinator,
			StepRunID: stepRunID, StepID: step, Attempt: m.Attempt, Member: members[i], Branch: m.Branch, Number: m.Number,
			Gates: m.Gates, Method: m.Method, CILogs: m.CILogs,
		}).Get(ctx, &r)
		switch {
		case err != nil:
			endStep(ctx, stepRunID, false)
			problems = append(problems, fmt.Sprintf("%s: %s", members[i].Repo, err))
		case r.Outcome == activities.RevertEnqueued:
			queued = append(queued, revertEntry{member: i, run: runOf(sub, sub.Members[i]), stepRun: stepRunID, step: step, attempt: m.Attempt})
		case r.Outcome == activities.RevertNothing:
			members[i].Merged, members[i].Reverted = false, true
			endStep(ctx, stepRunID, true)
		default:
			problems = append(problems, fmt.Sprintf("%s: %s", members[i].Repo, r.Reason))
		}
	}
	c.pump(ctx, setRevertTimeout, func() bool {
		for _, q := range queued {
			if _, ok := c.leftOf(sub.SetID, q.run, q.step, q.attempt); !ok {
				return false
			}
		}
		return true
	})
	for _, q := range queued {
		o, ok := c.leftOf(sub.SetID, q.run, q.step, q.attempt)
		if ok && o.Kind == QueueOutcomeMerged {
			members[q.member].Merged, members[q.member].Reverted = false, true
			endStep(ctx, q.stepRun, true)
			continue
		}
		endStep(ctx, q.stepRun, false)
		why := "the revert did not merge within " + setRevertTimeout.String()
		if ok {
			why = fmt.Sprintf("the revert %s: %s", o.Kind, o.Reason)
		}
		problems = append(problems, fmt.Sprintf("%s: %s", members[q.member].Repo, why))
	}
	for i := range members {
		if members[i].Reverted {
			c.restore(ctx, sub, members, i)
		}
	}

	out.Members, out.Repo = members, failedRepo
	status, kind := domain.ChangeSetReverted, activities.SetOutcomeReverted
	out.Reason = reason
	if len(problems) > 0 {
		status, kind = domain.ChangeSetBroken, activities.SetOutcomeBroken
		out.Reason = reason + "; reverting what merged failed: " + strings.Join(problems, "; ")
	}
	out.Kind = kind
	fin := activities.ChangeSetFinish{SetID: sub.SetID, Status: status, Reason: out.Reason, Members: members}
	if err := workflow.ExecuteActivity(short, a.FinishChangeSet, fin).Get(ctx, nil); err != nil {
		out.Reason += " (recording the change set failed: " + err.Error() + ")"
	}
	return out
}

// restore puts reverted member i's change back on its agent branch, on top of
// the base branch the revert merged into, when its merge method leaves the
// branch's commits in the base branch's history (a merge commit) or their
// patches there (a rebase): the queue's update of the branch for the next change
// request would otherwise leave it with nothing to merge, and the change would
// be lost without anyone being told. A squash merge leaves the branch as it was.
// A restore that fails is not the set's failure: the base branch is as it should
// be, and the coder is told to apply the change again (MemberResult.RestoreProblem).
func (c *coordinator) restore(ctx workflow.Context, sub ChangeSetSubmission, members []activities.MemberResult, i int) {
	m := sub.Members[i].Entry
	if m.Method != domain.MergeCommit && m.Method != domain.MergeRebase {
		return
	}
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	step := m.StepID + restoreStepSuffix
	var stepRunID string
	if err := workflow.ExecuteActivity(short, a.StartStep, activities.StepStart{RunID: runOf(sub, sub.Members[i]), StepID: step, Kind: domain.StepAction, Attempt: m.Attempt}).Get(ctx, &stepRunID); err != nil {
		members[i].RestoreProblem = err.Error()
		return
	}
	var r activities.RestoreResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, updateOptions), a.RestoreBranch, activities.RestoreRequest{
		Issue: m.Issue, RunID: runOf(sub, sub.Members[i]), StepRunID: stepRunID, StepID: step, Attempt: m.Attempt,
		Member: members[i], Branch: m.Branch, Number: m.Number, Method: m.Method,
	}).Get(ctx, &r)
	switch {
	case err != nil:
		endStep(ctx, stepRunID, false)
		members[i].RestoreProblem = err.Error()
	case r.Outcome == activities.RestoreDone:
		members[i].RestoredHead = r.HeadSHA
	default:
		members[i].RestoreProblem = r.Reason
	}
}

// partialTTL is how long the coordinator keeps the part of a change set across
// issues whose group does not complete: the run that handed it over waits
// that long for an outcome and then fails (queueOutcomeTimeout), so the part
// is of no use after it.
const partialTTL = queueOutcomeTimeout + time.Hour

// addPart takes in one issue's part of a change set across issues (D199). One
// issue has one part: a newer one, from its next attempt or its next run,
// replaces the earlier, and an older one that arrives late is dropped.
func (c *coordinator) addPart(ctx workflow.Context, s ChangeSetSubmission) {
	s.Since = workflow.Now(ctx)
	for i, p := range c.partials {
		if p.IssueID != s.IssueID {
			continue
		}
		if p.RunID == s.RunID && s.Attempt < p.Attempt {
			return
		}
		c.partials = slices.Delete(slices.Clone(c.partials), i, i+1)
		break
	}
	c.partials = append(c.partials, s)
}

// completeGroup returns the indexes in partials of a group whose every member
// has handed its part over, in the order the members merge in (the project's
// repository order, then the issue key), or nil when no group is complete.
// With strictGroups, every part must name the same members: a group whose
// parts disagree (the story's dependencies changed while its runs went on) is
// not complete, and the parts that disagree with the newest are returned as
// stale, for the coordinator to tell their runs and drop them.
func (c *coordinator) completeGroup() (idx, stale []int) {
	for _, p := range c.partials {
		idx = nil
		for _, id := range p.Joint.Members {
			i := slices.IndexFunc(c.partials, func(q ChangeSetSubmission) bool { return q.IssueID == id && q.Joint.StoryID == p.Joint.StoryID })
			if i < 0 {
				idx = nil
				break
			}
			idx = append(idx, i)
		}
		if len(idx) == 0 {
			continue
		}
		if c.strictGroups {
			newest := idx[0]
			for _, i := range idx {
				if !c.partials[i].Since.Before(c.partials[newest].Since) {
					newest = i
				}
			}
			for _, i := range idx {
				if !sameMembers(c.partials[i].Joint.Members, c.partials[newest].Joint.Members) {
					stale = append(stale, i)
				}
			}
			if len(stale) > 0 {
				return nil, stale
			}
		}
		slices.SortStableFunc(idx, func(a, b int) int {
			pa, pb := c.partials[a], c.partials[b]
			if pa.Joint.Position != pb.Joint.Position {
				return pa.Joint.Position - pb.Joint.Position
			}
			return strings.Compare(pa.IssueKey, pb.IssueKey)
		})
		return idx, nil
	}
	return nil, nil
}

// sameMembers reports whether two member lists name the same issues.
func sameMembers(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// dropStale tells the runs of the parts at stale that their group is not the
// one the others wait with, and drops them: the run goes back into the set a
// bounded number of times and then fails with this reason.
func (c *coordinator) dropStale(ctx workflow.Context, stale []int) {
	for _, i := range stale {
		p := c.partials[i]
		c.tellMembers(ctx, p, ChangeSetOutcome{Kind: QueueOutcomeDequeued,
			Reason: "the sub-issues it merges with changed while it ran: the other parts of its change set name other members than this one does"})
	}
	kept := make([]ChangeSetSubmission, 0, len(c.partials))
	for i, p := range c.partials {
		if !slices.Contains(stale, i) {
			kept = append(kept, p)
		}
	}
	c.partials = kept
}

// formJointSets turns every complete group of parts into a set, which the
// coordinator admits like any other, one at a time (D199). The set's members
// are each issue's change request, held at the head of its repository's queue
// once green; the first member in merge order stands for the set where it needs
// one issue.
func (c *coordinator) formJointSets(ctx workflow.Context) {
	for {
		idx, stale := c.completeGroup()
		if len(stale) > 0 {
			c.dropStale(ctx, stale)
			continue
		}
		if idx == nil || workflow.GetVersion(ctx, "joint-change-sets", workflow.DefaultVersion, 1) < 1 {
			return
		}
		first := c.partials[idx[0]]
		sub := ChangeSetSubmission{
			Coordinator: first.Coordinator, IssueID: first.IssueID, IssueKey: first.IssueKey, RunID: first.RunID,
			WorkflowID: first.WorkflowID, StepID: first.StepID, Attempt: first.Attempt,
			Joint: &activities.JointSubmission{StoryID: first.Joint.StoryID, Members: first.Joint.Members},
		}
		for _, i := range idx {
			sub.Members = append(sub.Members, c.partials[i].Members...)
		}
		sub.SetID = activities.JointSetID(sub.Joint.StoryID, sub.Participants()).String()
		for i := range sub.Members {
			e := &sub.Members[i].Entry
			e.SetID, e.Hold, e.ReportTo = sub.SetID, true, sub.Coordinator
		}
		kept := make([]ChangeSetSubmission, 0, len(c.partials))
		for i, p := range c.partials {
			if !slices.Contains(idx, i) {
				kept = append(kept, p)
			}
		}
		c.partials = kept
		c.pending = append(c.pending, sub)
	}
}

// waitForParts waits until a group of parts is complete, or a part is old
// enough to be dropped, and drops those that are.
func (c *coordinator) waitForParts(ctx workflow.Context) {
	bound := partialTTL
	for _, p := range c.partials {
		bound = min(bound, p.Since.Add(partialTTL).Sub(workflow.Now(ctx)))
	}
	c.pump(ctx, max(bound, time.Second), func() bool {
		idx, stale := c.completeGroup()
		return len(c.pending) > 0 || idx != nil || len(stale) > 0
	})
	now := workflow.Now(ctx)
	c.partials = slices.DeleteFunc(slices.Clone(c.partials), func(p ChangeSetSubmission) bool { return !p.Since.Add(partialTTL).After(now) })
}

// tellMembers gives each member's run the set's outcome, with its own run, step
// and attempt for the run to recognize it by (D199). A run that ended no
// longer waits.
func (c *coordinator) tellMembers(ctx workflow.Context, sub ChangeSetSubmission, out ChangeSetOutcome) {
	for _, p := range sub.Participants() {
		o := out
		o.RunID, o.StepID, o.Attempt = p.RunID, p.StepID, p.Attempt
		_ = workflow.SignalExternalWorkflow(ctx, p.WorkflowID, "", activities.ChangeSetOutcomeSignal, o).Get(ctx, nil)
	}
}
