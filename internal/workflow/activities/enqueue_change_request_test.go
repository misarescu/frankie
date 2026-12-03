package activities

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// queueCall is one signal-with-start.
type queueCall struct {
	id, signal string
	entry      QueueEntry
	opts       client.StartWorkflowOptions
	workflow   any
	input      MergeQueueInput
}

// fakeQueue records signal-with-start calls.
type fakeQueue struct {
	calls []queueCall
	err   error
}

func (q *fakeQueue) SignalWithStartWorkflow(_ context.Context, id, signal string, arg any, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	q.calls = append(q.calls, queueCall{id, signal, arg.(QueueEntry), opts, wf, args[0].(MergeQueueInput)})
	return nil, q.err
}

func enqueueFixture(t *testing.T) (*queueFixture, *fakeQueue, EnqueueRequest) {
	t.Helper()
	f := newQueueActivityFixture(t)
	q := &fakeQueue{}
	f.a.Queue, f.a.TaskQueue = q, "frankie"
	id := f.step(t, "merge", domain.StepAction)
	return f, q, EnqueueRequest{Issue: f.in, RunID: f.run.RunID, StepRunID: id, WorkflowID: "issue-gc-1", StepID: "merge", Attempt: 1,
		Branch: f.run.Branch, HeadSHA: queuedHead, Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run test"}}}, Method: domain.MergeSquash}
}

// M6 (D88): enqueueing queues the issue and signals its repo's queue with the
// run's open change request, starting the queue if it is not running.
func TestEnqueueChangeRequest(t *testing.T) {
	f, q, req := enqueueFixture(t)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err != nil {
		t.Fatal(err)
	}
	if len(q.calls) != 1 {
		t.Fatalf("calls = %d", len(q.calls))
	}
	c := q.calls[0]
	if c.id != "merge-queue/misarescu/Goodreads-Clone" || c.signal != MergeQueueEnqueueSignal || c.opts.ID != c.id || c.opts.TaskQueue != "frankie" ||
		c.workflow != "MergeQueue" || c.input.Repo != "misarescu/Goodreads-Clone" {
		t.Errorf("call = %+v", c)
	}
	e := c.entry
	if e.ChangeRequestID != f.cr.ID.String() || e.Number != 9 || e.HeadSHA != queuedHead || e.WorkflowID != "issue-gc-1" ||
		e.Title != "gc-1: Add search (#9)" || len(e.Gates) != 1 || e.Method != domain.MergeSquash {
		t.Errorf("entry = %+v", e)
	}
	issue, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(f.in.IssueID))
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(req.StepRunID))
	if issue.Status != domain.IssueQueued || step.Status != domain.ExecRunning || step.CommitSHA != queuedHead {
		t.Errorf("issue %s, step %s at %q", issue.Status, step.Status, step.CommitSHA)
	}
	// A retry signals again; the queue replaces the entry.
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err != nil || len(q.calls) != 2 {
		t.Errorf("retry: %v, calls %d", err, len(q.calls))
	}
}

