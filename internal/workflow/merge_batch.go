package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// Speculative batches (M16, D206). With merge.batch.maxSize above 1 the queue
// takes the head entry and the batchable ones behind it, up to the head's
// BatchSize, and builds a candidate for each: entry k's own change merged with
// the candidate of the entry before it, pushed to entry k's branch because the
// repo's CI (D90) runs on change request heads. It tests every candidate at
// once, and merges the longest green prefix in order. The first candidate that
// is not green names the entry that broke the batch: it goes back to its coder
// (D89) while the entries after it, whose candidates held its change, wait for
// the next batch. Every attempt of an entry with a BatchSize above 1 goes
// through here, even alone, so its steps are numbered the batch way.

const (
	// maxBatchPasses bounds how often an entry goes back to pending because a
	// batch did not merge it; past it the entry leaves busy. Each pass uses its
	// own step attempt, so the step runs of one entry never repeat (a StepRun is
	// unique per run, step and attempt).
	maxBatchPasses = 10
)

// The batch's step IDs are the enqueue step's, plus these suffixes, besides
// -update, -ci and -merge.
const (
	queueSyncStep       = "-sync"
	queueSyncChecksStep = "-sync-ci"
	queueResetStep      = "-reset"
)

// batchable reports whether the entry may be tested with others. A member of a
// change set waits for its coordinator and a revert takes back a merge (D179):
// both are processed alone. A rebase does not keep the tested ancestry.
func batchable(e QueueEntry) bool {
	return e.SetID == "" && !e.Hold && !e.Revert && e.Method != domain.MergeRebase
}

// fresh reports whether the entry has not been through a batch.
func fresh(e QueueEntry) bool { return e.Passes == 0 && e.BranchSHA == "" }

// batchLen is how many of the first entries form the batch: the head and the
// batchable ones behind it, up to the head's BatchSize. Zero when the head is
// not batched.
func batchLen(pending []QueueEntry) int {
	if len(pending) == 0 || pending[0].BatchSize <= 1 || !batchable(pending[0]) {
		return 0
	}
	n := 0
	for n < len(pending) && n < pending[0].BatchSize && batchable(pending[n]) {
		n++
	}
	return n
}

// batchFull reports whether waiting for more entries would change nothing: the
// batch has its size, or an entry that cannot be batched follows it.
func batchFull(pending []QueueEntry) bool {
	n := batchLen(pending)
	return n == 0 || n >= pending[0].BatchSize || n < len(pending)
}

// batchAttempt is the attempt of the entry's steps in this pass: unique across
// the passes of one execution of the enqueue step and across its executions. An
// entry past maxBatchPasses only leaves (busy), as the last pass would.
func batchAttempt(e QueueEntry) int {
	return (max(e.Attempt, 1)-1)*maxBatchPasses + min(e.Passes, maxBatchPasses-1) + 1
}

// batchCand is an entry of a batch and what the queue knows of its candidate.
type batchCand struct {
	e       QueueEntry
	attempt int
	head    string // the candidate commit, pushed to the entry's branch
	base    string // the base commit the candidate contains
	updated bool   // the candidate is new code: the command gates check it
	synced  string // the commit after the sync that precedes the merge of a later entry
	// foreign is set when the entry's branch holds other entries' changes: its
	// candidate follows another's, or an earlier pass left one on it.
	foreign bool
}

// branchHead is where the queue's last push left the entry's branch.
func (c *batchCand) branchHead() string { return cmp.Or(c.synced, c.head, c.e.BranchSHA) }

// testResult is how a candidate's tests ended: green, or the outcome of the
// entry when they did not pass.
type testResult struct {
	green bool
	out   QueueOutcome
}

// batchPass is one pass of the queue over a batch.
type batchPass struct {
	ctx    workflow.Context
	st     *queueState
	checks bool // wait for the repo's own CI too (D90)
}

func newOutcome(e QueueEntry) QueueOutcome {
	return QueueOutcome{StepID: e.StepID, Attempt: e.Attempt, SetID: e.SetID, RunID: e.RunID, HeadSHA: e.HeadSHA}
}

