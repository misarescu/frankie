package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

const (
	apiRepo = "misarescu/api"
	webRepo = "misarescu/web"
)

// member is what one member of a set does in its queue: when it turns green, or
// how it leaves instead, and how its merge ends once it is told to.
type member struct {
	readyAfter time.Duration // 0: never turns green
	leaves     string        // a queue outcome kind: leaves at readyAfter instead of turning green
	mergeKind  string        // how its merge ends; "" merges
	mergeAfter time.Duration
}

// setsFixture is the coordinator with its queues played by the test: Activities
// are mocks, and what each queue would signal back is scheduled when the
// coordinator admits a set or tells a queue to merge or release.
type setsFixture struct {
	env       *testsuite.TestWorkflowEnvironment
	admitted  []string // set IDs in the order they were admitted
	decisions []string // "<queue repo>:<kind>:<set>" in the order given
	outcomes  []ChangeSetOutcome
	finished  []activities.ChangeSetFinish
	updates   []activities.ChangeSetUpdate
	reverts   []activities.RevertRequest
	restores  []activities.RestoreRequest
	settles   []activities.SettleRequest
	steps     []string
	ended     map[string]bool

	// plan says what a member does; nil: it turns green after a minute and merges.
	plan func(sub ChangeSetSubmission, repo string) member
	// admit decides admission (nil: admitted).
	admit func(sub ChangeSetSubmission) activities.AdmitResult
	// issueQueued answers the check before the merges (nil: queued).
	issueQueued func() bool
	// revert answers a revert: what preparing it does, and how its change request
	// leaves the queue (nil: made, and merged).
	revert func(req activities.RevertRequest) (activities.RevertResult, string)
	// settle answers what the provider says of a member's change request (nil:
	// not merged); restore what putting a reverted change back does (nil: done).
	settle  func(req activities.SettleRequest) activities.SettleResult
	restore func(req activities.RestoreRequest) activities.RestoreResult

	left map[string]bool // step/attempt of entries that already left their queue
	// subs are the sets of the test in progress, which the queues' answers look up.
	subs []ChangeSetSubmission
}

func memberKey(setID, runID, stepID string, attempt int) string {
	return fmt.Sprintf("%s|%s|%s/%d", setID, runID, stepID, attempt)
}

func newSetsFixture(t *testing.T, opts ...func(*setsFixture)) *setsFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &setsFixture{env: s.NewTestWorkflowEnvironment(), ended: map[string]bool{}, left: map[string]bool{}}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)

	leave := func(setID, runID, stepID string, attempt int, after time.Duration, out QueueOutcome) {
		out.StepID, out.Attempt, out.SetID, out.RunID = stepID, attempt, setID, runID
		f.env.RegisterDelayedCallback(func() {
			f.left[memberKey(setID, runID, stepID, attempt)] = true
			f.env.SignalWorkflow(MergeQueueOutcomeSignal, out)
		}, after)
	}
	f.env.OnActivity(a.AdmitChangeSet, mock.Anything, mock.Anything).Return(func(_ context.Context, sub ChangeSetSubmission) (activities.AdmitResult, error) {
		admitted := activities.AdmitResult{Admitted: true}
		if f.admit != nil {
			if admitted = f.admit(sub); !admitted.Admitted {
				return admitted, nil
			}
		}
		f.admitted = append(f.admitted, sub.SetID)
		if sub.Joint != nil {
			// The coordinator formed this set: the queues' answers look it up.
			f.subs = append(f.subs, sub)
		}
		for _, m := range sub.Members {
			p := member{readyAfter: time.Minute}
			if f.plan != nil {
				p = f.plan(sub, m.Repo)
			}
			e := m.Entry
			switch {
			case p.readyAfter == 0:
			case p.leaves != "":
				leave(sub.SetID, e.RunID, e.StepID, e.Attempt, p.readyAfter, QueueOutcome{Kind: p.leaves, Reason: m.Repo + " " + p.leaves, Feedback: "feedback of " + m.Repo, HeadSHA: e.HeadSHA})
			default:
				f.env.RegisterDelayedCallback(func() {
					f.env.SignalWorkflow(activities.ChangeSetReadySignal, activities.SetReady{SetID: sub.SetID, Repo: m.Repo, StepID: e.StepID, Attempt: e.Attempt, RunID: e.RunID, HeadSHA: e.HeadSHA, BaseSHA: "base-" + m.Repo})
				}, p.readyAfter)
			}
		}
		return admitted, nil
	})
	f.env.OnActivity(a.RecordChangeSet, mock.Anything, mock.Anything).Return(func(_ context.Context, up activities.ChangeSetUpdate) (activities.ChangeSetState, error) {
		f.updates = append(f.updates, up)
		return activities.ChangeSetState{Status: up.Status, IssueQueued: f.issueQueued == nil || f.issueQueued()}, nil
	})
	f.env.OnActivity(a.FinishChangeSet, mock.Anything, mock.Anything).Return(func(_ context.Context, fin activities.ChangeSetFinish) error {
		f.finished = append(f.finished, fin)
		return nil
	})
	f.env.OnActivity(a.StartStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepStart) (string, error) {
		f.steps = append(f.steps, fmt.Sprintf("%s#%d", in.StepID, in.Attempt))
		return fmt.Sprintf("sr-%s-%d", in.StepID, in.Attempt), nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		f.ended[in.StepRunID] = in.Succeeded
		return nil
	})
	f.env.OnActivity(a.RevertMerged, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.RevertRequest) (activities.RevertResult, error) {
		f.reverts = append(f.reverts, req)
		res, leaveKind := activities.RevertResult{Outcome: activities.RevertEnqueued, ChangeRequestID: "revert-" + req.Member.Repo}, QueueOutcomeMerged
		if f.revert != nil {
			res, leaveKind = f.revert(req)
		}
		if res.Outcome == activities.RevertEnqueued {
			leave(req.SetID, req.RunID, req.StepID, req.Attempt, 10*time.Minute, QueueOutcome{Kind: leaveKind, Reason: "revert " + leaveKind})
		}
		return res, nil
	})
	f.env.OnActivity(a.SettleMember, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.SettleRequest) (activities.SettleResult, error) {
		f.settles = append(f.settles, req)
		if f.settle != nil {
			return f.settle(req), nil
		}
		return activities.SettleResult{}, nil
	})
	f.env.OnActivity(a.RestoreBranch, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.RestoreRequest) (activities.RestoreResult, error) {
		f.restores = append(f.restores, req)
		if f.restore != nil {
			return f.restore(req), nil
		}
		return activities.RestoreResult{Outcome: activities.RestoreDone, HeadSHA: "restored-" + req.Member.Repo}, nil
	})
	f.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", MergeQueueDecisionSignal, mock.Anything).Return(
		func(_, queue, _, _ string, arg any) error {
			d := arg.(activities.SetDecision)
			repo := strings.TrimPrefix(queue, "merge-queue/")
			f.decisions = append(f.decisions, fmt.Sprintf("%s:%s:%s", repo, d.Kind, d.SetID))
			// The queue answers: a merge ends as the member's plan says, a release leaves at once.
			for _, sub := range f.subs {
				if sub.SetID != d.SetID {
					continue
				}
				for _, m := range sub.Members {
					if m.Repo != repo || f.left[memberKey(sub.SetID, m.Entry.RunID, m.Entry.StepID, m.Entry.Attempt)] {
						continue
					}
					p := member{}
					if f.plan != nil {
						p = f.plan(sub, repo)
					}
					if d.Kind == activities.DecisionRelease {
						leave(sub.SetID, m.Entry.RunID, m.Entry.StepID, m.Entry.Attempt, time.Minute, QueueOutcome{Kind: QueueOutcomeReleased, Reason: d.Reason})
						continue
					}
					out := QueueOutcome{Kind: cmp.Or(p.mergeKind, QueueOutcomeMerged), MergeSHA: "merge-" + repo, BaseSHA: "base-" + repo, Reason: repo + " " + cmp.Or(p.mergeKind, "merged")}
					leave(sub.SetID, m.Entry.RunID, m.Entry.StepID, m.Entry.Attempt, cmp.Or(p.mergeAfter, time.Minute), out)
				}
			}
			return nil
		})
	f.env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, "", activities.ChangeSetOutcomeSignal, mock.Anything).Return(
		func(_, _, _, _ string, arg any) error {
			f.outcomes = append(f.outcomes, arg.(ChangeSetOutcome))
			return nil
		})
	return f
}

