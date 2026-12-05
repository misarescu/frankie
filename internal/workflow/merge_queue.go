package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// The merge queue's types live with the Activity that enqueues (activities
// cannot import this package); these names keep the workflow's code short.
const (
	MergeQueueEnqueueSignal  = activities.MergeQueueEnqueueSignal
	MergeQueueOutcomeSignal  = activities.MergeQueueOutcomeSignal
	MergeQueueDecisionSignal = activities.MergeQueueDecisionSignal
)

// MergeQueueWorkflowID is the ID of repo's queue workflow.
func MergeQueueWorkflowID(repo string) string { return activities.MergeQueueWorkflowID(repo) }

const (
	// maxQueueEntriesPerRun bounds a queue workflow's history: it continues
	// as new, carrying what is pending, after this many entries.
	maxQueueEntriesPerRun = 50
	// maxMergeTries bounds how often one entry is updated again because the
	// base branch moved between its update and its merge.
	maxMergeTries = 3
)

// The queue's step IDs are the enqueue step's, plus these suffixes.
const (
	queueUpdateStep = "-update"
	queueChecksStep = "-ci"
	queueMergeStep  = "-merge"
)

// checksOptions cover waiting for the repo's CI (60 minutes at most, D90).
var checksOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 75 * time.Minute,
	HeartbeatTimeout:    time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 3},
}

// updateOptions cover a branch update pod: it runs only git, within 10 minutes.
var updateOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 20 * time.Minute,
	HeartbeatTimeout:    time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 2},
}

type (
	MergeQueueInput = activities.MergeQueueInput
	QueueEntry      = activities.QueueEntry
	QueueGate       = activities.QueueGate
	QueueOutcome    = activities.QueueOutcome
)

// How a change request left the queue.
const (
	QueueOutcomeMerged   = activities.QueueOutcomeMerged
	QueueOutcomeConflict = activities.QueueOutcomeConflict
	QueueOutcomeRed      = activities.QueueOutcomeRed
	QueueOutcomeMoved    = activities.QueueOutcomeMoved
	QueueOutcomeRefused  = activities.QueueOutcomeRefused
	QueueOutcomeClosed   = activities.QueueOutcomeClosed
	QueueOutcomeDequeued = activities.QueueOutcomeDequeued
	QueueOutcomeBusy     = activities.QueueOutcomeBusy
	QueueOutcomeError    = activities.QueueOutcomeError
	QueueOutcomeReleased = activities.QueueOutcomeReleased
	QueueOutcomeTimedOut = activities.QueueOutcomeTimedOut
)

