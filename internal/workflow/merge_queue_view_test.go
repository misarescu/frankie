package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/query/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/misarescu/frankie/internal/workflow/activities"
)

// D156: the queue's entries are readable by a query while it works, and the
// query changes nothing the queue does.
func TestMergeQueueQueryReportsCurrentAndPending(t *testing.T) {
	f := newQueueFixture(t, func(f *queueFixture) {
		f.update = func(_ int, req activities.BranchUpdateRequest) activities.BranchUpdateResult {
			time.Sleep(300 * time.Millisecond) // the first entry is mid-update while the query runs
			return activities.BranchUpdateResult{Outcome: activities.BranchUpToDate, HeadSHA: req.HeadSHA, BaseSHA: shaM}
		}
	})
	var got QueueView
	var queryErr error
	f.env.RegisterDelayedCallback(func() {
		val, err := f.env.QueryWorkflow(MergeQueueQuery)
		if err != nil {
			queryErr = err
			return
		}
		queryErr = val.Get(&got)
	}, 50*time.Millisecond)
	f.run(t, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{queueEntry("gc-1", 1), queueEntry("gc-2", 1)}})

	if queryErr != nil {
		t.Fatal(queryErr)
	}
	if got.Repo != "misarescu/Goodreads-Clone" || got.Current == nil || got.Current.IssueKey != "gc-1" {
		t.Fatalf("view = %+v; want gc-1 current", got)
	}
	if len(got.Pending) != 1 || got.Pending[0].IssueKey != "gc-2" {
		t.Fatalf("pending = %+v; want gc-2 only", got.Pending)
	}
	c := got.Current
	if c.RunID != "run-gc-1" || c.StepID != "enqueue" || c.Attempt != 1 || c.Number != 9 || c.Branch != "agent/gc-1/x" || c.HeadSHA != shaA {
		t.Errorf("current = %+v", c)
	}
	if len(f.order) != 2 {
		t.Errorf("answered %v; the query must not change what the queue does", f.order)
	}
}

type fakeQuerier struct {
	resp *client.QueryWorkflowWithOptionsResponse
	err  error
	req  *client.QueryWorkflowWithOptionsRequest
}

func (q *fakeQuerier) QueryWorkflowWithOptions(_ context.Context, req *client.QueryWorkflowWithOptionsRequest) (*client.QueryWorkflowWithOptionsResponse, error) {
	q.req = req
	return q.resp, q.err
}

func TestReadMergeQueue(t *testing.T) {
	want := QueueView{Repo: "o/r", Current: &QueueViewEntry{IssueKey: "gc-1"}, Pending: []QueueViewEntry{{IssueKey: "gc-2"}}}
	payloads, err := converter.GetDefaultDataConverter().ToPayloads(want)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		q       *fakeQuerier
		want    QueueView
		wantErr bool
	}{
		{name: "running", q: &fakeQuerier{resp: &client.QueryWorkflowWithOptionsResponse{QueryResult: client.NewValue(payloads)}}, want: want},
		{name: "not open", q: &fakeQuerier{resp: &client.QueryWorkflowWithOptionsResponse{QueryRejected: &query.QueryRejected{Status: enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED}}}, want: QueueView{Repo: "o/r"}},
		{name: "never started", q: &fakeQuerier{err: serviceerror.NewNotFound("no workflow")}, want: QueueView{Repo: "o/r"}},
		{name: "unavailable", q: &fakeQuerier{err: errors.New("temporal down")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadMergeQueue(t.Context(), tt.q, "o/r")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && (got.Repo != tt.want.Repo || (got.Current == nil) != (tt.want.Current == nil) || len(got.Pending) != len(tt.want.Pending)) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if tt.q.req.WorkflowID != "merge-queue/o/r" || tt.q.req.QueryType != MergeQueueQuery || tt.q.req.QueryRejectCondition != enumspb.QUERY_REJECT_CONDITION_NOT_OPEN {
				t.Errorf("request = %+v", tt.q.req)
			}
		})
	}
}