// testSet is a set of one run across the api and the web client, in that order.
func testSet(id, issue string) ChangeSetSubmission {
	sub := ChangeSetSubmission{SetID: id, Coordinator: "change-sets/gc", IssueID: "issue-" + issue, IssueKey: issue, RunID: "run-" + issue,
		WorkflowID: "wf-" + issue, StepID: "merge/api", Attempt: 1}
	for _, repo := range []string{apiRepo, webRepo} {
		dir := repo[strings.Index(repo, "/")+1:]
		in := testInput
		in.IssueKey, in.Repo, in.BaseBranch = issue, repo, "main"
		sub.Members = append(sub.Members, activities.SetMember{Repo: repo, Dir: dir, Entry: QueueEntry{
			Issue: in, RunID: sub.RunID, WorkflowID: sub.WorkflowID, StepID: "merge/" + dir, Attempt: 1, ChangeRequestID: "cr-" + issue + "-" + dir,
			Number: 9, Branch: "agent/" + issue + "/x", HeadSHA: "head-" + dir, SetID: id, Hold: true, ReportTo: "change-sets/gc",
			Method: domain.MergeSquash,
		}})
	}
	return sub
}

func (f *setsFixture) run(t *testing.T, sets ...ChangeSetSubmission) {
	t.Helper()
	f.subs = sets
	f.env.ExecuteWorkflow(ChangeSets, ChangeSetsInput{Project: "gc", Pending: sets})
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("coordinator did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("coordinator failed: %v", err)
	}
}

// M15 (D165, D179): the members merge only when every one is green, one after
// the other in the declared order, each told only after the one before merged.
func TestChangeSetsMergeInTheDeclaredOrder(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			// The web client is green first, the api last: the order of merging is the declared one.
			if repo == apiRepo {
				return member{readyAfter: 20 * time.Minute, mergeAfter: 5 * time.Minute}
			}
			return member{readyAfter: 2 * time.Minute}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))

	want := []string{"misarescu/api:merge:set-1", "misarescu/web:merge:set-1"}
	if !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want %v: nothing merges before every member is green, then api, then web", f.decisions, want)
	}
	if len(f.outcomes) != 1 || f.outcomes[0].Kind != activities.SetOutcomeMerged || f.outcomes[0].StepID != "merge/api" || f.outcomes[0].Attempt != 1 || f.outcomes[0].SetID != "set-1" {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetMerged {
		t.Fatalf("finished = %+v", f.finished)
	}
	for i, m := range f.finished[0].Members {
		if !m.Merged || m.MergeSHA != "merge-"+m.Repo || m.BaseSHA != "base-"+m.Repo || m.BaseBranch != "main" || m.ChangeRequestID != fmt.Sprintf("cr-gc-1-%s", []string{"api", "web"}[i]) {
			t.Errorf("member %d = %+v", i, m)
		}
	}
	var statuses []domain.ChangeSetStatus
	for _, u := range f.updates {
		statuses = append(statuses, u.Status)
	}
	if !slices.Equal(statuses, []domain.ChangeSetStatus{domain.ChangeSetReady, domain.ChangeSetMerging}) {
		t.Errorf("statuses = %v", statuses)
	}
}