// MergeQueue is a repo's merge queue (FR-MQ-1, FR-MQ-2, D87): it takes change
// requests in the order they arrive and, one at a time, brings the branch up
// to date with the base branch, re-runs the command gates when that changed
// the commit, and merges at exactly that commit while the base branch has not
// moved, then signals the issue's workflow the outcome. Dependency order is
// already FIFO: the scheduler starts an issue only once its dependencies
// merged (D62). The workflow ends when nothing is pending; the next enqueue
// starts it again.
func MergeQueue(ctx workflow.Context, in MergeQueueInput) error {
	pending := in.Pending
	st := &queueState{}
	hold := &holdState{}
	// The queue view (D156) reads this state; a query handler issues no
	// commands, so it needs no version.
	if err := workflow.SetQueryHandler(ctx, MergeQueueQuery, func() (QueueView, error) {
		return newQueueView(in.Repo, st, pending, hold.holding), nil
	}); err != nil {
		return err
	}
	ch := workflow.GetSignalChannel(ctx, MergeQueueEnqueueSignal)
	decisions := workflow.GetSignalChannel(ctx, MergeQueueDecisionSignal)
	// stash holds the coordinators' words for entries other than the one being
	// worked on: a release for one still waiting behind it (D179).
	var stash []activities.SetDecision
	// handled are the entries of change sets this run of the queue already worked
	// on: an Activity that retried signals its entry again, and the copy arrives
	// while the entry is being worked on, to be read after it left (D179).
	var handled []QueueEntry
	add := func(e QueueEntry) {
		if e.SetID != "" {
			// A member or a revert of a change set is its set's step execution, not
			// the issue's: the issue has one of each per repository.
			if slices.ContainsFunc(handled, func(h QueueEntry) bool { return sameSetEntry(h, e) }) {
				return
			}
			if i := slices.IndexFunc(pending, func(p QueueEntry) bool { return sameSetEntry(p, e) }); i >= 0 {
				pending[i] = e
				return
			}
			pending = append(pending, e)
			return
		}
		for i, p := range pending {
			if p.WorkflowID != e.WorkflowID {
				continue
			}
			// The issue enqueued again: the newer attempt replaces it. The same
			// attempt is an Activity that retried; the queue's copy knows what its
			// batches left on the branch (BranchSHA, Passes).
			if p.StepID != e.StepID || p.Attempt != e.Attempt {
				pending[i] = e
			}
			return
		}
		pending = append(pending, e)
	}
	// fill waits up to wait for the batch behind the head entry to fill (D206),
	// taking in what arrives meanwhile like the main loop does.
	fill := func(wait time.Duration) {
		st.fillingUntil = workflow.Now(ctx).Add(wait)
		defer func() { st.fillingUntil = time.Time{} }()
		tctx, cancel := workflow.WithCancel(ctx)
		defer cancel()
		timer := workflow.NewTimer(tctx, wait)
		fired := false
		for !fired && !batchFull(pending) {
			sel := workflow.NewSelector(ctx)
			sel.AddFuture(timer, func(workflow.Future) { fired = true })
			sel.AddReceive(ch, func(c workflow.ReceiveChannel, _ bool) {
				var e QueueEntry
				c.Receive(ctx, &e)
				add(e)
			})
			sel.AddReceive(decisions, func(c workflow.ReceiveChannel, _ bool) {
				var d activities.SetDecision
				c.Receive(ctx, &d)
				stash = append(stash, d)
			})
			sel.Select(ctx)
		}
	}
	for done := 0; ; done++ {
		for {
			var e QueueEntry
			if !ch.ReceiveAsync(&e) {
				break
			}
			add(e)
		}
		for {
			var d activities.SetDecision
			if !decisions.ReceiveAsync(&d) {
				break
			}
			stash = append(stash, d)
		}
		pending = releasePending(ctx, pending, stash)
		stash = nil
		if len(pending) == 0 {
			return nil
		}
		if done >= maxQueueEntriesPerRun {
			return workflow.NewContinueAsNewError(ctx, MergeQueue, MergeQueueInput{Repo: in.Repo, Pending: pending})
		}
		e := pending[0]
		if e.BatchSize > 1 && batchable(e) && workflow.GetVersion(ctx, "merge-batch", workflow.DefaultVersion, 1) >= 1 {
			if e.BatchWait > 0 && fresh(e) {
				fill(e.BatchWait)
				e = pending[0]
			}
			// An entry alone takes the batch path too, so every attempt of a run
			// numbers its steps the same way.
			if n := batchLen(pending); n >= 1 {
				batch := slices.Clone(pending[:n])
				pending = pending[n:]
				done += n - 1
				requeue := processBatch(ctx, batch, st)
				pending = append(slices.Clone(requeue), pending...)
				continue
			}
		}
		pending = pending[1:]
		st.working = []QueueEntry{e}
		var out QueueOutcome
		if e.Hold && workflow.GetVersion(ctx, "change-set-hold", workflow.DefaultVersion, 1) >= 1 {
			out = processHeldEntry(ctx, e, hold, decisions, &stash)
		} else {
			out = processQueueEntry(ctx, e, nil)
		}
		st.working = nil
		if e.SetID != "" {
			handled = append(handled, e)
		}
		// An issue workflow that ended (canceled, failed) no longer waits.
		_ = workflow.SignalExternalWorkflow(ctx, e.OutcomeTarget(), "", MergeQueueOutcomeSignal, out).Get(ctx, nil)
	}
}

