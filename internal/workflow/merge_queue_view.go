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
	// Candidate is the commit the entry's gates and the repo's CI run on once
	// the queue built it for a batch: the base branch plus this change request
	// and the ones before it in the batch (D206).
	Candidate string `json:",omitempty"`
	// BatchSize and Passes say which attempt the entry's queue steps are
	// recorded under when it is batched: see batchAttempt.
	BatchSize int `json:",omitempty"`
	Passes    int `json:",omitempty"`
	// SetID names the change set the entry belongs to, when it does (M15,
	// D179): it merges only when every member is green, and a revert carries
	// the set's ID too. Held is set while a green member holds the head of the
	// queue waiting for the others.
	SetID  string `json:",omitempty"`
	Revert bool   `json:",omitempty"`
	Held   bool   `json:",omitempty"`
}

// QueueView is a repo's queue: the entry it works on and those behind it, in
// the order they merge.
type QueueView struct {
	Repo string
	// Current is the entry being worked on; of a batch, its first.
	Current *QueueViewEntry `json:",omitempty"`
	// Batch lists every entry tested together, in merge order, when more than
	// one (D206).
	Batch   []QueueViewEntry `json:",omitempty"`
	Pending []QueueViewEntry
	// FillingUntil is set while the queue waits for more change requests to
	// fill a batch: it starts the batch at the time given, or sooner when the
	// batch fills.
	FillingUntil time.Time `json:",omitzero"`
}

// queueState is what the queue's query reads: the entries being worked on, the
// commit each batch candidate was built at, and the end of a batch wait.
type queueState struct {
	working      []QueueEntry
	candidates   map[string]string // WorkflowID -> candidate commit
	fillingUntil time.Time
}

func newQueueView(repo string, st *queueState, pending []QueueEntry, held bool) QueueView {
	v := QueueView{Repo: repo, Pending: make([]QueueViewEntry, 0, len(pending)), FillingUntil: st.fillingUntil}
	for i, w := range st.working {
		e := viewEntry(w)
		e.Candidate = st.candidates[w.WorkflowID]
		if i == 0 {
			e.Held = held
			cur := e
			v.Current = &cur
		}
		if len(st.working) > 1 {
			v.Batch = append(v.Batch, e)
		}
	}
	for _, p := range pending {
		v.Pending = append(v.Pending, viewEntry(p))
	}
	return v
}

func viewEntry(e QueueEntry) QueueViewEntry {
	return QueueViewEntry{IssueKey: e.Issue.IssueKey, WorkflowID: e.WorkflowID, RunID: e.RunID, StepID: e.StepID,
		Attempt: e.Attempt, Number: e.Number, Branch: e.Branch, HeadSHA: e.HeadSHA, SetID: e.SetID, Revert: e.Revert,
		BatchSize: e.BatchSize, Passes: e.Passes}
}

// Entries are the entries being worked on first (the batch, or the current
// entry alone), then the pending ones.
func (v QueueView) Entries() []QueueViewEntry {
	var out []QueueViewEntry
	switch {
	case len(v.Batch) > 0:
		out = append(out, v.Batch...)
	case v.Current != nil:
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