// A red member holds the others back: the green ones are released, nothing
// merges, and the run is told which member failed and why, with its feedback.
func TestChangeSetsRedMemberReleasesTheRest(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: 10 * time.Minute, leaves: QueueOutcomeRed}
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))

	if want := []string{"misarescu/api:release:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want only the green api's release", f.decisions)
	}
	if len(f.outcomes) != 1 {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
	o := f.outcomes[0]
	if o.Kind != QueueOutcomeRed || o.Repo != webRepo || o.Feedback != "feedback of "+webRepo || o.Reason != webRepo+" red" {
		t.Errorf("outcome = %+v", o)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetReleased || len(f.reverts) != 0 {
		t.Errorf("finished = %+v, reverts %d", f.finished, len(f.reverts))
	}
	for _, m := range o.Members {
		if m.Merged {
			t.Errorf("member %+v merged although the set was released", m)
		}
	}
}

// A member that never turns green does not hold the set forever: after the
// bound the others are released.
func TestChangeSetsMemberThatNeverTurnsGreenReleasesTheSet(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{} // its CI hangs: it never reports
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if want := []string{"misarescu/api:release:set-1", "misarescu/web:release:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want both released", f.decisions)
	}
	// Its own outcome kind, naming the member that never turned green and nobody else.
	o := f.outcomes[0]
	if len(f.outcomes) != 1 || o.Kind != QueueOutcomeTimedOut || o.Repo != webRepo || o.SetID != "set-1" ||
		!strings.Contains(o.Reason, webRepo+" did not turn green within 8h") || strings.Contains(o.Reason, apiRepo) {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
}

// A set whose issue left the queue is not admitted: no member reaches a queue.
func TestChangeSetsSetWhoseIssueLeftIsNotAdmitted(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.admit = func(ChangeSetSubmission) activities.AdmitResult {
			return activities.AdmitResult{Reason: "the issue left the queue"}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if len(f.admitted) != 0 || len(f.decisions) != 0 || len(f.outcomes) != 1 || f.outcomes[0].Kind != QueueOutcomeDequeued {
		t.Fatalf("admitted %v, decisions %v, outcomes %+v", f.admitted, f.decisions, f.outcomes)
	}
}

// An issue canceled while its set waited is noticed before the first merge.
func TestChangeSetsIssueThatLeftBeforeTheMergesReleasesTheSet(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) { f.issueQueued = func() bool { return false } })
	f.run(t, testSet("set-1", "gc-1"))
	if want := []string{"misarescu/api:release:set-1", "misarescu/web:release:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v", f.decisions)
	}
	if len(f.outcomes) != 1 || f.outcomes[0].Kind != QueueOutcomeDequeued {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
}

