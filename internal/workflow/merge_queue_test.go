package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// queueFixture records what the merge queue asked its Activities to do.
type queueFixture struct {
	// mu guards what the Activities record: the candidates of a batch are
	// checked at once.
	mu       sync.Mutex
	env      *testsuite.TestWorkflowEnvironment
	steps    []string // stepID#attempt
	updates  []activities.BranchUpdateRequest
	gates    []activities.GateRequest
	merges   []activities.QueueMergeRequest
	outcomes map[string]QueueOutcome // issue workflow ID -> outcome signaled
	order    []string                // issue workflow IDs in the order they were answered
	ended    map[string]bool

	state  func(issue activities.IssueRunInput) activities.QueueEntryState
	update func(n int, req activities.BranchUpdateRequest) activities.BranchUpdateResult
	// updateErr, when it returns an error, fails the update Activity.
	updateErr func(req activities.BranchUpdateRequest) error
	gate      func(req activities.GateRequest) activities.GateOutcome
	merge     func(n int, req activities.QueueMergeRequest) activities.QueueMergeResult
	ci        func(req activities.ProviderChecksRequest) activities.GateOutcome
	cis       []activities.ProviderChecksRequest
	// readies records the change set members that reported green (D179);
	// blockUpdate makes the branch update of the issues it names wait until the
	// Activity is canceled.
	readies     []activities.SetReady
	blockUpdate func(issueKey string) bool
	// readyErr, when set, answers the signal that a member is green: it fails it
	// (the coordinator's release stops the signal, which then reports it canceled).
	readyErr func() error
	// sent are all the outcomes, in order, as target: outcome.
	sent []sentOutcome
}

type sentOutcome struct {
	target string
	out    QueueOutcome
}

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaM = "1111111111111111111111111111111111111111" // main
)

func queueEntry(key string, attempt int) QueueEntry {
	in := testInput
	in.IssueKey = key
	return QueueEntry{Issue: in, RunID: "run-" + key, WorkflowID: "issue-" + key, StepID: "enqueue", Attempt: attempt,
		ChangeRequestID: "cr-" + key, Number: 9, Branch: "agent/" + key + "/x", HeadSHA: shaA,
		Gates:  []QueueGate{{StepID: "checks", Commands: []string{"mise run lint", "mise run test"}}},
		Method: domain.MergeSquash, Title: key + ": Add search (#9)", CILogs: domain.CILogLimits{Checks: 1}}
}

func newQueueFixture(t *testing.T, opts ...func(*queueFixture)) *queueFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &queueFixture{env: s.NewTestWorkflowEnvironment(), outcomes: map[string]QueueOutcome{}, ended: map[string]bool{}}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.CheckQueueEntry, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, issue activities.IssueRunInput, _ int) (activities.QueueEntryState, error) {
		if f.state != nil {
			return f.state(issue), nil
		}
		return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestOpen}, nil
	})
	f.env.OnActivity(a.StartStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepStart) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.steps = append(f.steps, fmt.Sprintf("%s#%d", in.StepID, in.Attempt))
		return fmt.Sprintf("sr-%s-%s-%d", in.RunID, in.StepID, in.Attempt), nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ended[in.StepRunID] = in.Succeeded
		return nil
	})
	f.env.OnActivity(a.UpdateBranch, mock.Anything, mock.Anything).Return(func(ctx context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
		f.mu.Lock()
		f.updates = append(f.updates, req)
		n := len(f.updates)
		f.mu.Unlock()
		if f.blockUpdate != nil && f.blockUpdate(req.Issue.IssueKey) {
			<-ctx.Done()
			return activities.BranchUpdateResult{}, ctx.Err()
		}
		if f.updateErr != nil {
			if err := f.updateErr(req); err != nil {
				return activities.BranchUpdateResult{}, err
			}
		}
		if f.update != nil {
			return f.update(n, req), nil
		}
		return activities.BranchUpdateResult{Outcome: activities.BranchUpToDate, HeadSHA: req.HeadSHA, BaseSHA: shaM}, nil
	})
	f.env.OnActivity(a.RunGate, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.GateRequest) (activities.GateOutcome, error) {
		f.mu.Lock()
		f.gates = append(f.gates, req)
		f.mu.Unlock()
		if f.gate != nil {
			return f.gate(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}, nil
	})
	f.env.OnActivity(a.MergeQueued, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.QueueMergeRequest) (activities.QueueMergeResult, error) {
		f.mu.Lock()
		f.merges = append(f.merges, req)
		n := len(f.merges)
		f.mu.Unlock()
		if f.merge != nil {
			return f.merge(n, req), nil
		}
		return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "merge-" + req.Issue.IssueKey}, nil
	})
	f.env.OnActivity(a.AwaitProviderChecks, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ProviderChecksRequest) (activities.GateOutcome, error) {
		f.mu.Lock()
		f.cis = append(f.cis, req)
		f.mu.Unlock()
		if f.ci != nil {
			return f.ci(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "the repo's CI passed (3 checks)"}, nil
	})
	f.env.OnActivity(a.ConflictContext, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ConflictRequest) (string, error) {
		return "### " + strings.Join(req.Files, ", ") + " at " + req.BaseSHA, nil
	})
	f.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", activities.ChangeSetReadySignal, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			f.readies = append(f.readies, arg.(activities.SetReady))
			if f.readyErr != nil {
				return f.readyErr()
			}
			return nil
		})
	f.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", MergeQueueOutcomeSignal, mock.Anything).Return(
		func(_, workflowID, _, _ string, arg any) error {
			out := arg.(QueueOutcome)
			f.sent = append(f.sent, sentOutcome{workflowID, out})
			f.outcomes[workflowID] = out
			f.order = append(f.order, workflowID)
			return nil
		})
	return f
}

