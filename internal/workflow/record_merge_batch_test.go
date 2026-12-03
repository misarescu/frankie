//go:build record

// Records MergeQueue histories of speculative batches (M16, D206) for the
// replay tests. It needs a Temporal dev server; see record_test.go.
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordMergeBatchHistories
package workflow

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// batchStub answers for the merge queue's Activities in a batch recording:
// every candidate passes the checks except the one on redBranch, which fails
// its command gate.
type batchStub struct {
	*stubActivities
	mu        sync.Mutex
	builds    map[string]int
	redBranch string
	merges    []string
}

func (s *batchStub) UpdateBranch(_ context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Mode {
	case "sync":
		return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: "sync-" + req.Issue.IssueKey, BaseSHA: fmt.Sprintf("%040d", 200)}, nil
	case "reset":
		return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: req.Start}, nil
	}
	s.builds[req.Issue.IssueKey]++
	return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: fmt.Sprintf("cand-%s-%d", req.Issue.IssueKey, s.builds[req.Issue.IssueKey]),
		BaseSHA: fmt.Sprintf("%040d", 200)}, nil
}

func (s *batchStub) RunGate(_ context.Context, issue activities.IssueRunInput, req activities.GateRequest) (activities.GateOutcome, error) {
	if req.Branch == s.redBranch && req.CommitSHA == "cand-"+issue.IssueKey+"-1" {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "go build failed", Feedback: "undefined: Foo"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "checks passed"}, nil
}

func (s *batchStub) MergeQueued(_ context.Context, req activities.QueueMergeRequest) (activities.QueueMergeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merges = append(s.merges, req.Issue.IssueKey)
	return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "merge-" + req.Issue.IssueKey}, nil
}

func TestRecordMergeBatchHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	record := func(t *testing.T, name, redBranch string, wantMerged []string) {
		queue := fmt.Sprintf("record-batch-%s-%d", name, time.Now().UnixNano())
		stub := &batchStub{stubActivities: &stubActivities{}, builds: map[string]int{}, redBranch: redBranch}
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(MergeQueue)
		w.RegisterActivity(stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		defer w.Stop()
		var pending []QueueEntry
		for i, key := range []string{"gc-1", "gc-2", "gc-3"} {
			in := testInput
			in.IssueKey = key
			pending = append(pending, QueueEntry{Issue: in, RunID: testRun.RunID, WorkflowID: "issue-" + key + "-gone", StepID: "enqueue", Attempt: 1,
				ChangeRequestID: fmt.Sprintf("0198f2a4-4444-7000-8000-%012d", i+1), Number: 40 + i, Branch: "agent/" + key + "/x", HeadSHA: "head-" + key,
				Gates:  []QueueGate{{StepID: "checks", Commands: []string{"mise run lint", "mise run test"}}},
				Method: domain.MergeSquash, Title: key + ": Add search", BatchSize: 3})
		}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: MergeQueueWorkflowID("misarescu/Goodreads-Clone") + "-" + queue, TaskQueue: queue},
			MergeQueue, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: pending})
		if err != nil {
			t.Fatal(err)
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		stub.mu.Lock()
		got := fmt.Sprint(stub.merges)
		stub.mu.Unlock()
		if got != fmt.Sprint(wantMerged) {
			t.Fatalf("merged %s, want %v", got, wantMerged)
		}
		writeHistory(t, c, run, name)
	}
	t.Run("all green", func(t *testing.T) {
		record(t, "merge_queue_batch_merged.json", "", []string{"gc-1", "gc-2", "gc-3"})
	})
	t.Run("middle red", func(t *testing.T) {
		record(t, "merge_queue_batch_middle_red.json", "agent/gc-2/x", []string{"gc-1", "gc-3"})
	})
}