// A first merge that fails merged nothing: the set is released, with no revert.
func TestChangeSetsFirstMergeFailingNeedsNoRevert(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == apiRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if want := []string{"misarescu/api:merge:set-1", "misarescu/web:release:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want %v", f.decisions, want)
	}
	if len(f.reverts) != 0 || len(f.outcomes) != 1 || f.outcomes[0].Kind != QueueOutcomeRefused || f.outcomes[0].Repo != apiRepo {
		t.Fatalf("reverts %d, outcomes %+v", len(f.reverts), f.outcomes)
	}
	if f.finished[0].Status != domain.ChangeSetReleased {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A merge that fails after an earlier member merged opens a revert change
// request for it, which takes its repository's queue; once that merged the set
// is reverted and the run is told, with what failed.
func TestChangeSetsPartialMergeFailureRevertsTheMergedMembers(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))

	if want := []string{"misarescu/api:merge:set-1", "misarescu/web:merge:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want %v", f.decisions, want)
	}
	if len(f.reverts) != 1 {
		t.Fatalf("reverts = %+v, want one: the api merged", f.reverts)
	}
	r := f.reverts[0]
	if r.Member.Repo != apiRepo || r.Member.MergeSHA != "merge-"+apiRepo || r.Member.BaseSHA != "base-"+apiRepo || r.StepID != "merge/api-revert" ||
		r.Coordinator != "change-sets/gc" || r.SetID != "set-1" || r.Issue.Repo != apiRepo || r.Branch != "agent/gc-1/x" {
		t.Errorf("revert request = %+v", r)
	}
	if !f.ended["sr-merge/api-revert-1"] {
		t.Errorf("ended = %v: the revert's step succeeds once it merged", f.ended)
	}
	if len(f.outcomes) != 1 {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
	o := f.outcomes[0]
	if o.Kind != activities.SetOutcomeReverted || o.Repo != webRepo || o.FailedKind != QueueOutcomeRefused || !strings.Contains(o.Reason, webRepo+" refused") {
		t.Errorf("outcome = %+v", o)
	}
	if !o.Members[0].Reverted || o.Members[0].Merged || o.Members[1].Merged || o.Members[1].Reverted {
		t.Errorf("members = %+v: the api merged and was reverted, the web never merged", o.Members)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetReverted {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A revert that cannot be made, or does not merge, leaves a base branch with
// part of the change: the set is broken and says so.
func TestChangeSetsRevertThatFailsBreaksTheSet(t *testing.T) {
	failing := func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
	}
	for name, revert := range map[string]func(activities.RevertRequest) (activities.RevertResult, string){
		"cannot be made": func(activities.RevertRequest) (activities.RevertResult, string) {
			return activities.RevertResult{Outcome: activities.RevertFailed, Reason: "later changes keep the merge from being taken back out cleanly"}, ""
		},
		"does not merge": func(activities.RevertRequest) (activities.RevertResult, string) {
			return activities.RevertResult{Outcome: activities.RevertEnqueued, ChangeRequestID: "revert-api"}, QueueOutcomeRed
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetsFixture(t, failing, func(f *setsFixture) { f.revert = revert })
			f.run(t, testSet("set-1", "gc-1"))
			if len(f.outcomes) != 1 || f.outcomes[0].Kind != activities.SetOutcomeBroken || !strings.Contains(f.outcomes[0].Reason, "reverting what merged failed") {
				t.Fatalf("outcomes = %+v", f.outcomes)
			}
			if !f.outcomes[0].Members[0].Merged || f.outcomes[0].Members[0].Reverted {
				t.Errorf("members = %+v: the api is still merged", f.outcomes[0].Members)
			}
			if f.finished[0].Status != domain.ChangeSetBroken {
				t.Errorf("finished = %+v", f.finished)
			}
		})
	}
}

// A base branch that already holds the state before the merge needs no revert
// change request: the member counts as reverted.
func TestChangeSetsNothingToRevertCountsAsReverted(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
		f.revert = func(activities.RevertRequest) (activities.RevertResult, string) {
			return activities.RevertResult{Outcome: activities.RevertNothing}, ""
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if len(f.outcomes) != 1 || f.outcomes[0].Kind != activities.SetOutcomeReverted || !f.outcomes[0].Members[0].Reverted {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
}

// Two sets of two repositories submitted together: only one is admitted at a
// time, so neither holds a head the other needs and both merge, the second
// after the first finished.
func TestChangeSetsTwoSetsOnTheSameRepositoriesDoNotDeadlock(t *testing.T) {
	f := newSetsFixture(t)
	first, second := testSet("set-1", "gc-1"), testSet("set-2", "gc-2")
	second.StepID = "merge/api"
	f.run(t, first, second)

	if !slices.Equal(f.admitted, []string{"set-1", "set-2"}) {
		t.Fatalf("admitted = %v", f.admitted)
	}
	want := []string{"misarescu/api:merge:set-1", "misarescu/web:merge:set-1", "misarescu/api:merge:set-2", "misarescu/web:merge:set-2"}
	if !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want %v: the second set's members enter their queues after the first merged", f.decisions, want)
	}
	if len(f.outcomes) != 2 || !f.outcomes[0].Merged() || !f.outcomes[1].Merged() {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
}

// A set submitted while another is under way waits for it and is admitted after.
func TestChangeSetsSubmissionDuringASetWaits(t *testing.T) {
	f := newSetsFixture(t)
	second := testSet("set-2", "gc-2")
	f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetSubmitSignal, second) }, 30*time.Second)
	f.subs = []ChangeSetSubmission{testSet("set-1", "gc-1"), second}
	f.env.ExecuteWorkflow(ChangeSets, ChangeSetsInput{Project: "gc", Pending: []ChangeSetSubmission{testSet("set-1", "gc-1")}})
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: completed %v, error %v", f.env.IsWorkflowCompleted(), f.env.GetWorkflowError())
	}
	if !slices.Equal(f.admitted, []string{"set-1", "set-2"}) || len(f.outcomes) != 2 || !f.outcomes[0].Merged() || !f.outcomes[1].Merged() {
		t.Fatalf("admitted %v, outcomes %+v", f.admitted, f.outcomes)
	}
}

// A long line of sets continues as new, carrying what is pending.
func TestChangeSetsContinuesAsNew(t *testing.T) {
	f := newSetsFixture(t)
	var sets []ChangeSetSubmission
	for i := range maxChangeSetsPerRun + 2 {
		sets = append(sets, testSet(fmt.Sprintf("set-%d", i), fmt.Sprintf("gc-%d", i)))
	}
	f.subs = sets
	f.env.ExecuteWorkflow(ChangeSets, ChangeSetsInput{Project: "gc", Pending: sets})
	var cont *workflow.ContinueAsNewError
	if err := f.env.GetWorkflowError(); !errors.As(err, &cont) {
		t.Fatalf("error = %v, want continue-as-new", err)
	}
	if len(f.outcomes) != maxChangeSetsPerRun {
		t.Errorf("answered %d sets before continuing", len(f.outcomes))
	}
}

// A queue's hold must outlast the coordinator's own bounds, or a member that
// turned green first is let go while the coordinator still waits for the others
// and reports a timeout that never happened.
func TestChangeSetsHoldOutlastsTheCoordinatorsBounds(t *testing.T) {
	if activities.SetHoldTimeout < activities.SetCollectTimeout+activities.SetMergeTimeout {
		t.Fatalf("hold %s is shorter than collect %s plus a merge %s", activities.SetHoldTimeout, activities.SetCollectTimeout, activities.SetMergeTimeout)
	}
}