func (f *queueFixture) run(t *testing.T, in MergeQueueInput) {
	t.Helper()
	f.env.ExecuteWorkflow(MergeQueue, in)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("queue did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("queue failed: %v", err)
	}
}

// M6 (D87): change requests merge one at a time in arrival order. One already
// up to date merges at the commit its run checked; one whose branch the update
// changed passes the command gates again on the new commit first.
func TestMergeQueueMergesInOrder(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.update = func(_ int, req activities.BranchUpdateRequest) activities.BranchUpdateResult {
			if req.Issue.IssueKey == "gc-2" {
				return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: shaB, BaseSHA: shaM}
			}
			return activities.BranchUpdateResult{Outcome: activities.BranchUpToDate, HeadSHA: req.HeadSHA, BaseSHA: shaM}
		}
	})
	// gc-1 is pending from the queue's last run; gc-2 arrives as a signal.
	f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueEnqueueSignal, queueEntry("gc-2", 1)) }, 0)
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{queueEntry("gc-1", 1)}})

	if !slices.Equal(f.order, []string{"issue-gc-1", "issue-gc-2"}) {
		t.Fatalf("answered %v", f.order)
	}
	for _, id := range f.order {
		if o := f.outcomes[id]; !o.Merged() || o.MergeSHA != "merge-"+strings.TrimPrefix(id, "issue-") || o.StepID != "enqueue" {
			t.Errorf("%s: %+v", id, o)
		}
	}
	if len(f.gates) != 1 || f.gates[0].CommitSHA != shaB || f.gates[0].StepID != "enqueue-checks" ||
		strings.Join(f.gates[0].Commands, ";") != "mise run lint;mise run test" || f.gates[0].Branch != "agent/gc-2/x" {
		t.Errorf("gates = %+v; want only gc-2's updated commit checked", f.gates)
	}
	if len(f.merges) != 2 || f.merges[0].HeadSHA != shaA || f.merges[1].HeadSHA != shaB || f.merges[1].BaseSHA != shaM ||
		f.merges[1].Method != domain.MergeSquash || f.merges[1].Title != "gc-2: Add search (#9)" {
		t.Errorf("merges = %+v", f.merges)
	}
	if len(f.cis) != 2 || f.cis[0].HeadSHA != shaA || f.cis[1].HeadSHA != shaB || f.cis[1].Logs != (domain.CILogLimits{Checks: 1}) {
		t.Errorf("CI waited for %+v; want each commit about to merge, with the project's log limits", f.cis)
	}
	if got := strings.Join(f.steps, ","); got != "enqueue-update#1,enqueue-ci#1,enqueue-merge#1,enqueue-update#1,enqueue-checks#1,enqueue-ci#1,enqueue-merge#1" {
		t.Errorf("steps = %s", got)
	}
}