// processBatch works on a batch: it builds a candidate for each entry in turn,
// tests them all at once, and merges the green prefix. It answers each entry
// that leaves the queue, and returns the entries that go back to the front of
// pending, in order, to be tried again.
func processBatch(ctx workflow.Context, batch []QueueEntry, st *queueState) []QueueEntry {
	p := &batchPass{ctx: ctx, st: st, checks: workflow.GetVersion(ctx, "provider-checks", workflow.DefaultVersion, 1) >= 1}
	st.working, st.candidates = slices.Clone(batch), map[string]string{}
	defer func() { st.working, st.candidates = nil, nil }()

	built := p.build(p.admit(batch))
	if len(built) == 0 {
		return nil
	}
	results := p.test(built)
	return p.settle(built, results)
}

// leave answers the issue's workflow: the entry is out of the queue.
func (p *batchPass) leave(e QueueEntry, out QueueOutcome, kind, reason string) {
	out.Kind, out.Reason = kind, reason
	p.st.working = slices.DeleteFunc(p.st.working, func(w QueueEntry) bool { return w.WorkflowID == e.WorkflowID })
	// An issue workflow that ended (canceled, failed) no longer waits.
	_ = workflow.SignalExternalWorkflow(p.ctx, e.OutcomeTarget(), "", MergeQueueOutcomeSignal, out).Get(p.ctx, nil)
}

func (p *batchPass) startStep(c *batchCand, suffix string, kind domain.StepKind) (string, error) {
	var a *activities.Activities
	var id string
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(p.ctx, shortOptions), a.StartStep,
		activities.StepStart{RunID: c.e.RunID, StepID: c.e.StepID + suffix, Kind: kind, Attempt: c.attempt}).Get(p.ctx, &id)
	return id, err
}

// admit checks each entry as the queue does for one: those that left the queue
// since they were enqueued are answered and dropped.
func (p *batchPass) admit(batch []QueueEntry) []*batchCand {
	var a *activities.Activities
	var live []*batchCand
	for _, e := range batch {
		out := newOutcome(e)
		// An entry an earlier pass left on a candidate has other entries' changes
		// on its branch until it merges.
		c := &batchCand{e: e, attempt: batchAttempt(e), foreign: e.BranchSHA != "" && e.BranchSHA != e.HeadSHA}
		if e.Passes >= maxBatchPasses {
			p.leaveBranch(c, out, QueueOutcomeBusy, fmt.Sprintf("%s kept moving or other change requests in the batch kept failing; tested %d times", e.Issue.BaseBranch, e.Passes))
			continue
		}
		var state activities.QueueEntryState
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(p.ctx, shortOptions), a.CheckQueueEntry, e.Issue, e.Number).Get(p.ctx, &state); err != nil {
			p.leaveBranch(c, out, QueueOutcomeError, "checking the queue entry failed: "+err.Error())
			continue
		}
		switch {
		case !state.Queued:
			p.leaveBranch(c, out, QueueOutcomeDequeued, "the issue left the queue")
		case state.ChangeRequest == domain.ChangeRequestMerged:
			p.leave(e, out, QueueOutcomeMerged, "merged on the provider")
		case state.ChangeRequest == domain.ChangeRequestClosed:
			p.leaveBranch(c, out, QueueOutcomeClosed, "the change request was closed")
		default:
			live = append(live, c)
		}
	}
	return live
}

// update runs one branch update step of the entry; the step ends with the
// Activity's failure, if any.
func (p *batchPass) update(c *batchCand, suffix string, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
	var a *activities.Activities
	id, err := p.startStep(c, suffix, domain.StepAction)
	if err != nil {
		return activities.BranchUpdateResult{}, err
	}
	e := c.e
	req.Issue, req.RunID, req.StepRunID, req.StepID, req.Branch, req.Method = e.Issue, e.RunID, id, e.StepID+suffix, e.Branch, e.Method
	var u activities.BranchUpdateResult
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(p.ctx, updateOptions), a.UpdateBranch, req).Get(p.ctx, &u); err != nil {
		endStep(p.ctx, id, false)
		return activities.BranchUpdateResult{}, err
	}
	return u, nil
}