// A member that merged by a person's hand while the set waited is merged all
// the same: the set goes on without telling its queue to merge it, and the
// merge commit is read from the provider.
func TestChangeSetsMemberMergedByHandIsAccepted(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: 10 * time.Minute, leaves: QueueOutcomeMerged}
			}
			return member{readyAfter: time.Minute}
		}
		f.settle = func(req activities.SettleRequest) activities.SettleResult {
			return activities.SettleResult{Merged: true, MergeSHA: "by-hand"}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if want := []string{"misarescu/api:merge:set-1"}; !slices.Equal(f.decisions, want) {
		t.Fatalf("decisions = %v, want only the api told to merge", f.decisions)
	}
	if len(f.outcomes) != 1 || !f.outcomes[0].Merged() {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
	m := f.outcomes[0].Members[1]
	if !m.Merged || m.MergeSHA != "by-hand" || len(f.settles) != 1 || f.settles[0].Number != 9 || f.settles[0].HeadSHA != "head-web" {
		t.Errorf("member = %+v, settles %+v", m, f.settles)
	}
}

// A member merged by hand and another that then goes red: what merged is not
// left on its base branch, and is taken out like any member of a failed set.
func TestChangeSetsMemberMergedByHandIsRevertedWithTheSet(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, leaves: QueueOutcomeMerged}
			}
			return member{readyAfter: 10 * time.Minute, leaves: QueueOutcomeRed}
		}
		f.settle = func(activities.SettleRequest) activities.SettleResult {
			return activities.SettleResult{Merged: true, MergeSHA: "by-hand"}
		}
	})
	f.run(t, testSet("set-1", "gc-1"))
	if len(f.reverts) != 1 || f.reverts[0].Member.Repo != webRepo || f.reverts[0].Member.MergeSHA != "by-hand" || f.reverts[0].Member.BaseSHA != "" {
		t.Fatalf("reverts = %+v: the hand-merged web is taken out, its base commit left to the merge's first parent", f.reverts)
	}
	if len(f.outcomes) != 1 || f.outcomes[0].Kind != activities.SetOutcomeReverted || f.outcomes[0].FailedKind != QueueOutcomeRed || f.outcomes[0].Repo != apiRepo || !f.outcomes[0].Members[1].Reverted {
		t.Fatalf("outcomes = %+v", f.outcomes)
	}
}

// A merge whose outcome never comes, or comes as an error after the host merged,
// is settled from the provider: merged, the member counts as merged and the set
// goes on; not merged, the set fails and reverts what did merge. Nothing is left
// unsettled, and the word to merge is taken back so the queue cannot merge it later.
func TestChangeSetsUnsettledMergeIsReadFromTheProvider(t *testing.T) {
	slow := func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeAfter: 3 * time.Hour} // no answer within the bound
			}
			return member{readyAfter: time.Minute}
		}
	}
	t.Run("it merged", func(t *testing.T) {
		f := newSetsFixture(t, slow, func(f *setsFixture) {
			f.settle = func(activities.SettleRequest) activities.SettleResult {
				return activities.SettleResult{Merged: true, MergeSHA: "late"}
			}
		})
		f.run(t, testSet("set-1", "gc-1"))
		if want := []string{"misarescu/api:merge:set-1", "misarescu/web:merge:set-1", "misarescu/web:release:set-1"}; !slices.Equal(f.decisions, want) {
			t.Fatalf("decisions = %v, want the merge word taken back with a release", f.decisions)
		}
		o := f.outcomes[0]
		if !o.Merged() || !o.Members[1].Merged || o.Members[1].MergeSHA != "late" || o.Members[1].BaseSHA != "base-misarescu/web" || len(f.reverts) != 0 {
			t.Fatalf("outcome = %+v, reverts %d", o, len(f.reverts))
		}
	})
	t.Run("it did not", func(t *testing.T) {
		f := newSetsFixture(t, slow)
		f.run(t, testSet("set-1", "gc-1"))
		o := f.outcomes[0]
		if o.Kind != activities.SetOutcomeReverted || o.FailedKind != QueueOutcomeTimedOut || o.Repo != webRepo || !strings.Contains(o.Reason, "did not finish within 1h30m") || len(f.reverts) != 1 {
			t.Fatalf("outcome = %+v, reverts %d", o, len(f.reverts))
		}
	})
	t.Run("the queue gave up after the host merged", func(t *testing.T) {
		f := newSetsFixture(t, func(f *setsFixture) {
			f.plan = func(_ ChangeSetSubmission, repo string) member {
				if repo == webRepo {
					return member{readyAfter: time.Minute, mergeKind: QueueOutcomeError}
				}
				return member{readyAfter: time.Minute}
			}
			f.settle = func(activities.SettleRequest) activities.SettleResult {
				return activities.SettleResult{Merged: true, MergeSHA: "late"}
			}
		})
		f.run(t, testSet("set-1", "gc-1"))
		if o := f.outcomes[0]; !o.Merged() || o.Members[1].MergeSHA != "late" {
			t.Fatalf("outcome = %+v: an error after the host merged is a merge", o)
		}
	})
	t.Run("the queue gave up and the host did not merge", func(t *testing.T) {
		f := newSetsFixture(t, func(f *setsFixture) {
			f.plan = func(_ ChangeSetSubmission, repo string) member {
				if repo == webRepo {
					return member{readyAfter: time.Minute, mergeKind: QueueOutcomeError}
				}
				return member{readyAfter: time.Minute}
			}
		})
		f.run(t, testSet("set-1", "gc-1"))
		if o := f.outcomes[0]; o.Kind != activities.SetOutcomeReverted || o.FailedKind != QueueOutcomeError || len(f.reverts) != 1 {
			t.Fatalf("outcome = %+v, reverts %d", o, len(f.reverts))
		}
	})
}