// What leaves the queue without a merge, and why.
func TestMergeQueueOutcomes(t *testing.T) {
	tests := []struct {
		name       string
		state      func(activities.IssueRunInput) activities.QueueEntryState
		update     func(int, activities.BranchUpdateRequest) activities.BranchUpdateResult
		gate       func(activities.GateRequest) activities.GateOutcome
		merge      func(int, activities.QueueMergeRequest) activities.QueueMergeResult
		ci         func(activities.ProviderChecksRequest) activities.GateOutcome
		want       QueueOutcome
		wantMerges int
	}{
		{
			name: "conflict goes back with the files",
			update: func(int, activities.BranchUpdateRequest) activities.BranchUpdateResult {
				return activities.BranchUpdateResult{Outcome: activities.BranchConflict, BaseSHA: shaM, Conflicts: []string{"web/App.jsx"}}
			},
			want: QueueOutcome{Kind: QueueOutcomeConflict, Conflicts: []string{"web/App.jsx"}, HeadSHA: shaA, Feedback: "### web/App.jsx at " + shaM},
		},
		{
			name: "red after the update goes back with the gate's feedback",
			update: func(int, activities.BranchUpdateRequest) activities.BranchUpdateResult {
				return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: shaB, BaseSHA: shaM}
			},
			gate: func(req activities.GateRequest) activities.GateOutcome {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "mise run test failed (exit 1)", Feedback: "FAIL TestShelves"}
			},
			want: QueueOutcome{Kind: QueueOutcomeRed, Feedback: "FAIL TestShelves", HeadSHA: shaB},
		},
		{
			name: "the repo's CI fails where Frankie's checks passed",
			ci: func(req activities.ProviderChecksRequest) activities.GateOutcome {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "the repo's CI failed: test (node 22)", Feedback: "- test (node 22): 2 failed"}
			},
			want: QueueOutcome{Kind: QueueOutcomeRed, Feedback: "- test (node 22): 2 failed", HeadSHA: shaA},
		},
		{
			name: "the repo's CI does not finish",
			ci: func(req activities.ProviderChecksRequest) activities.GateOutcome {
				return activities.GateOutcome{StepRunID: req.StepRunID, Inconclusive: true, Summary: "the repo's CI did not finish within 1h0m0s"}
			},
			want: QueueOutcome{Kind: QueueOutcomeError, HeadSHA: shaA},
		},
		{
			name: "a branch pushed to while queued",
			update: func(int, activities.BranchUpdateRequest) activities.BranchUpdateResult {
				return activities.BranchUpdateResult{Outcome: activities.BranchMoved, HeadSHA: shaB}
			},
			want: QueueOutcome{Kind: QueueOutcomeMoved, HeadSHA: shaB},
		},
		{
			name: "a canceled issue is skipped",
			state: func(activities.IssueRunInput) activities.QueueEntryState {
				return activities.QueueEntryState{Queued: false}
			},
			want: QueueOutcome{Kind: QueueOutcomeDequeued, HeadSHA: shaA},
		},
		{
			name: "merged by hand while queued",
			state: func(activities.IssueRunInput) activities.QueueEntryState {
				return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestMerged}
			},
			want: QueueOutcome{Kind: QueueOutcomeMerged, HeadSHA: shaA},
		},
		{
			name: "closed by hand while queued",
			state: func(activities.IssueRunInput) activities.QueueEntryState {
				return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestClosed}
			},
			want: QueueOutcome{Kind: QueueOutcomeClosed, HeadSHA: shaA},
		},
		{
			name: "the provider refuses",
			merge: func(int, activities.QueueMergeRequest) activities.QueueMergeResult {
				return activities.QueueMergeResult{Outcome: activities.QueueRefused, Reason: "branch protection"}
			},
			want: QueueOutcome{Kind: QueueOutcomeRefused, HeadSHA: shaA}, wantMerges: 1,
		},
		{
			name: "the base keeps moving",
			merge: func(int, activities.QueueMergeRequest) activities.QueueMergeResult {
				return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved}
			},
			want: QueueOutcome{Kind: QueueOutcomeBusy, HeadSHA: shaA}, wantMerges: maxMergeTries,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueFixture(t, func(f *queueFixture) {
				f.state, f.update, f.gate, f.merge, f.ci = tt.state, tt.update, tt.gate, tt.merge, tt.ci
			})
			f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{queueEntry("gc-1", 1)}})
			got := f.outcomes["issue-gc-1"]
			if got.Kind != tt.want.Kind || got.Feedback != tt.want.Feedback || got.HeadSHA != tt.want.HeadSHA ||
				!slices.Equal(got.Conflicts, tt.want.Conflicts) || got.Merged() != (tt.want.Kind == QueueOutcomeMerged) {
				t.Errorf("outcome = %+v, want %+v", got, tt.want)
			}
			if got.Kind != QueueOutcomeMerged && got.Reason == "" {
				t.Error("an outcome without a merge says nothing about why")
			}
			if len(f.merges) != tt.wantMerges {
				t.Errorf("%d merges, want %d", len(f.merges), tt.wantMerges)
			}
		})
	}
}