// build makes the candidates in turn: the first entry's is its change with the
// base branch, each later one's is its change with the candidate before it. An
// entry that conflicts or moved leaves, and the next builds on the last
// survivor.
func (p *batchPass) build(live []*batchCand) []*batchCand {
	var a *activities.Activities
	var built []*batchCand
	for _, c := range live {
		e := c.e
		out := newOutcome(e)
		req := activities.BranchUpdateRequest{HeadSHA: cmp.Or(e.BranchSHA, e.HeadSHA)}
		if e.BranchSHA != "" {
			req.Start = e.HeadSHA // not on top of what an earlier pass left on the branch
		}
		var prev *batchCand
		if len(built) > 0 {
			prev = built[len(built)-1]
			req.From = prev.e.Branch
		}
		u, err := p.update(c, queueUpdateStep, req)
		if err != nil {
			p.leaveBranch(c, out, QueueOutcomeError, "updating the branch failed: "+err.Error())
			continue
		}
		switch u.Outcome {
		case activities.BranchMoved:
			out.HeadSHA = u.HeadSHA
			p.leave(e, out, QueueOutcomeMoved, fmt.Sprintf("%s moved to %s while queued", e.Branch, u.HeadSHA))
			continue
		case activities.BranchConflict:
			out.Conflicts = u.Conflicts
			// Both sides of each conflict go back to the coder (D89); for a later
			// entry the other side includes the change requests before it, which
			// merge first.
			base, with := u.BaseSHA, e.Issue.BaseBranch
			if prev != nil {
				base, with = prev.head, "the change requests queued before it"
			}
			var sides string
			err := workflow.ExecuteActivity(workflow.WithActivityOptions(p.ctx, shortOptions), a.ConflictContext, activities.ConflictRequest{
				Issue: e.Issue, HeadSHA: cmp.Or(req.Start, req.HeadSHA), BaseSHA: base, Files: u.Conflicts,
			}).Get(p.ctx, &sides)
			if err == nil {
				out.Feedback = sides
			}
			p.leaveBranch(c, out, QueueOutcomeConflict, fmt.Sprintf("%s conflicts with %s", e.Branch, with))
			continue
		}
		c.foreign = prev != nil // the first candidate is the entry's change and the base alone
		c.head = cmp.Or(u.HeadSHA, e.HeadSHA)
		c.base = u.BaseSHA
		c.updated = u.Outcome == activities.BranchUpdated || c.head != e.HeadSHA
		p.st.candidates[e.WorkflowID] = c.head
		built = append(built, c)
	}
	return built
}

// test runs every candidate's checks at once. A candidate that is not green
// stops the tests of those after it, which hold its change.
func (p *batchPass) test(built []*batchCand) []testResult {
	n := len(built)
	results := make([]testResult, n)
	cancels := make([]workflow.CancelFunc, n)
	finished := 0
	for i, c := range built {
		tctx, cancel := workflow.WithCancel(p.ctx)
		cancels[i] = cancel
		workflow.Go(tctx, func(gctx workflow.Context) {
			results[i] = p.testCandidate(gctx, c)
			finished++
			if !results[i].green {
				for _, cancelLater := range cancels[i+1:] {
					cancelLater()
				}
			}
		})
	}
	if err := workflow.Await(p.ctx, func() bool { return finished == n }); err != nil {
		for i := range results {
			if !results[i].green && results[i].out.Kind == "" {
				results[i].out = QueueOutcome{Kind: QueueOutcomeError, Reason: "the queue stopped: " + err.Error()}
			}
		}
	}
	for _, cancel := range cancels {
		cancel()
	}
	return results
}

// testCandidate re-runs the command gates when the candidate is new code
// (FR-MQ-2), then waits for the repo's own CI on it (D90).
func (p *batchPass) testCandidate(ctx workflow.Context, c *batchCand) testResult {
	e := c.e
	if c.updated || e.HasQueueSuites() {
		if o, failed := runQueueGates(ctx, e, c.head, c.attempt, c.updated); failed {
			return testResult{out: o}
		}
	}
	if p.checks {
		if out, v := p.awaitChecks(ctx, c, queueChecksStep, c.head); v != checksPassed {
			return testResult{out: out}
		}
	}
	return testResult{green: true}
}

// How the wait for the repo's CI ended.
type checksVerdict int

const (
	checksPassed       checksVerdict = iota
	checksFailed                     // red, or the wait itself failed: the outcome says which
	checksInconclusive               // the provider did not say: nothing is known of the commit
)

