//go:build record

// Records MergeQueue histories of entries whose gates hand the queue suites
// (M20, D244) for the replay tests. It needs a Temporal dev server; see
// record_test.go.
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordMergeQueueSuitesHistories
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

// suiteQueueStub answers for the merge queue's Activities in a suites
// recording: the update changes the branch or not, and every gate passes.
type suiteQueueStub struct {
	*stubActivities
	mu       sync.Mutex
	upToDate bool
	gates    []activities.GateRequest
}

func (s *suiteQueueStub) UpdateBranch(_ context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
	if s.upToDate {
		return activities.BranchUpdateResult{Outcome: activities.BranchUpToDate, HeadSHA: req.HeadSHA, BaseSHA: fmt.Sprintf("%040d", 200)}, nil
	}
	return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: fmt.Sprintf("%040d", 101), BaseSHA: fmt.Sprintf("%040d", 200)}, nil
}

func (s *suiteQueueStub) RunGate(_ context.Context, _ activities.IssueRunInput, req activities.GateRequest) (activities.GateOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gates = append(s.gates, req)
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "all checks passed"}, nil
}

func (s *suiteQueueStub) MergeQueued(context.Context, activities.QueueMergeRequest) (activities.QueueMergeResult, error) {
	return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "m3rge"}, nil
}

func TestRecordMergeQueueSuitesHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	record := func(t *testing.T, file string, upToDate bool, wantSuites int) {
		queue := fmt.Sprintf("record-mq-suites-%d", time.Now().UnixNano())
		stub := &suiteQueueStub{stubActivities: &stubActivities{}, upToDate: upToDate}
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(MergeQueue)
		w.RegisterActivity(stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		defer w.Stop()
		head := fmt.Sprintf("%040d", 1)
		suite := func(name, checked string) activities.QueueSuite {
			return activities.QueueSuite{SuiteRun: activities.SuiteRun{Name: name, Repo: testInput.Repo, Commands: []string{"run " + name}}, CheckedSHA: checked}
		}
		entry := QueueEntry{Issue: testInput, RunID: testRun.RunID, WorkflowID: "issue-gc-1-gone", StepID: "enqueue", Attempt: 1,
			ChangeRequestID: "0198f2a4-4444-7000-8000-000000000004", Number: 42, Branch: testRun.Branch, HeadSHA: head,
			// lint passed in the run at the head, web was skipped for its paths there.
			Gates:  []QueueGate{{StepID: "checks", Suites: []activities.QueueSuite{suite("lint", head), suite("web", "")}}},
			Method: domain.MergeSquash, Title: "gc-1: Add search (#42)"}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: MergeQueueWorkflowID(testInput.Repo) + "-" + queue, TaskQueue: queue},
			MergeQueue, MergeQueueInput{Repo: testInput.Repo, Pending: []QueueEntry{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		stub.mu.Lock()
		defer stub.mu.Unlock()
		if len(stub.gates) != 1 || len(stub.gates[0].Suites) != wantSuites {
			t.Fatalf("gates = %+v, want one with %d suites", stub.gates, wantSuites)
		}
		writeHistory(t, c, run, file)
	}
	// The update changed the branch: both suites run on the new commit.
	t.Run("updated", func(t *testing.T) { record(t, "merge_queue_suites_updated.json", false, 2) })
	// Up to date: only the suite the run skipped runs.
	t.Run("unchanged", func(t *testing.T) { record(t, "merge_queue_suites_unchanged.json", true, 1) })
}