// The base branch moved between the update and the merge: the queue takes
// it in and checks again, recording the second try as the next attempt.
func TestMergeQueueUpdatesAgainWhenTheBaseMoved(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.update = func(n int, req activities.BranchUpdateRequest) activities.BranchUpdateResult {
			return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: fmt.Sprintf("%040d", n), BaseSHA: fmt.Sprintf("m%039d", n)}
		}
		f.merge = func(n int, _ activities.QueueMergeRequest) activities.QueueMergeResult {
			if n == 1 {
				return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved}
			}
			return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "m"}
		}
	})
	// The issue's second time in the queue: its steps' attempts follow its first.
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{queueEntry("gc-1", 2)}})
	if o := f.outcomes["issue-gc-1"]; !o.Merged() || o.Attempt != 2 {
		t.Fatalf("outcome = %+v", o)
	}
	if len(f.updates) != 2 || f.updates[1].HeadSHA != fmt.Sprintf("%040d", 1) {
		t.Errorf("updates = %+v; the second starts from the first's push", f.updates)
	}
	if f.merges[1].HeadSHA != fmt.Sprintf("%040d", 2) || f.merges[1].BaseSHA != fmt.Sprintf("m%039d", 2) {
		t.Errorf("second merge = %+v", f.merges[1])
	}
	want := "enqueue-update#4,enqueue-checks#4,enqueue-ci#4,enqueue-merge#4,enqueue-update#5,enqueue-checks#5,enqueue-ci#5,enqueue-merge#5"
	if got := strings.Join(f.steps, ","); got != want {
		t.Errorf("steps = %s\nwant    %s", got, want)
	}
}

// An issue enqueued again replaces its waiting entry; a failing Activity ends
// the entry with an error and the queue goes on.
func TestMergeQueueReplacesAndSurvivesErrors(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.updateErr = func(r activities.BranchUpdateRequest) error {
			if r.Issue.IssueKey == "gc-1" {
				return temporal.NewNonRetryableApplicationError("pod failed", "pod", errors.New("boom"))
			}
			return nil
		}
	})
	newer := queueEntry("gc-2", 2)
	newer.HeadSHA = shaB
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{queueEntry("gc-1", 1), queueEntry("gc-2", 1)}})
	if o := f.outcomes["issue-gc-1"]; o.Kind != QueueOutcomeError || !strings.Contains(o.Reason, "pod failed") {
		t.Errorf("gc-1 = %+v", o)
	}
	if o := f.outcomes["issue-gc-2"]; !o.Merged() {
		t.Errorf("gc-2 = %+v; an error must not stop the queue", o)
	}
	if len(f.ended) != 1 {
		t.Errorf("ended %v; the failed update's step must be ended", f.ended)
	}

	g := newQueueFixture(t)
	g.env.RegisterDelayedCallback(func() { g.env.SignalWorkflow(MergeQueueEnqueueSignal, newer) }, 0)
	g.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{queueEntry("gc-1", 1), queueEntry("gc-2", 1)}})
	if o := g.outcomes["issue-gc-2"]; o.Attempt != 2 || len(g.order) != 2 {
		t.Errorf("gc-2 answered %d times, last %+v; the newer entry replaces the older", len(g.order), o)
	}
}