// A merge method that keeps the branch's commits upstream leaves a reverted
// branch with nothing to merge on the next try: the coordinator puts the change
// back on the branch after the revert merged, and tells the run where the branch
// is. A squash merge leaves the branch as it was and needs nothing.
func TestChangeSetsRestoreTheBranchOfARevertedMember(t *testing.T) {
	fails := func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
	}
	for _, method := range []domain.MergeMethod{domain.MergeCommit, domain.MergeRebase} {
		t.Run(string(method), func(t *testing.T) {
			f := newSetsFixture(t, fails)
			sub := testSet("set-1", "gc-1")
			for i := range sub.Members {
				sub.Members[i].Entry.Method = method
			}
			f.run(t, sub)
			if len(f.restores) != 1 {
				t.Fatalf("restores = %+v, want the reverted api's branch", f.restores)
			}
			r := f.restores[0]
			if r.Member.Repo != apiRepo || r.Member.MergeSHA != "merge-"+apiRepo || r.Member.BaseSHA != "base-"+apiRepo || r.Branch != "agent/gc-1/x" ||
				r.StepID != "merge/api-restore" || r.Method != method {
				t.Errorf("restore request = %+v", r)
			}
			o := f.outcomes[0]
			if o.Kind != activities.SetOutcomeReverted || o.Members[0].RestoredHead != "restored-"+apiRepo || !o.Members[0].Reverted || o.Members[1].RestoredHead != "" {
				t.Errorf("outcome = %+v", o)
			}
			// The revert merges before the branch is restored: the branch goes on top of the reverted base.
			if len(f.steps) < 2 || slices.Index(f.steps, "merge/api-revert#1") > slices.Index(f.steps, "merge/api-restore#1") {
				t.Errorf("steps = %v", f.steps)
			}
		})
	}
	t.Run("squash", func(t *testing.T) {
		f := newSetsFixture(t, fails)
		f.run(t, testSet("set-1", "gc-1"))
		if len(f.restores) != 0 || f.outcomes[0].Kind != activities.SetOutcomeReverted {
			t.Fatalf("restores %+v, outcome %+v", f.restores, f.outcomes[0])
		}
	})
	t.Run("a restore that fails is the coder's to redo, not the set's failure", func(t *testing.T) {
		f := newSetsFixture(t, fails, func(f *setsFixture) {
			f.restore = func(activities.RestoreRequest) activities.RestoreResult {
				return activities.RestoreResult{Outcome: activities.RestoreFailed, Reason: "later changes conflict"}
			}
		})
		sub := testSet("set-1", "gc-1")
		sub.Members[0].Entry.Method = domain.MergeCommit
		f.run(t, sub)
		o := f.outcomes[0]
		if o.Kind != activities.SetOutcomeReverted || o.Members[0].RestoredHead != "" || o.Members[0].RestoreProblem != "later changes conflict" {
			t.Fatalf("outcome = %+v", o)
		}
	})
}

// jointPart is the part of a change set across issues that the run of issue key
// hands over: its one change request, in repo, of a group of two issues.
func jointPart(key, repo string, position, attempt int) ChangeSetSubmission {
	in := testInput
	in.IssueID, in.IssueKey, in.Repo, in.BaseBranch = "id-"+key, key, repo, "main"
	dir := repo[strings.Index(repo, "/")+1:]
	return ChangeSetSubmission{
		Coordinator: "change-sets/gc", IssueID: "id-" + key, IssueKey: key, RunID: "run-" + key, WorkflowID: "wf-" + key, StepID: "enqueue", Attempt: attempt,
		Joint: &activities.JointSubmission{StoryID: "story", Members: []string{"id-gc-1", "id-gc-2"}, Position: position},
		Members: []activities.SetMember{{Repo: repo, Dir: dir, Entry: QueueEntry{
			Issue: in, RunID: "run-" + key, WorkflowID: "wf-" + key, StepID: "enqueue", Attempt: attempt, ChangeRequestID: "cr-" + key,
			Number: 9, Branch: "agent/" + key + "/x", HeadSHA: "head-" + dir, Method: domain.MergeSquash,
		}}},
	}
}

// runJoint starts the coordinator with the first parts and hands over the rest
// at the given delays.
func (f *setsFixture) runJoint(t *testing.T, first []ChangeSetSubmission, later map[time.Duration]ChangeSetSubmission) {
	t.Helper()
	for after, part := range later {
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetSubmitSignal, part) }, after)
	}
	f.env.ExecuteWorkflow(ChangeSets, ChangeSetsInput{Project: "gc", Partials: first})
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("coordinator did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("coordinator failed: %v", err)
	}
}

// outcomeOf is the outcome the run of issue key was told.
func (f *setsFixture) outcomeOf(key string) (ChangeSetOutcome, bool) {
	for _, o := range f.outcomes {
		if o.RunID == "run-"+key {
			return o, true
		}
	}
	return ChangeSetOutcome{}, false
}

