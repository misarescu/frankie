//go:build record

// Records RevertIssue histories (D228) for the replay tests. It needs a
// Temporal dev server; see record_test.go.
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordRevertIssueHistories
package workflow

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/workflow/activities"
)

// revertStub answers for RevertIssue's Activities: the revert is enqueued and
// the merge queue's outcome, a merge, reaches the workflow as a signal.
type revertStub struct {
	c client.Client
}

func (s *revertStub) StartRevert(context.Context, activities.RevertIssueInput) (activities.RevertStarted, error) {
	return activities.RevertStarted{RunID: "run-r", Request: revertRequest}, nil
}

func (s *revertStub) RevertMerged(ctx context.Context, req activities.RevertRequest) (activities.RevertResult, error) {
	exec := activity.GetInfo(ctx).WorkflowExecution
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = s.c.SignalWorkflow(context.Background(), exec.ID, exec.RunID, MergeQueueOutcomeSignal,
			QueueOutcome{StepID: req.StepID, Attempt: req.Attempt, RunID: req.RunID, Kind: QueueOutcomeMerged, MergeSHA: fmt.Sprintf("%040d", 7)})
	}()
	return activities.RevertResult{Outcome: activities.RevertEnqueued, ChangeRequestID: "cr-202", Number: 202}, nil
}

func (s *revertStub) FinishRevert(context.Context, activities.RevertFinish) error { return nil }

func TestRecordRevertIssueHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	queue := fmt.Sprintf("record-revert-%d", time.Now().UnixNano())
	w := worker.New(c, queue, worker.Options{})
	w.RegisterWorkflow(RevertIssue)
	w.RegisterActivity(&revertStub{c: c})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: activities.RevertWorkflowID("cr-201") + "-" + queue, TaskQueue: queue},
		RevertIssue, revertInput)
	if err != nil {
		t.Fatal(err)
	}
	var out RevertIssueResult
	if err := run.Get(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	writeHistory(t, c, run, "revert_issue_merged.json")
}