// A long queue continues as new, carrying what is still pending.
func TestMergeQueueContinuesAsNew(t *testing.T) {
	f := newQueueFixture(t)
	var pending []QueueEntry
	for i := range maxQueueEntriesPerRun + 2 {
		pending = append(pending, queueEntry(fmt.Sprintf("gc-%d", i+1), 1))
	}
	f.env.ExecuteWorkflow(MergeQueue, MergeQueueInput{Repo: "r", Pending: pending})
	var cont *workflow.ContinueAsNewError
	if err := f.env.GetWorkflowError(); !errors.As(err, &cont) {
		t.Fatalf("error = %v, want continue-as-new", err)
	}
	if len(f.order) != maxQueueEntriesPerRun {
		t.Errorf("answered %d before continuing", len(f.order))
	}
}

// Recorded histories (record_test.go) keep replaying as the queue changes,
// with the entries query handler (D156) registered: it adds no command.
func TestMergeQueueReplaysRecordedHistories(t *testing.T) {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(MergeQueue)
	for _, f := range []string{"merge_queue_base_moved_then_merged.json", "merge_queue_conflict.json", "merge_queue_ci_failed.json", "merge_queue_set_member_merged.json", "merge_queue_set_member_released.json", "merge_queue_batch_merged.json", "merge_queue_batch_middle_red.json", "merge_queue_suites_updated.json", "merge_queue_suites_unchanged.json"} {
		if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

// setEntry is a change set member (D179): it holds the queue's head once it is
// green, and reports to the project's coordinator.
func setEntry(key string, attempt int) QueueEntry {
	e := queueEntry(key, attempt)
	e.SetID, e.Hold, e.ReportTo = "set-1", true, "change-sets/gc"
	return e
}

// M15 (D179): a member that is green tells its coordinator and holds the head
// of the queue until it is told to merge; the entries behind it wait. Its
// merge asks for no release, as the set's completion does, and reports the base
// commit it merged onto for a revert.
func TestMergeQueueHoldsAGreenMemberUntilTheSetMerges(t *testing.T) {
	f := newQueueFixture(t)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionMerge})
	}, 30*time.Minute)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1), queueEntry("gc-2", 1)}})

	if len(f.readies) != 1 || f.readies[0].SetID != "set-1" || f.readies[0].Repo != "misarescu/Goodreads-Clone" || f.readies[0].HeadSHA != shaA ||
		f.readies[0].BaseSHA != shaM || f.readies[0].StepID != "enqueue" || f.readies[0].Attempt != 1 {
		t.Fatalf("readies = %+v", f.readies)
	}
	if len(f.sent) != 2 || f.sent[0].target != "change-sets/gc" || f.sent[1].target != "issue-gc-2" {
		t.Fatalf("outcomes = %+v: the member answers its coordinator, then the next entry is worked on", f.sent)
	}
	if o := f.sent[0].out; !o.Merged() || o.MergeSHA != "merge-gc-1" || o.BaseSHA != shaM {
		t.Errorf("member outcome = %+v", o)
	}
	if len(f.merges) != 2 || !f.merges[0].NoRelease || f.merges[1].NoRelease {
		t.Errorf("merges = %+v: only a set's member leaves its release to the set", f.merges)
	}
}

// A release for the held member lets the head go: it leaves the queue without
// merging, whatever it has checked, and the next entry is worked on.
func TestMergeQueueReleaseLetsAHeldHeadGo(t *testing.T) {
	f := newQueueFixture(t)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionRelease, Reason: "web went red"})
	}, 30*time.Minute)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1), queueEntry("gc-2", 1)}})
	if len(f.sent) != 2 || f.sent[0].out.Kind != QueueOutcomeReleased || f.sent[0].out.Reason != "web went red" || !f.sent[1].out.Merged() {
		t.Fatalf("outcomes = %+v", f.sent)
	}
	if len(f.merges) != 1 || f.merges[0].Issue.IssueKey != "gc-2" {
		t.Errorf("merges = %+v: the released member must not merge", f.merges)
	}
}

// A coordinator that never answers does not stall the repository: the hold is
// bounded, and what ends it says the change set did not decide, not that the
// change failed.
func TestMergeQueueHoldIsBounded(t *testing.T) {
	f := newQueueFixture(t)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1), queueEntry("gc-2", 1)}})
	if len(f.sent) != 2 || f.sent[0].out.Kind != QueueOutcomeTimedOut || !strings.Contains(f.sent[0].out.Reason, "did not decide") || !f.sent[1].out.Merged() {
		t.Fatalf("outcomes = %+v", f.sent)
	}
}