// sameSetEntry reports whether b is another signal for the entry a of a change
// set: the same execution of the same step of the same issue's run.
func sameSetEntry(a, b QueueEntry) bool {
	return a.WorkflowID == b.WorkflowID && a.SetID == b.SetID && a.StepID == b.StepID && a.Attempt == b.Attempt && a.Revert == b.Revert
}

// releasePending takes out of the queue the members of a change set that its
// coordinator released while they still waited behind another entry (D179),
// telling the coordinator each left. Words for entries not waiting are dropped:
// the entry already left, or is not this queue's.
func releasePending(ctx workflow.Context, pending []QueueEntry, decisions []activities.SetDecision) []QueueEntry {
	for _, d := range decisions {
		if d.Kind != activities.DecisionRelease || d.SetID == "" {
			continue
		}
		i := slices.IndexFunc(pending, func(p QueueEntry) bool { return p.SetID == d.SetID })
		if i < 0 {
			continue
		}
		e := pending[i]
		pending = slices.Delete(slices.Clone(pending), i, i+1)
		out := QueueOutcome{StepID: e.StepID, Attempt: e.Attempt, SetID: e.SetID, RunID: e.RunID, HeadSHA: e.HeadSHA, Kind: QueueOutcomeReleased, Reason: d.Reason}
		_ = workflow.SignalExternalWorkflow(ctx, e.OutcomeTarget(), "", MergeQueueOutcomeSignal, out).Get(ctx, nil)
	}
	return pending
}

// holdState is what a queue knows of the change set member whose turn it is:
// whether it is green and holds the head, and what its coordinator said.
type holdState struct {
	// holding is set while the entry is green and waits for the word.
	holding  bool
	decision string // "" until the coordinator says merge or release
	reason   string
}

// processHeldEntry works on a member of a change set (D179): it checks it like
// any other entry, then holds the head of the queue, telling the coordinator it
// is green, until the coordinator says merge or release. A release that comes
// while the entry is still being checked stops the checks. Other entries wait
// behind a held head; one that never gets its word is let go after
// activities.SetHoldTimeout.
func processHeldEntry(ctx workflow.Context, e QueueEntry, h *holdState, decisions workflow.ReceiveChannel, stash *[]activities.SetDecision) QueueOutcome {
	*h = holdState{}
	cctx, cancel := workflow.WithCancel(ctx)
	defer cancel()
	result, set := workflow.NewFuture(ctx)
	workflow.Go(cctx, func(gctx workflow.Context) { set.SetValue(processQueueEntry(gctx, e, h)) })
	released := false
	for !result.IsReady() {
		sel := workflow.NewSelector(ctx)
		sel.AddFuture(result, func(workflow.Future) {})
		sel.AddReceive(decisions, func(c workflow.ReceiveChannel, _ bool) {
			var d activities.SetDecision
			c.Receive(ctx, &d)
			if d.SetID != e.SetID {
				*stash = append(*stash, d)
				return
			}
			h.decision, h.reason = d.Kind, d.Reason
			if d.Kind == activities.DecisionRelease && !released {
				released = true
				cancel()
			}
		})
		sel.Select(ctx)
	}
	var out QueueOutcome
	if err := result.Get(ctx, &out); err != nil {
		out = QueueOutcome{StepID: e.StepID, Attempt: e.Attempt, SetID: e.SetID, RunID: e.RunID, HeadSHA: e.HeadSHA, Kind: QueueOutcomeError, Reason: err.Error()}
	}
	h.holding = false
	if released && (out.Kind == QueueOutcomeError || out.Kind == QueueOutcomeReleased) {
		// What was running stopped because the set was released: that is the
		// reason, not the error the stopped Activity or signal reported.
		out.Kind, out.Reason = QueueOutcomeReleased, cmp.Or(h.reason, "the change set was released")
	}
	return out
}