// D191, D199: the sub-issues of a story that merge together are two runs that
// reach their merge queue step at different times. The coordinator admits the
// set only when both parts are in, merges the members in the project's
// repository order, whatever order the parts came in, and tells each run
// the outcome under its own step and attempt.
func TestChangeSetsAcrossIssuesMergeOnceEveryPartIsIn(t *testing.T) {
	f := newSetsFixture(t)
	gateway := jointPart("gc-2", webRepo, 2, 3)
	api := jointPart("gc-1", apiRepo, 1, 2)
	f.runJoint(t, []ChangeSetSubmission{gateway}, map[time.Duration]ChangeSetSubmission{20 * time.Minute: api})

	if len(f.admitted) != 1 {
		t.Fatalf("admitted = %v, want one set, formed when the second part arrived", f.admitted)
	}
	if !strings.HasPrefix(f.decisions[0], apiRepo+":merge:") || !strings.HasPrefix(f.decisions[1], webRepo+":merge:") || len(f.decisions) != 2 {
		t.Fatalf("decisions = %v, want the API's merge then the gateway's, in the project's order, though the gateway's part came first", f.decisions)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetMerged {
		t.Fatalf("finished = %+v", f.finished)
	}
	if len(f.outcomes) != 2 {
		t.Fatalf("outcomes = %+v, want one for each run", f.outcomes)
	}
	for _, c := range []struct {
		key     string
		attempt int
	}{{"gc-1", 2}, {"gc-2", 3}} {
		o, ok := f.outcomeOf(c.key)
		if !ok || !o.Merged() || o.StepID != "enqueue" || o.Attempt != c.attempt || o.SetID != f.admitted[0] {
			t.Errorf("outcome of %s = %+v, %v; want merged, under its own step and attempt %d", c.key, o, ok, c.attempt)
		}
	}
	for i, m := range f.finished[0].Members {
		if !m.Merged || m.IssueID != "id-"+[]string{"gc-1", "gc-2"}[i] || m.MergeSHA != "merge-"+m.Repo {
			t.Errorf("member %d = %+v", i, m)
		}
	}
	// The set's own coordinator, issue and run are the first member's.
	if got := f.updates[0]; got.IssueID != "id-gc-1" {
		t.Errorf("update = %+v", got)
	}
}

// A red member releases the green one and none merges; both runs hear it, and
// each can tell whether the failure was its own.
func TestChangeSetsAcrossIssuesRedMemberReleasesTheOther(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: 10 * time.Minute, leaves: QueueOutcomeRed}
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 1), jointPart("gc-2", webRepo, 2, 1)}, nil)

	if len(f.decisions) != 1 || !strings.HasPrefix(f.decisions[0], apiRepo+":release:") {
		t.Fatalf("decisions = %v, want only the green API's release", f.decisions)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetReleased || len(f.reverts) != 0 {
		t.Fatalf("finished = %+v, reverts %d", f.finished, len(f.reverts))
	}
	for _, key := range []string{"gc-1", "gc-2"} {
		o, ok := f.outcomeOf(key)
		if !ok || o.Kind != QueueOutcomeRed || o.FailedIssue != "id-gc-2" || o.Repo != webRepo || o.Feedback != "feedback of "+webRepo {
			t.Errorf("outcome of %s = %+v, %v; want the web's red, naming its issue", key, o, ok)
		}
	}
}

// A merge that fails after the first merged reverts it, in the member's own
// run, and both runs are told the set was reverted.
func TestChangeSetsAcrossIssuesRevertTheMergedMember(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{readyAfter: time.Minute, mergeKind: QueueOutcomeRefused}
			}
			return member{readyAfter: time.Minute}
		}
	})
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 1), jointPart("gc-2", webRepo, 2, 1)}, nil)

	if len(f.reverts) != 1 || f.reverts[0].RunID != "run-gc-1" || f.reverts[0].WorkflowID != "wf-gc-1" || f.reverts[0].Issue.IssueKey != "gc-1" {
		t.Fatalf("reverts = %+v, want the API's, made in its own run", f.reverts)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetReverted {
		t.Fatalf("finished = %+v", f.finished)
	}
	for _, key := range []string{"gc-1", "gc-2"} {
		o, ok := f.outcomeOf(key)
		if !ok || o.Kind != activities.SetOutcomeReverted || o.FailedIssue != "id-gc-2" || o.FailedKind != QueueOutcomeRefused {
			t.Fatalf("outcome of %s = %+v, %v; want reverted, the web's merge refused", key, o, ok)
		}
		var self activities.MemberResult
		for _, m := range o.Members {
			if m.IssueID == "id-"+key {
				self = m
			}
		}
		if (key == "gc-1") != self.Reverted {
			t.Errorf("member %s = %+v, want only the API reverted", key, self)
		}
	}
}

// A group whose other part never comes is not kept for ever: the part is
// dropped once its run's own wait for an outcome has run out.
func TestChangeSetsAcrossIssuesDropAPartWhoseGroupNeverCompletes(t *testing.T) {
	f := newSetsFixture(t)
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 1)}, nil)
	if len(f.admitted) != 0 || len(f.outcomes) != 0 {
		t.Fatalf("admitted %v, outcomes %+v; want nothing for a group of one part", f.admitted, f.outcomes)
	}
}

// A newer part of an issue replaces its older, and an older one that arrives
// late is ignored: the set is formed of what each run waits with now.
func TestChangeSetsAcrossIssuesKeepTheNewestPartOfAnIssue(t *testing.T) {
	f := newSetsFixture(t)
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 2)}, map[time.Duration]ChangeSetSubmission{
		time.Minute:     jointPart("gc-1", apiRepo, 1, 1), // late, older
		2 * time.Minute: jointPart("gc-2", webRepo, 2, 1),
	})
	o, ok := f.outcomeOf("gc-1")
	if !ok || !o.Merged() || o.Attempt != 2 {
		t.Fatalf("outcome of gc-1 = %+v, %v; want merged under the newer attempt 2", o, ok)
	}
}