func TestEnqueueChangeRequestFails(t *testing.T) {
	t.Run("no open change request for the branch", func(t *testing.T) {
		f, q, req := enqueueFixture(t)
		if err := f.a.Store.RecordChangeRequestClosed(t.Context(), f.cr.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err == nil || len(q.calls) != 0 {
			t.Fatalf("enqueued a closed change request: %v", err)
		}
	})
	t.Run("the queue cannot be signaled", func(t *testing.T) {
		f, q, req := enqueueFixture(t)
		q.err = errors.New("temporal down")
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err == nil {
			t.Fatal("a failed signal was not reported")
		}
	})
	t.Run("no queue configured", func(t *testing.T) {
		f, _, req := enqueueFixture(t)
		f.a.Queue = nil
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err == nil {
			t.Fatal("enqueued without a queue")
		}
	})
}

// M15 (D175): an issue across repositories has the same branch name in each;
// each change request goes to its own repository's queue, which is the one
// workflow per repository, and the entry carries that repository's change request.
func TestEnqueueChangeRequestPicksTheRepositorysOwn(t *testing.T) {
	f, q, req := enqueueFixture(t)
	mobile, err := f.a.Store.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: f.cr.IssueID, RunID: f.cr.RunID,
		Repo: "misarescu/GoodreadsCloneMobile", Number: 9, ProviderRef: "https://github.com/misarescu/GoodreadsCloneMobile/pull/9", Branch: f.run.Branch, HeadSHA: queuedHead})
	if err != nil {
		t.Fatal(err)
	}
	req.Issue = req.Issue.ForRepo(RepoRef{FullName: "misarescu/GoodreadsCloneMobile", BaseBranch: "develop"})
	req.StepID = "merge/GoodreadsCloneMobile"
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err != nil {
		t.Fatal(err)
	}
	if len(q.calls) != 1 {
		t.Fatalf("calls = %d", len(q.calls))
	}
	c := q.calls[0]
	if c.id != "merge-queue/misarescu/GoodreadsCloneMobile" || c.input.Repo != "misarescu/GoodreadsCloneMobile" {
		t.Errorf("queue = %s for %s, want the member's own", c.id, c.input.Repo)
	}
	if c.entry.ChangeRequestID != mobile.ID.String() || c.entry.ChangeRequestID == f.cr.ID.String() || c.entry.Issue.BaseBranch != "develop" || c.entry.StepID != "merge/GoodreadsCloneMobile" {
		t.Errorf("entry = %+v, want the member's change request %s", c.entry, mobile.ID)
	}
}

// M15 (D175): the primary's change request merges while the member's was closed
// on the provider. The issue is not merged then, so enqueueing the member fails
// and the run ends failed from the queue, not in a conflicting transition.
func TestAClosedMemberChangeRequestFailsTheRunCleanly(t *testing.T) {
	f, q, req := enqueueFixture(t)
	mobile, err := f.a.Store.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: f.cr.IssueID, RunID: f.cr.RunID,
		Repo: "misarescu/GoodreadsCloneMobile", Number: 9, ProviderRef: "https://github.com/misarescu/GoodreadsCloneMobile/pull/9", Branch: f.run.Branch, HeadSHA: queuedHead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Store.RecordChangeRequestClosed(t.Context(), mobile.ID); err != nil {
		t.Fatal(err)
	}
	if issue, err := f.a.Store.RecordChangeRequestMerged(t.Context(), f.cr.ID, "m1"); err != nil || issue.Status != domain.IssueQueued {
		t.Fatalf("after the primary merged: %v, %v; want the issue still queued", issue.Status, err)
	}

	req.Issue = req.Issue.ForRepo(RepoRef{FullName: "misarescu/GoodreadsCloneMobile", BaseBranch: "develop"})
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err == nil || len(q.calls) != 1 {
		t.Fatalf("enqueued the closed member's change request: %v", err)
	}
	finish := FinishInput{IssueID: f.in.IssueID, RunID: f.run.RunID, Reason: "enqueueing the change request failed"}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishRun, finish); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if issue, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(f.in.IssueID)); issue.Status != domain.IssueFailed {
		t.Errorf("issue %s, want failed", issue.Status)
	}
}

// M16 (D206): the snapshot's batch size reaches the queue entry; absent, the
// entry is alone.
func TestEnqueueChangeRequestCarriesBatchSize(t *testing.T) {
	for _, size := range []int{0, 1, 3} {
		f, q, req := enqueueFixture(t)
		req.BatchSize, req.BatchWait = size, time.Duration(size)*time.Minute
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.EnqueueChangeRequest, req); err != nil {
			t.Fatal(err)
		}
		if e := q.calls[0].entry; e.BatchSize != size || e.BatchWait != time.Duration(size)*time.Minute {
			t.Errorf("BatchSize, BatchWait = %d, %s; want %d, %dm", e.BatchSize, e.BatchWait, size, size)
		}
	}
}