// holdHead tells the coordinator the entry is green and waits for its word.
// merge is true when the entry may merge; otherwise kind says how the hold
// ended (released, or timed out when the coordinator never answered) and why
// says what happened.
func holdHead(ctx workflow.Context, e QueueEntry, h *holdState, head, base string) (merge bool, kind, why string) {
	ready := activities.SetReady{SetID: e.SetID, Repo: e.Issue.Repo, StepID: e.StepID, Attempt: e.Attempt, RunID: e.RunID, HeadSHA: head, BaseSHA: base}
	if err := workflow.SignalExternalWorkflow(ctx, e.ReportTo, "", activities.ChangeSetReadySignal, ready).Get(ctx, nil); err != nil {
		if h.decision == activities.DecisionRelease {
			// The release that stopped the signal is the reason, not the cancellation.
			return false, QueueOutcomeReleased, cmp.Or(h.reason, "the change set was released")
		}
		return false, QueueOutcomeReleased, "the change set's coordinator is gone: " + err.Error()
	}
	h.holding = true
	defer func() { h.holding = false }()
	_, err := workflow.AwaitWithTimeout(ctx, activities.SetHoldTimeout, func() bool { return h.decision != "" })
	switch {
	case h.decision == activities.DecisionMerge:
		return true, "", ""
	case h.decision != "":
		return false, QueueOutcomeReleased, cmp.Or(h.reason, "the change set was released")
	case err != nil:
		return false, QueueOutcomeReleased, "stopped while waiting for the change set: " + err.Error()
	}
	return false, QueueOutcomeTimedOut, fmt.Sprintf("the change set did not decide within %s of this change request turning green", activities.SetHoldTimeout)
}