// D199: a member a person merged by hand before the group formed is merged all
// the same. The set goes on without its queue, merges the other member, and both
// runs are told it merged; the merge commit is read from the provider when the
// change request's own record has none.
func TestChangeSetsAcrossIssuesAdoptAMemberMergedBeforeTheSetFormed(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.admit = func(ChangeSetSubmission) activities.AdmitResult {
			return activities.AdmitResult{Admitted: true, Merged: []activities.HandMerged{{IssueID: "id-gc-2"}}}
		}
		f.plan = func(_ ChangeSetSubmission, repo string) member {
			if repo == webRepo {
				return member{} // never in a queue: a person merged it
			}
			return member{readyAfter: time.Minute}
		}
		f.settle = func(activities.SettleRequest) activities.SettleResult {
			return activities.SettleResult{Merged: true, MergeSHA: "by-hand"}
		}
	})
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 1), jointPart("gc-2", webRepo, 2, 1)}, nil)

	if len(f.decisions) != 1 || !strings.HasPrefix(f.decisions[0], apiRepo+":merge:") {
		t.Fatalf("decisions = %v, want only the API told to merge", f.decisions)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ChangeSetMerged {
		t.Fatalf("finished = %+v, want the set merged", f.finished)
	}
	if m := f.finished[0].Members[1]; !m.Merged || m.MergeSHA != "by-hand" {
		t.Errorf("web member = %+v, want merged at the commit the provider names", m)
	}
	for _, key := range []string{"gc-1", "gc-2"} {
		if o, ok := f.outcomeOf(key); !ok || !o.Merged() {
			t.Errorf("outcome of %s = %+v, %v; want merged", key, o, ok)
		}
	}
}

// D199: the parts of a group must name the same members. A part that names
// others than the newest part does (the story's dependencies changed while its
// run went on) is not formed into a set with it: its run is told and the part
// dropped, rather than the set merging with the wrong members.
func TestChangeSetsAcrossIssuesPartsThatDisagreeOnTheMembersDoNotForm(t *testing.T) {
	f := newSetsFixture(t)
	older := jointPart("gc-1", apiRepo, 1, 1)
	newer := jointPart("gc-2", webRepo, 2, 1)
	newer.Joint.Members = []string{"id-gc-1", "id-gc-2", "id-gc-3"}
	// gc-3's part never comes, so the newer group is not complete either.
	f.runJoint(t, []ChangeSetSubmission{older}, map[time.Duration]ChangeSetSubmission{time.Minute: newer})

	if len(f.admitted) != 0 || len(f.decisions) != 0 {
		t.Fatalf("admitted %v, decisions %v; want no set formed of parts that disagree", f.admitted, f.decisions)
	}
	o, ok := f.outcomeOf("gc-1")
	if !ok || o.Kind != QueueOutcomeDequeued || o.StepID != "enqueue" || o.Attempt != 1 || o.Reason == "" {
		t.Fatalf("outcome of gc-1 = %+v, %v; want its run told it is dequeued, with the reason", o, ok)
	}
	if _, ok := f.outcomeOf("gc-2"); ok {
		t.Errorf("gc-2, whose part names the newest members, was told too: %+v", f.outcomes)
	}
}

// A set that is not admitted, because one run left, is released and every
// member is told, so the others can wait for it to come back.
func TestChangeSetsAcrossIssuesNotAdmittedTellsEveryMember(t *testing.T) {
	f := newSetsFixture(t, func(f *setsFixture) {
		f.admit = func(ChangeSetSubmission) activities.AdmitResult {
			return activities.AdmitResult{Reason: "gc-2: the issue left the queue"}
		}
	})
	f.runJoint(t, []ChangeSetSubmission{jointPart("gc-1", apiRepo, 1, 1), jointPart("gc-2", webRepo, 2, 1)}, nil)
	for _, key := range []string{"gc-1", "gc-2"} {
		o, ok := f.outcomeOf(key)
		if !ok || o.Kind != QueueOutcomeDequeued || o.FailedIssue != "" || o.Reason != "gc-2: the issue left the queue" {
			t.Errorf("outcome of %s = %+v, %v; want dequeued, nobody's failure", key, o, ok)
		}
	}
	if len(f.decisions) != 0 {
		t.Errorf("decisions = %v", f.decisions)
	}
}

// Parts that wait are carried over when the coordinator continues as new.
func TestChangeSetsAcrossIssuesCarryTheirPartsOverContinuingAsNew(t *testing.T) {
	f := newSetsFixture(t)
	var sets []ChangeSetSubmission
	for i := range maxChangeSetsPerRun + 1 {
		sets = append(sets, testSet(fmt.Sprintf("set-%d", i), fmt.Sprintf("gc-%d", i+10)))
	}
	f.subs = sets
	part := jointPart("gc-1", apiRepo, 1, 1)
	f.env.ExecuteWorkflow(ChangeSets, ChangeSetsInput{Project: "gc", Pending: sets, Partials: []ChangeSetSubmission{part}})
	var cont *workflow.ContinueAsNewError
	if err := f.env.GetWorkflowError(); !errors.As(err, &cont) {
		t.Fatalf("error = %v, want continue-as-new", err)
	}
	var next ChangeSetsInput
	if err := converter.GetDefaultDataConverter().FromPayloads(cont.Input, &next); err != nil {
		t.Fatal(err)
	}
	if len(next.Partials) != 1 || next.Partials[0].IssueID != "id-gc-1" || len(next.Pending) != 1 {
		t.Fatalf("next input = %+v, want the waiting part and the set not yet run", next)
	}
}

// Recorded histories (record_test.go) of the coordinator keep replaying.
func TestChangeSetsReplaysRecordedHistories(t *testing.T) {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(ChangeSets)
	for _, f := range []string{"change_sets_merged.json", "change_sets_red_member.json", "change_sets_reverted.json", "change_sets_reverted_restored.json", "change_sets_two_sets.json", "change_sets_joint_merged.json", "change_sets_joint_red_member.json", "change_sets_joint_hand_merged.json"} {
		if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}