// awaitChecks waits for the repo's CI on head as the step suffix; the outcome
// of the entry is meaningful unless the checks passed.
func (p *batchPass) awaitChecks(ctx workflow.Context, c *batchCand, suffix, head string) (QueueOutcome, checksVerdict) {
	var a *activities.Activities
	e := c.e
	fail := func(kind, reason, feedback string) (QueueOutcome, checksVerdict) {
		return QueueOutcome{Kind: kind, Reason: reason, Feedback: feedback, HeadSHA: head}, checksFailed
	}
	var ciID string
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartStep,
		activities.StepStart{RunID: e.RunID, StepID: e.StepID + suffix, Kind: domain.StepGate, Attempt: c.attempt}).Get(ctx, &ciID); err != nil {
		return fail(QueueOutcomeError, err.Error(), "")
	}
	var ci activities.GateOutcome
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, checksOptions), a.AwaitProviderChecks, activities.ProviderChecksRequest{
		Issue: e.Issue, StepRunID: ciID, HeadSHA: head, Logs: e.CILogs,
	}).Get(ctx, &ci)
	switch {
	case err != nil:
		endStep(ctx, ciID, false)
		return fail(QueueOutcomeError, "waiting for the repo's CI failed: "+err.Error(), "")
	case ci.Inconclusive:
		o, _ := fail(QueueOutcomeError, ci.Summary, "")
		return o, checksInconclusive
	case !ci.Passed:
		return fail(QueueOutcomeRed, fmt.Sprintf("Frankie's checks passed on %s, but %s", head, ci.Summary), ci.Feedback)
	}
	return QueueOutcome{}, checksPassed
}

// requeue puts the entry back for the next batch, with the commit the queue
// left its branch at, and counts the pass.
func requeue(c *batchCand) QueueEntry {
	e := c.e
	if head := c.branchHead(); head != "" && head != e.HeadSHA {
		e.BranchSHA = head
	}
	e.Passes++
	return e
}

// How the merge of an entry of the green prefix ended.
type mergeStatus int

const (
	mergedOK   mergeStatus = iota // on the base branch
	mergeAgain                    // the base branch moved: try again in the next batch
	mergeLeft                     // the entry left the queue with its outcome
)

// merge lands the entry at its candidate. The first entry merges with the base
// its update reported. A later one merges onto the commit the one before it
// merged to, whatever the merge method: it is first synced (D206), so its head
// contains the base branch, the merge is a fast one to the tree its checks saw
// even when the methods of the entries differ, and branch protection that
// requires an up to date branch or a fast-forward or semi-linear merge is met.
// The repo's CI runs on the synced commit.
func (p *batchPass) merge(c, prev *batchCand, prevMerge string) (string, mergeStatus) {
	var a *activities.Activities
	e := c.e
	out := newOutcome(e)
	base := c.base
	if prev != nil {
		base = prevMerge
		u, err := p.update(c, queueSyncStep, activities.BranchUpdateRequest{HeadSHA: c.head, Expect: prev.head, Mode: activities.BranchModeSync})
		out.HeadSHA = c.head
		switch {
		case err != nil:
			p.leaveBranch(c, out, QueueOutcomeError, "syncing the branch failed: "+err.Error())
			return "", mergeLeft
		case u.Outcome == activities.BranchMoved:
			out.HeadSHA = u.HeadSHA
			p.leave(e, out, QueueOutcomeMoved, fmt.Sprintf("%s moved to %s while queued", e.Branch, u.HeadSHA))
			return "", mergeLeft
		case u.Outcome == activities.BranchDiverged || u.Outcome == activities.BranchConflict:
			return "", mergeAgain
		case u.Outcome == activities.BranchUpdated:
			c.synced = u.HeadSHA
			if p.checks {
				switch o, v := p.awaitChecks(p.ctx, c, queueSyncChecksStep, c.synced); v {
				case checksInconclusive:
					return "", mergeAgain // as when the base moved: nothing says the commit is red
				case checksFailed:
					p.sendBack(c, o, "the change requests queued before it")
					return "", mergeLeft
				}
			}
		}
	}
	head := c.branchHead()
	out.HeadSHA = head
	mergeID, err := p.startStep(c, queueMergeStep, domain.StepAction)
	if err != nil {
		p.leaveBranch(c, out, QueueOutcomeError, err.Error())
		return "", mergeLeft
	}
	var r activities.QueueMergeResult
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(p.ctx, shortOptions), a.MergeQueued, activities.QueueMergeRequest{
		Issue: e.Issue, StepRunID: mergeID, ChangeRequestID: e.ChangeRequestID, Number: e.Number,
		HeadSHA: head, BaseSHA: base, Method: e.Method, Title: e.Title,
	}).Get(p.ctx, &r)
	if err != nil {
		endStep(p.ctx, mergeID, false)
		p.leaveBranch(c, out, QueueOutcomeError, "merging failed: "+err.Error())
		return "", mergeLeft
	}
	switch r.Outcome {
	case activities.QueueMerged:
		out.MergeSHA = r.MergeSHA
		p.leave(e, out, QueueOutcomeMerged, "")
		return r.MergeSHA, mergedOK
	case activities.QueueHeadMoved:
		p.leave(e, out, QueueOutcomeMoved, r.Reason)
		return "", mergeLeft
	case activities.QueueRefused:
		p.leaveBranch(c, out, QueueOutcomeRefused, r.Reason)
		return "", mergeLeft
	}
	return "", mergeAgain // the base branch moved after the candidates were built
}