// processQueueEntry checks and merges one change request. A member of a change
// set (h is not nil) holds the head once it is green, and merges only when its
// coordinator says so (D179).
func processQueueEntry(ctx workflow.Context, e QueueEntry, h *holdState) QueueOutcome {
	var a *activities.Activities
	out := QueueOutcome{StepID: e.StepID, Attempt: e.Attempt, SetID: e.SetID, RunID: e.RunID, HeadSHA: e.HeadSHA}
	short := workflow.WithActivityOptions(ctx, shortOptions)
	end := func(kind, reason string) QueueOutcome {
		out.Kind, out.Reason = kind, reason
		return out
	}

	var state activities.QueueEntryState
	if err := workflow.ExecuteActivity(short, a.CheckQueueEntry, e.Issue, e.Number).Get(ctx, &state); err != nil {
		return end(QueueOutcomeError, "checking the queue entry failed: "+err.Error())
	}
	switch {
	case !state.Queued && !e.Revert:
		// A revert takes back what the set merged whatever became of the issue
		// since, a cancellation included: its change request's state is what counts.
		return end(QueueOutcomeDequeued, "the issue left the queue")
	case state.ChangeRequest == domain.ChangeRequestMerged:
		return end(QueueOutcomeMerged, "merged on the provider")
	case state.ChangeRequest == domain.ChangeRequestClosed:
		return end(QueueOutcomeClosed, "the change request was closed")
	}

	head := e.HeadSHA
	for try := 1; try <= maxMergeTries; try++ {
		attempt := (max(e.Attempt, 1)-1)*maxMergeTries + try
		start := func(suffix string, kind domain.StepKind) (string, error) {
			var id string
			err := workflow.ExecuteActivity(short, a.StartStep, activities.StepStart{RunID: e.RunID, StepID: e.StepID + suffix, Kind: kind, Attempt: attempt}).Get(ctx, &id)
			return id, err
		}

		updateID, err := start(queueUpdateStep, domain.StepAction)
		if err != nil {
			return end(QueueOutcomeError, err.Error())
		}
		var u activities.BranchUpdateResult
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, updateOptions), a.UpdateBranch, activities.BranchUpdateRequest{
			Issue: e.Issue, RunID: e.RunID, StepRunID: updateID, StepID: e.StepID + queueUpdateStep,
			Branch: e.Branch, HeadSHA: head, Method: e.Method,
		}).Get(ctx, &u)
		if err != nil {
			endStep(ctx, updateID, false)
			return end(QueueOutcomeError, "updating the branch failed: "+err.Error())
		}
		switch u.Outcome {
		case activities.BranchMoved:
			out.HeadSHA = u.HeadSHA
			return end(QueueOutcomeMoved, fmt.Sprintf("%s moved to %s while queued", e.Branch, u.HeadSHA))
		case activities.BranchConflict:
			out.Conflicts = u.Conflicts
			// Both sides of each conflict go back to the coder (D89).
			if workflow.GetVersion(ctx, "conflict-context", workflow.DefaultVersion, 1) >= 1 {
				var sides string
				err := workflow.ExecuteActivity(short, a.ConflictContext, activities.ConflictRequest{
					Issue: e.Issue, HeadSHA: head, BaseSHA: u.BaseSHA, Files: u.Conflicts,
				}).Get(ctx, &sides)
				if err == nil {
					out.Feedback = sides
				}
			}
			return end(QueueOutcomeConflict, fmt.Sprintf("%s conflicts with %s", e.Branch, e.Issue.BaseBranch))
		case activities.BranchUpdated:
			head = u.HeadSHA
			out.HeadSHA = head
		}
		// The update is new code: the command gates check it again (FR-MQ-2).
		// An unchanged commit already passed them, except a revert's: its commit
		// sits on the base tip, so its update changes nothing, and nothing of
		// Frankie's has checked it yet (invariant 2).
		// A suite the run's gate checked on another commit, or skipped for its
		// paths, still runs here (M20, D244).
		changed := u.Outcome == activities.BranchUpdated || e.Revert
		if changed || e.HasQueueSuites() {
			if o, failed := runQueueGates(ctx, e, head, attempt, changed); failed {
				o.StepID, o.Attempt = out.StepID, out.Attempt
				return o
			}
		}

		// The repo's own CI must pass on the commit too (D90): in M5.1 a
		// repo's CI failed where Frankie's gate passed.
		if workflow.GetVersion(ctx, "provider-checks", workflow.DefaultVersion, 1) >= 1 {
			ciID, err := start(queueChecksStep, domain.StepGate)
			if err != nil {
				return end(QueueOutcomeError, err.Error())
			}
			var ci activities.GateOutcome
			err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, checksOptions), a.AwaitProviderChecks, activities.ProviderChecksRequest{
				Issue: e.Issue, StepRunID: ciID, HeadSHA: head, Logs: e.CILogs,
			}).Get(ctx, &ci)
			switch {
			case err != nil:
				endStep(ctx, ciID, false)
				return end(QueueOutcomeError, "waiting for the repo's CI failed: "+err.Error())
			case ci.Inconclusive:
				return end(QueueOutcomeError, ci.Summary)
			case !ci.Passed:
				out.Feedback = ci.Feedback
				return end(QueueOutcomeRed, fmt.Sprintf("Frankie's checks passed on %s, but %s", head, ci.Summary))
			}
		}

		if h != nil {
			if merge, kind, why := holdHead(ctx, e, h, head, u.BaseSHA); !merge {
				return end(kind, why)
			}
		}
		mergeID, err := start(queueMergeStep, domain.StepAction)
		if err != nil {
			return end(QueueOutcomeError, err.Error())
		}
		var r activities.QueueMergeResult
		err = workflow.ExecuteActivity(short, a.MergeQueued, activities.QueueMergeRequest{
			Issue: e.Issue, StepRunID: mergeID, ChangeRequestID: e.ChangeRequestID, Number: e.Number,
			HeadSHA: head, BaseSHA: u.BaseSHA, Method: e.Method, Title: e.Title, NoRelease: e.SetID != "",
		}).Get(ctx, &r)
		if err != nil {
			endStep(ctx, mergeID, false)
			return end(QueueOutcomeError, "merging failed: "+err.Error())
		}
		switch r.Outcome {
		case activities.QueueMerged:
			out.MergeSHA = r.MergeSHA
			if e.SetID != "" {
				out.BaseSHA = u.BaseSHA // what a revert of the merge starts from (D179)
			}
			return end(QueueOutcomeMerged, "")
		case activities.QueueHeadMoved:
			return end(QueueOutcomeMoved, r.Reason)
		case activities.QueueRefused:
			return end(QueueOutcomeRefused, r.Reason)
		}
		if h != nil {
			// The set already turned green on a commit the base branch has
			// left behind; the coordinator decides what that means for it.
			return end(QueueOutcomeBusy, r.Reason)
		}
		// The base branch moved after the update: take it in and check again.
	}
	return end(QueueOutcomeBusy, fmt.Sprintf("%s kept moving; tried %d times", e.Issue.BaseBranch, maxMergeTries))
}