// A member that turned green first waits for the others for as long as the
// coordinator does (8 hours), and the merges after it: its hold must not end
// earlier, or a set whose last member turns green at 7 hours is released by
// the queue's timer and reported as a timeout nobody asked for.
func TestMergeQueueHoldOutlastsTheTimeTheSetHasToTurnGreen(t *testing.T) {
	f := newQueueFixture(t)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionMerge})
	}, 7*time.Hour)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1)}})
	if len(f.sent) != 1 || !f.sent[0].out.Merged() || len(f.merges) != 1 {
		t.Fatalf("outcomes = %+v, merges %d: the member was let go before the set could decide", f.sent, len(f.merges))
	}
}

// A release for a member still waiting behind another entry takes it out of the
// queue, so it never becomes the head.
func TestMergeQueueReleaseTakesAWaitingMemberOut(t *testing.T) {
	f := newQueueFixture(t)
	other := queueEntry("gc-2", 1)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionRelease, Reason: "red"})
	}, 0)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{other, setEntry("gc-1", 1)}})
	if len(f.sent) != 2 || f.sent[0].out.Kind != QueueOutcomeReleased || f.sent[0].target != "change-sets/gc" || f.sent[1].target != "issue-gc-2" {
		t.Fatalf("outcomes = %+v", f.sent)
	}
	if len(f.merges) != 1 || len(f.readies) != 0 {
		t.Errorf("merges %d, readies %d: the released member was never checked", len(f.merges), len(f.readies))
	}
}

// A release that comes while the member is still being checked stops the checks.
func TestMergeQueueReleaseStopsTheChecks(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) { f.blockUpdate = func(key string) bool { return key == "gc-1" } })
	f.env.SetTestTimeout(30 * time.Second)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionRelease, Reason: "red"})
	}, 0)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1), queueEntry("gc-2", 1)}})
	if len(f.sent) != 2 || f.sent[0].out.Kind != QueueOutcomeReleased || f.sent[0].out.Reason != "red" || !f.sent[1].out.Merged() {
		t.Fatalf("outcomes = %+v", f.sent)
	}
	if len(f.readies) != 0 {
		t.Errorf("readies = %+v: a stopped member is not green", f.readies)
	}
}

// A member that fails its checks leaves with the outcome a single entry would
// have, and never holds the head.
func TestMergeQueueRedMemberDoesNotHold(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.ci = func(req activities.ProviderChecksRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "the repo's CI failed", Feedback: "tests failed"}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1)}})
	if len(f.sent) != 1 || f.sent[0].target != "change-sets/gc" || f.sent[0].out.Kind != QueueOutcomeRed || len(f.readies) != 0 {
		t.Fatalf("outcomes = %+v, readies %+v", f.sent, f.readies)
	}
}

// A base branch that moved while the set waited is not taken in again: the set
// turned green on a commit it can no longer merge, and its coordinator decides.
func TestMergeQueueHeldMemberReportsABaseThatMoved(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.merge = func(int, activities.QueueMergeRequest) activities.QueueMergeResult {
			return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved, Reason: "main moved"}
		}
	})
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionMerge})
	}, 30*time.Minute)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1)}})
	if len(f.merges) != 1 || len(f.sent) != 1 || f.sent[0].out.Kind != QueueOutcomeBusy || f.sent[0].out.Reason != "main moved" {
		t.Fatalf("merges %d, outcomes %+v", len(f.merges), f.sent)
	}
}

// A revert change request takes the queue like any other and answers its
// coordinator, without holding.
func TestMergeQueueRevertIsAnOrdinaryEntry(t *testing.T) {
	f := newQueueFixture(t)
	e := queueEntry("gc-1", 1)
	e.SetID, e.Revert, e.ReportTo = "set-1", true, "change-sets/gc"
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})
	if len(f.sent) != 1 || f.sent[0].target != "change-sets/gc" || !f.sent[0].out.Merged() || len(f.readies) != 0 {
		t.Fatalf("outcomes = %+v, readies %+v", f.sent, f.readies)
	}
	if len(f.merges) != 1 || !f.merges[0].NoRelease {
		t.Errorf("merges = %+v: a revert asks for no release", f.merges)
	}
}

