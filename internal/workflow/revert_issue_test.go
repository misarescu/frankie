package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/workflow/activities"
)

var revertInput = activities.RevertIssueInput{IssueID: "i-109", IssueKey: "gc-109", ChangeRequestID: "cr-201", Reason: "breaks search", By: "mihai"}

var revertRequest = activities.RevertRequest{RunID: "run-r", StepRunID: "sr-revert", StepID: activities.RevertStepID, Attempt: 1, Number: 201,
	WorkflowID: "revert-cr-201", Coordinator: "revert-cr-201"}

// revertFixture runs RevertIssue against stubbed Activities: started is what
// StartRevert answers, made what RevertMerged does, and queue, when set, is
// the outcome the merge queue signals once the revert is enqueued.
type revertFixture struct {
	env      *testsuite.TestWorkflowEnvironment
	started  activities.RevertStarted
	made     activities.RevertResult
	madeErr  error
	queue    []QueueOutcome
	reverted *activities.RevertRequest
	finish   *activities.RevertFinish
}

func newRevertFixture(t *testing.T) *revertFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &revertFixture{env: s.NewTestWorkflowEnvironment(),
		started: activities.RevertStarted{RunID: "run-r", Request: revertRequest},
		made:    activities.RevertResult{Outcome: activities.RevertEnqueued, ChangeRequestID: "cr-202", Number: 202}}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.StartRevert, mock.Anything, revertInput).Return(func(context.Context, activities.RevertIssueInput) (activities.RevertStarted, error) {
		return f.started, nil
	})
	f.env.OnActivity(a.RevertMerged, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.RevertRequest) (activities.RevertResult, error) {
		f.reverted = &req
		if f.made.Outcome == activities.RevertEnqueued {
			for i, o := range f.queue {
				f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueOutcomeSignal, o) }, time.Duration(i+1)*time.Minute)
			}
		}
		return f.made, f.madeErr
	})
	f.env.OnActivity(a.FinishRevert, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.RevertFinish) error {
		f.finish = &in
		return nil
	})
	return f
}

func (f *revertFixture) run(t *testing.T) RevertIssueResult {
	t.Helper()
	f.env.ExecuteWorkflow(RevertIssue, revertInput)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var out RevertIssueResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// D228: the revert is made and queued; once the queue merged it, the run
// succeeds and the reverted change request is recorded. An outcome of another
// entry is not taken for the revert's.
func TestRevertIssueMerged(t *testing.T) {
	f := newRevertFixture(t)
	f.queue = []QueueOutcome{
		{StepID: "merge", Attempt: 1, Kind: QueueOutcomeRed},
		{StepID: activities.RevertStepID, Attempt: 1, RunID: "run-r", Kind: QueueOutcomeMerged, MergeSHA: "m2"},
	}
	out := f.run(t)
	if !out.Succeeded || out.RunID != "run-r" || out.Number != 202 {
		t.Fatalf("result = %+v", out)
	}
	if f.reverted == nil || f.reverted.StepRunID != "sr-revert" || f.reverted.Number != 201 {
		t.Errorf("reverted = %+v", f.reverted)
	}
	if f.finish == nil || !f.finish.Succeeded || f.finish.RunID != "run-r" || f.finish.StepRunID != "sr-revert" || f.finish.ChangeRequestID != "cr-201" {
		t.Errorf("finish = %+v", f.finish)
	}
}

// D228: a revert the queue does not merge, one that cannot be made, and one
// refused at its start fail with the reason; a revert of a change the base
// branch no longer holds succeeds.
func TestRevertIssueDidNotMerge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(*revertFixture)
		succeed bool
		reason  string
	}{
		{name: "red in the queue", setup: func(f *revertFixture) {
			f.queue = []QueueOutcome{{StepID: activities.RevertStepID, Attempt: 1, Kind: QueueOutcomeRed, Reason: "mise run test failed"}}
		}, reason: "the revert's change request #202 red: mise run test failed"},
		{name: "conflict", setup: func(f *revertFixture) {
			f.made = activities.RevertResult{Outcome: activities.RevertFailed, Reason: "later changes to [search.go] keep the merge from being taken back out cleanly"}
		}, reason: "later changes to [search.go]"},
		{name: "nothing to take out", setup: func(f *revertFixture) {
			f.made = activities.RevertResult{Outcome: activities.RevertNothing, Reason: "the base branch already holds the state before the merge"}
		}, succeed: true, reason: "already holds"},
		{name: "pod failed", setup: func(f *revertFixture) { f.madeErr = errors.New("pod lost") }, reason: "the revert could not be made"},
		{name: "refused with a run", setup: func(f *revertFixture) {
			f.started.Refused = "acme/web is no longer a repository of the project"
		}, reason: "no longer a repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRevertFixture(t)
			tc.setup(f)
			out := f.run(t)
			if out.Succeeded != tc.succeed || !strings.Contains(out.Reason, tc.reason) {
				t.Fatalf("result = %+v", out)
			}
			if f.finish == nil || f.finish.Succeeded != tc.succeed || !strings.Contains(f.finish.Reason, tc.reason) {
				t.Errorf("finish = %+v", f.finish)
			}
		})
	}
}

// D228: a revert refused before any run was recorded ends with the reason and
// records nothing.
func TestRevertIssueRefused(t *testing.T) {
	f := newRevertFixture(t)
	f.started = activities.RevertStarted{Refused: "cannot revert gc-109: change request #201 was reverted already"}
	out := f.run(t)
	if out.Succeeded || out.RunID != "" || !strings.Contains(out.Reason, "reverted already") || f.reverted != nil || f.finish != nil {
		t.Fatalf("result = %+v, reverted %v, finish %+v", out, f.reverted, f.finish)
	}
}

func TestRevertIssueReplaysRecordedHistories(t *testing.T) {
	for _, file := range []string{"revert_issue_merged.json"} {
		t.Run(file, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(RevertIssue)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+file); err != nil {
				t.Fatal(err)
			}
		})
	}
}