// settle merges the green prefix in order, sends back the first entry that was
// not green, and returns the entries to try again.
func (p *batchPass) settle(built []*batchCand, results []testResult) []QueueEntry {
	first := slices.IndexFunc(results, func(r testResult) bool { return !r.green })
	if first < 0 {
		first = len(built)
	}
	var again []QueueEntry
	landed := true // every entry before has merged
	mergeSHA, prevIdx := "", -1
	for i, c := range built[:first] {
		if !landed {
			again = append(again, requeue(c))
			continue
		}
		var prev *batchCand
		if prevIdx >= 0 {
			prev = built[prevIdx]
		}
		switch sha, status := p.merge(c, prev, mergeSHA); status {
		case mergedOK:
			mergeSHA, prevIdx = sha, i
		case mergeAgain:
			again = append(again, requeue(c))
			landed = false
		default:
			landed = false
		}
	}
	for i := first; i < len(built); i++ {
		c := built[i]
		if i > first || !landed {
			// Its verdict came on a candidate that held the red change of the
			// entry before, or whose prefix did not land.
			again = append(again, requeue(c))
			continue
		}
		with := ""
		if i > 0 {
			with = joinKeys(built, i)
		}
		p.sendBack(c, results[i].out, with)
	}
	return again
}

// sendBack answers the first entry that was not green. When its candidate held
// other entries' changes (with names them), the reason says so.
func (p *batchPass) sendBack(c *batchCand, r QueueOutcome, with string) {
	out := newOutcome(c.e)
	out.Feedback = r.Feedback
	out.HeadSHA = c.branchHead()
	reason := r.Reason
	if with != "" && c.branchHead() != c.e.HeadSHA {
		reason = fmt.Sprintf("%s (checked at %s, together with %s)", reason, c.branchHead(), with)
	}
	p.leaveBranch(c, out, r.Kind, reason)
}

// leaveBranch answers an entry that leaves the queue without having merged and
// without its branch having moved. A branch that holds other entries' changes
// first goes back to the commit its issue's gates passed (step
// `<enqueue>-reset`), so its coder never works on top of changes that are not
// on the base branch.
func (p *batchPass) leaveBranch(c *batchCand, out QueueOutcome, kind, reason string) {
	e := c.e
	if at := c.branchHead(); c.foreign && at != "" && at != e.HeadSHA {
		u, err := p.update(c, queueResetStep, activities.BranchUpdateRequest{HeadSHA: at, Start: e.HeadSHA, Mode: activities.BranchModeReset})
		switch {
		case err != nil:
			p.leave(e, out, QueueOutcomeError, "putting the branch back failed: "+err.Error())
			return
		case u.Outcome == activities.BranchMoved:
			out.HeadSHA = u.HeadSHA
			p.leave(e, out, QueueOutcomeMoved, fmt.Sprintf("%s moved to %s while queued", e.Branch, u.HeadSHA))
			return
		}
		out.HeadSHA, out.Reset = e.HeadSHA, true
	}
	p.leave(e, out, kind, reason)
}

// joinKeys names the issues of the entries before position i.
func joinKeys(built []*batchCand, i int) string {
	var keys []string
	for _, c := range built[:i] {
		keys = append(keys, c.e.Issue.IssueKey)
	}
	return strings.Join(keys, ", ")
}