// A revert change request sits on the base tip, so its update changes nothing,
// yet nothing of Frankie's has checked it: its command gates run on its head
// before it merges (invariant 2), and a red one does not merge.
func TestMergeQueueRevertRunsTheGatesOnItsHead(t *testing.T) {
	e := queueEntry("gc-1", 1)
	e.SetID, e.Revert, e.ReportTo = "set-1", true, "change-sets/gc"

	f := newQueueFixture(t)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})
	if len(f.gates) != 1 || f.gates[0].CommitSHA != shaA || f.gates[0].Branch != e.Branch {
		t.Fatalf("gates = %+v: an up to date revert is checked on its head", f.gates)
	}
	if len(f.merges) != 1 {
		t.Fatalf("merges = %+v", f.merges)
	}

	red := newQueueFixture(t, func(f *queueFixture) {
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "tests failed", Feedback: "tests failed"}
		}
	})
	red.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})
	if len(red.merges) != 0 || len(red.sent) != 1 || red.sent[0].out.Kind != QueueOutcomeRed {
		t.Fatalf("merges %d, outcomes %+v: a revert that fails the gates must not merge", len(red.merges), red.sent)
	}
}

// A change set whose issue was canceled while its reverts were queued must still
// be taken back out: the status of the issue is not asked about a revert.
func TestMergeQueueRevertIgnoresTheIssueStatus(t *testing.T) {
	e := queueEntry("gc-1", 1)
	e.SetID, e.Revert, e.ReportTo = "set-1", true, "change-sets/gc"
	f := newQueueFixture(t, func(f *queueFixture) {
		f.state = func(activities.IssueRunInput) activities.QueueEntryState {
			return activities.QueueEntryState{Queued: false, ChangeRequest: domain.ChangeRequestOpen}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})
	if len(f.sent) != 1 || !f.sent[0].out.Merged() || len(f.merges) != 1 {
		t.Fatalf("outcomes %+v, merges %d: the revert of a canceled issue merges", f.sent, len(f.merges))
	}

	// A member of a set, and any other entry, still leaves when its issue did.
	m := setEntry("gc-2", 1)
	g := newQueueFixture(t, func(f *queueFixture) {
		f.state = func(activities.IssueRunInput) activities.QueueEntryState {
			return activities.QueueEntryState{Queued: false, ChangeRequest: domain.ChangeRequestOpen}
		}
	})
	g.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{m}})
	if len(g.sent) != 1 || g.sent[0].out.Kind != QueueOutcomeDequeued {
		t.Fatalf("outcomes = %+v", g.sent)
	}
}

// An Activity that retried can signal the same member twice: the copy of the
// entry being worked on is dropped, not queued behind it.
func TestMergeQueueDropsADuplicateOfTheEntryInProgress(t *testing.T) {
	f := newQueueFixture(t)
	f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueEnqueueSignal, setEntry("gc-1", 1)) }, 10*time.Minute)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionMerge})
	}, 30*time.Minute)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1)}})
	if len(f.sent) != 1 || len(f.merges) != 1 || len(f.readies) != 1 {
		t.Fatalf("outcomes %+v, merges %d, readies %d: the duplicate was worked on again", f.sent, len(f.merges), len(f.readies))
	}
}

// A release that stops the signal telling the coordinator the member is green is
// the reason the member left, not the cancellation the signal reports.
func TestMergeQueueReleaseWhileReportingGreenKeepsTheReleaseReason(t *testing.T) {
	f := newQueueFixture(t)
	f.readyErr = func() error {
		f.env.SignalWorkflow(MergeQueueDecisionSignal, activities.SetDecision{SetID: "set-1", Kind: activities.DecisionRelease, Reason: "web went red"})
		return errors.New("canceled")
	}
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{setEntry("gc-1", 1)}})
	if len(f.sent) != 1 || f.sent[0].out.Kind != QueueOutcomeReleased || f.sent[0].out.Reason != "web went red" {
		t.Fatalf("outcomes = %+v", f.sent)
	}
}

