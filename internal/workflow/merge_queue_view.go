package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
)

// MergeQueueQuery is the query that returns a queue workflow's QueueView (D156).
const MergeQueueQuery = "entries"

// QueueViewEntry is one change request in a repo's merge queue, as the
// queue's query reports it: enough to join it with its issue, change request
// and step runs in Postgres (invariant 8).
type QueueViewEntry struct {
	IssueKey   string
	WorkflowID string
	RunID      string
	// StepID and Attempt are the enqueue step's execution; the queue's own
	// steps are recorded on RunID under StepID plus -update, -ci and -merge.
	StepID  string
	Attempt int
	Number  int
	Branch  string
	HeadSHA string
	// SetID names the change set the entry belongs to, when it does (M15,
	// D179): it merges only when every member is green, and a revert carries
	// the set's ID too. Held is set while a green member holds the head of the
	// queue waiting for the others.
	SetID  string `json:",omitempty"`
	Revert bool   `json:",omitempty"`
	Held   bool   `json:",omitempty"`
	// Candidate is the commit its gates and CI run on: its change on top of the
	// base branch and the batch entries before it (M16, D206).
	Candidate string `json:",omitempty"`
}

// QueueView is a repo's queue: the entry it works on and those behind it, in
// the order they merge.
type QueueView struct {
	Repo    string
	Current *QueueViewEntry `json:",omitempty"`
	// Batch is every entry tested together, in merge order, when more than one;
	// Current is the first of them (M16, D206).
	Batch   []QueueViewEntry `json:",omitempty"`
	Pending []QueueViewEntry
	// FillingUntil is set while the queue waits for more change requests to
	// fill a batch (merge.batch.wait).
	FillingUntil *time.Time `json:",omitempty"`
}

func newQueueView(repo string, current *QueueEntry, pending []QueueEntry, held bool) QueueView {
	v := QueueView{Repo: repo, Pending: make([]QueueViewEntry, 0, len(pending))}
	if current != nil {
		e := viewEntry(*current)
		e.Held = held
		v.Current = &e
	}
	for _, p := range pending {
		v.Pending = append(v.Pending, viewEntry(p))
	}
	return v
}

func viewEntry(e QueueEntry) QueueViewEntry {
	return QueueViewEntry{IssueKey: e.Issue.IssueKey, WorkflowID: e.WorkflowID, RunID: e.RunID, StepID: e.StepID,
		Attempt: e.Attempt, Number: e.Number, Branch: e.Branch, HeadSHA: e.HeadSHA, SetID: e.SetID, Revert: e.Revert}
}

// Entries are the current entry first, then the pending ones.
func (v QueueView) Entries() []QueueViewEntry {
	var out []QueueViewEntry
	if v.Current != nil {
		out = append(out, *v.Current)
	}
	return append(out, v.Pending...)
}

// QueueQuerier is the part of the Temporal client that reads a queue.
type QueueQuerier interface {
	QueryWorkflowWithOptions(ctx context.Context, req *client.QueryWorkflowWithOptionsRequest) (*client.QueryWorkflowWithOptionsResponse, error)
}

// ReadMergeQueue asks repo's queue workflow for its entries. A queue that is
// not running has none: it ends when nothing is pending.
func ReadMergeQueue(ctx context.Context, c QueueQuerier, repo string) (QueueView, error) {
	resp, err := c.QueryWorkflowWithOptions(ctx, &client.QueryWorkflowWithOptionsRequest{
		WorkflowID:           MergeQueueWorkflowID(repo),
		QueryType:            MergeQueueQuery,
		QueryRejectCondition: enumspb.QUERY_REJECT_CONDITION_NOT_OPEN,
	})
	var notFound *serviceerror.NotFound
	switch {
	case errors.As(err, &notFound):
		return QueueView{Repo: repo}, nil
	case err != nil:
		return QueueView{}, fmt.Errorf("query the merge queue of %s: %w", repo, err)
	case resp.QueryRejected != nil:
		return QueueView{Repo: repo}, nil
	}
	var v QueueView
	if err := resp.QueryResult.Get(&v); err != nil {
		return QueueView{}, fmt.Errorf("decode the merge queue of %s: %w", repo, err)
	}
	return v, nil
}