// runQueueGates re-runs the entry's command gates on head; failed is true with
// the outcome when one did not pass. changed is whether the queue's update
// changed the commit (or the entry is a revert): every gate then runs, each
// suite of it too. Otherwise only the suites the run did not pass at head run:
// those its path filter skipped, or that passed on another commit (M20, D244).
func runQueueGates(ctx workflow.Context, e QueueEntry, head string, attempt int, changed bool) (QueueOutcome, bool) {
	var a *activities.Activities
	suitesOn := e.HasQueueSuites() && workflow.GetVersion(ctx, "queue-suites", workflow.DefaultVersion, 1) >= 1
	for _, g := range e.Gates {
		if g.Repo != "" && g.Repo != e.Issue.Repo {
			continue // a project-level gate runs in the primary's queue alone (D184)
		}
		var suites []activities.SuiteRun
		if len(g.Suites) > 0 {
			if !suitesOn {
				continue
			}
			for _, s := range g.Suites {
				if s.Repo == e.Issue.Repo && (changed || s.CheckedSHA != head) {
					suites = append(suites, s.SuiteRun)
				}
			}
			if len(suites) == 0 {
				continue
			}
		} else if !changed {
			continue
		}
		stepID := e.StepID + "-" + g.StepID
		var id string
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartStep,
			activities.StepStart{RunID: e.RunID, StepID: stepID, Kind: domain.StepGate, Attempt: attempt}).Get(ctx, &id); err != nil {
			return QueueOutcome{Kind: QueueOutcomeError, Reason: err.Error(), HeadSHA: head}, true
		}
		opts := gateOptions
		timeout := g.Timeout
		if d := activities.SuiteDeadline(suites); d > 0 {
			timeout = d
		}
		if timeout > 0 {
			opts.StartToCloseTimeout = timeout + 120*time.Minute
		}
		var o activities.GateOutcome
		err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), a.RunGate, e.Issue, activities.GateRequest{
			RunID: e.RunID, StepRunID: id, StepID: stepID, Commands: g.Commands, Timeout: g.Timeout, Suites: suites,
			Branch: e.Branch, CommitSHA: head,
		}).Get(ctx, &o)
		switch {
		case err != nil:
			endStep(ctx, id, false)
			return QueueOutcome{Kind: QueueOutcomeError, Reason: "gate could not run: " + err.Error(), HeadSHA: head}, true
		case !o.Passed:
			return QueueOutcome{Kind: QueueOutcomeRed, Reason: fmt.Sprintf("the `%s` check failed after updating with %s: %s", g.StepID, e.Issue.BaseBranch, o.Summary),
				Feedback: o.Feedback, HeadSHA: head}, true
		}
	}
	return QueueOutcome{}, false
}

// endStep ends a StepRun whose Activity failed, even while canceling.
func endStep(ctx workflow.Context, stepRunID string, succeeded bool) {
	var a *activities.Activities
	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	_ = workflow.ExecuteActivity(cleanup, a.FinishStep, activities.StepEnd{StepRunID: stepRunID, Succeeded: succeeded}).Get(cleanup, nil)
}