// suitesEntry is queueEntry whose gate hands the queue suites (M20, D244): lint
// passed in the run at the entry's head, web was skipped for its paths there,
// and queue-only never runs before the queue.
func suitesEntry(key string, attempt int) QueueEntry {
	e := queueEntry(key, attempt)
	repo := e.Issue.Repo
	suite := func(name, checked string) activities.QueueSuite {
		return activities.QueueSuite{SuiteRun: activities.SuiteRun{Name: name, Repo: repo, Commands: []string{"run " + name}}, CheckedSHA: checked}
	}
	e.Gates = []QueueGate{{StepID: "checks", Suites: []activities.QueueSuite{
		suite("lint", shaA), suite("queue-only", ""), suite("web", ""),
		{SuiteRun: activities.SuiteRun{Name: "elsewhere", Repo: "misarescu/Other", Commands: []string{"x"}}},
	}}}
	return e
}

func gateSuiteNames(g activities.GateRequest) string {
	var names []string
	for _, s := range g.Suites {
		names = append(names, s.Name)
	}
	return strings.Join(names, ",")
}

// M20 (D244): a change request the queue did not change runs the suites its run
// did not pass at its head, those the run skipped for their paths, and the queue
// ignores paths: nothing it has not checked merges.
func TestMergeQueueRunsTheSuitesTheRunDidNotCheck(t *testing.T) {
	f := newQueueFixture(t)
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{suitesEntry("gc-1", 1)}})

	if f.outcomes["issue-gc-1"].Kind != QueueOutcomeMerged {
		t.Fatalf("outcome = %+v", f.outcomes["issue-gc-1"])
	}
	if len(f.gates) != 1 || gateSuiteNames(f.gates[0]) != "queue-only,web" || len(f.gates[0].Commands) != 0 || f.gates[0].CommitSHA != shaA {
		t.Fatalf("gates = %+v, want queue-only and web, unfiltered, on the entry's head", f.gates)
	}
	for _, s := range f.gates[0].Suites {
		if s.Skip != "" {
			t.Errorf("suite %s sent skipped: the queue ignores paths", s.Name)
		}
	}
}

// A suite the run passed at the head the queue checks does not run again: no
// gate at all.
func TestMergeQueueRunsNothingWhenEverySuiteWasChecked(t *testing.T) {
	f := newQueueFixture(t)
	e := suitesEntry("gc-1", 1)
	e.Gates[0].Suites = e.Gates[0].Suites[:1]
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{e}})
	if f.outcomes["issue-gc-1"].Kind != QueueOutcomeMerged || len(f.gates) != 0 {
		t.Errorf("outcome %+v, gates %+v: want a merge without a gate", f.outcomes["issue-gc-1"], f.gates)
	}
}

// When the queue's update changed the branch every suite runs again on the new
// commit, those the run passed too, in the entry's repository only.
func TestMergeQueueRunsEverySuiteOnAnUpdatedBranch(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.update = func(int, activities.BranchUpdateRequest) activities.BranchUpdateResult {
			return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: shaB, BaseSHA: shaM}
		}
	})
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{suitesEntry("gc-1", 1)}})
	if len(f.gates) != 1 || gateSuiteNames(f.gates[0]) != "lint,queue-only,web" || f.gates[0].CommitSHA != shaB {
		t.Fatalf("gates = %+v", f.gates)
	}
}

// A suite that fails in the queue sends the change request back red, naming it.
func TestMergeQueueSuiteFailure(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "web: bun test exited 1", Feedback: "web failed"}
		}
	})
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{suitesEntry("gc-1", 1)}})
	out := f.outcomes["issue-gc-1"]
	if out.Kind != QueueOutcomeRed || !strings.Contains(out.Reason, "web: bun test exited 1") || out.Feedback != "web failed" || len(f.merges) != 0 {
		t.Errorf("outcome = %+v, merges %d", out, len(f.merges))
	}
}

// A revert is checked by nobody before the queue: every suite runs.
func TestMergeQueueRunsEverySuiteOnARevert(t *testing.T) {
	f := newQueueFixture(t)
	e := suitesEntry("gc-1", 1)
	e.Revert = true
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{e}})
	if len(f.gates) != 1 || gateSuiteNames(f.gates[0]) != "lint,queue-only,web" {
		t.Errorf("gates = %+v", f.gates)
	}
}
