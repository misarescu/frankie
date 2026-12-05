package activities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// Merge queue signals (D87). An issue's workflow enqueues its change request
// on the repo's queue workflow, started with the signal if it is not running,
// and waits for the outcome signal.
const (
	MergeQueueEnqueueSignal = "merge-queue-enqueue"
	MergeQueueOutcomeSignal = "merge-queue-outcome"
)

// MergeQueueWorkflowID is the ID of repo's queue workflow: one per repo, so
// merges into it are serialized without locks (FR-MQ-1).
func MergeQueueWorkflowID(repo string) string { return "merge-queue/" + repo }

// MergeQueueInput is the queue's repo and the entries carried over from the
// queue's previous run.
type MergeQueueInput struct {
	Repo    string
	Pending []QueueEntry `json:",omitempty"`
}

// QueueEntry is one change request waiting to merge, with what the queue
// needs to check it again: everything comes from the issue's run, which
// snapshotted it at start (invariant 4).
type QueueEntry struct {
	Issue IssueRunInput
	RunID string
	// WorkflowID is the issue's workflow, which waits for the outcome.
	WorkflowID string
	// StepID and Attempt are the enqueue step's execution; the queue's own
	// steps are recorded on the issue's run under the step's ID.
	StepID          string
	Attempt         int
	ChangeRequestID string
	Number          int
	Branch          string
	HeadSHA         string // the commit the issue's gates passed
	// Gates are the definition's command gates, re-run on the updated commit.
	Gates  []QueueGate
	Method domain.MergeMethod
	Title  string // the merge commit's
	// CILogs bound what is read of the repo's failed CI checks' logs (D120).
	CILogs domain.CILogLimits `json:",omitzero"`
	// BatchSize is the project's merge.batch.maxSize at the issue's start
	// (snapshot, M16, D206): how many change requests the queue tests together,
	// counting this one as the first. 0 or 1: alone. The queue ignores it for a
	// member of a change set and for a revert.
	BatchSize int `json:",omitempty"`
	// BatchWait is the project's merge.batch.wait (snapshot, M16, D206): how
	// long the queue waits for more change requests when this entry would start
	// a batch smaller than BatchSize. Zero: no wait.
	BatchWait time.Duration `json:",omitempty"`
	// SetID names the change set the entry belongs to (M15, D179): a member
	// that is green holds the head of its queue, and a revert change request
	// carries it too, so the queue view groups them. Empty: an issue of one
	// repository.
	SetID string `json:",omitempty"`
	// Hold makes the queue wait, once the entry is green, for the change set's
	// coordinator to say merge or release (D179). A revert does not hold.
	Hold bool `json:",omitempty"`
	// Revert marks the change request that takes a merged member back out
	// (D179): it takes the queue like any other, and asks for no release.
	Revert bool `json:",omitempty"`
	// ReportTo is the workflow that gets the entry's outcome, and its ready
	// signal, when it is not the issue's: a change set's coordinator.
	ReportTo string `json:",omitempty"`
	// BranchSHA is where the queue left the branch, when it pushed a candidate
	// that did not merge (empty: at HeadSHA). The next update starts from
	// HeadSHA and leases BranchSHA (D206).
	BranchSHA string `json:",omitempty"`
	// Passes counts the times the queue took the entry back to pending (D206).
	Passes int `json:",omitempty"`
}

// HasQueueSuites reports whether a gate of the entry hands the queue suites
// (M20, D244).
func (e QueueEntry) HasQueueSuites() bool {
	for _, g := range e.Gates {
		if len(g.Suites) > 0 {
			return true
		}
	}
	return false
}

// OutcomeTarget is the workflow the queue signals when the entry leaves.
func (e QueueEntry) OutcomeTarget() string {
	if e.ReportTo != "" {
		return e.ReportTo
	}
	return e.WorkflowID
}

// QueueGate is a command gate the queue re-runs.
type QueueGate struct {
	StepID   string
	Commands []string
	Timeout  time.Duration
	// Suites are the queue-phase suites the gate checks (M20, D244), each with
	// the commit the run's gate passed it at; a gate with some runs them, not
	// Commands. Empty: a gate that lists its commands, as before M20.
	Suites []QueueSuite `json:",omitempty"`
	// Repo, when set, is the only repository whose queue runs the gate: the
	// primary's, for a gate that belongs to the project (D184).
	Repo string `json:",omitempty"`
}

// QueueSuite is a suite the merge queue runs for one repository's change
// request (M20, D244): the SuiteRun the gate sends, and the commit it passed at.
type QueueSuite struct {
	SuiteRun
	// CheckedSHA is the head the suite passed at in the issue's run. Empty
	// when the run skipped it (its paths were not touched): a path filter does
	// not apply to the queue (D215). The queue runs a suite whose CheckedSHA is
	// not the head it checks, and every suite on a commit its update changed.
	CheckedSHA string `json:",omitempty"`
}

// How a change request left the queue.
const (
	QueueOutcomeMerged   = "merged"   // merged by the queue, or on the provider by a person
	QueueOutcomeConflict = "conflict" // its branch conflicts with the base branch
	QueueOutcomeRed      = "red"      // a gate failed on the updated commit
	QueueOutcomeMoved    = "moved"    // its branch moved while queued
	QueueOutcomeRefused  = "refused"  // the provider refused the merge
	QueueOutcomeClosed   = "closed"   // a person closed it while queued
	QueueOutcomeDequeued = "dequeued" // its issue left the queue, e.g. canceled
	QueueOutcomeBusy     = "busy"     // the base branch kept moving
	QueueOutcomeError    = "error"    // the queue could not check or merge it
	// QueueOutcomeReleased: a member of a change set left the queue because the
	// set did not merge as one (D179), whatever state it was in.
	QueueOutcomeReleased = "released"
	// QueueOutcomeTimedOut: a change set did not decide or did not turn green
	// within its bounds (D179), which says nothing of the change itself.
	QueueOutcomeTimedOut = "timed-out"
)

// QueueOutcome tells the issue's workflow how its change request left the queue.
type QueueOutcome struct {
	StepID  string
	Attempt int
	// SetID is the change set the entry belonged to, when it did (D179): two
	// sets of different issues have the same step IDs, and the coordinator
	// tells their outcomes apart by it.
	SetID    string `json:",omitempty"`
	Kind     string
	MergeSHA string `json:",omitempty"`
	Reason   string `json:",omitempty"`
	// Feedback is what a failed gate found, for the coder.
	Feedback  string   `json:",omitempty"`
	Conflicts []string `json:",omitempty"`
	// HeadSHA is the commit the queue last checked.
	HeadSHA string `json:",omitempty"`
	// RunID is the run of the entry's issue, for the coordinator to tell the
	// members of a set across issues apart (D199).
	RunID string `json:",omitempty"`
	// BaseSHA is the base commit a merged entry was merged onto, which a revert
	// of the merge needs (D179).
	BaseSHA string `json:",omitempty"`
	// Reset is set when the entry was tested in a batch behind other change
	// requests and the queue put its branch back at the commit its issue's
	// gates passed (D206): HeadSHA is that commit.
	Reset bool `json:",omitempty"`
}

// Merged reports whether the change request reached the base branch.
func (o QueueOutcome) Merged() bool { return o.Kind == QueueOutcomeMerged }

// QueueStarter is what enqueueing needs of the Temporal client:
// client.Client in production.
type QueueStarter interface {
	SignalWithStartWorkflow(ctx context.Context, workflowID, signalName string, signalArg any,
		options client.StartWorkflowOptions, workflow any, workflowArgs ...any) (client.WorkflowRun, error)
}

// mergeQueueWorkflow is the queue workflow's registered type name.
const mergeQueueWorkflow = "MergeQueue"

// EnqueueRequest puts a run's change request on its repo's merge queue: one
// execution of the definition's merge-queue.enqueue step (D88).
type EnqueueRequest struct {
	Issue      IssueRunInput
	RunID      string
	StepRunID  string
	WorkflowID string // the issue's workflow, which waits for the outcome
	StepID     string
	Attempt    int
	Branch     string
	HeadSHA    string // the commit the run's gates passed
	Gates      []QueueGate
	Method     domain.MergeMethod
	CILogs     domain.CILogLimits `json:",omitzero"`
	BatchSize  int                `json:",omitempty"` // the snapshot's merge.batch.maxSize (M16)
	BatchWait  time.Duration      `json:",omitempty"` // the snapshot's merge.batch.wait (M16)
}

// EnqueueChangeRequest moves the issue to queued and signals its repo's merge
// queue, starting the queue workflow if none is running (signal-with-start,
// FR-MQ-1). The change request is the issue's open one for the run's branch.
// Idempotent: the queue replaces an entry from the same issue workflow.
func (a *Activities) EnqueueChangeRequest(ctx context.Context, req EnqueueRequest) error {
	issueID, err1 := uuid.Parse(req.Issue.IssueID)
	stepID, err2 := uuid.Parse(req.StepRunID)
	if err := errors.Join(err1, err2); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if a.Queue == nil {
		return temporal.NewNonRetryableApplicationError("the merge queue is not configured", "config", nil)
	}
	crs, err := a.Store.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return err
	}
	var cr *domain.ChangeRequest
	for i := range crs {
		if crs[i].Repo == req.Issue.Repo && crs[i].Branch == req.Branch && crs[i].Status == string(domain.ChangeRequestOpen) {
			cr = &crs[i]
			break
		}
	}
	if cr == nil {
		return temporal.NewNonRetryableApplicationError(fmt.Sprintf("no open change request for %s", req.Branch), "state", nil)
	}
	step, err := a.Store.GetStepRun(ctx, stepID)
	if err != nil {
		return err
	}
	if step.Status == domain.ExecPending {
		if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
			return err
		}
	}
	if _, err := a.Store.SetStepRunCommit(ctx, stepID, req.HeadSHA); err != nil {
		return err
	}
	if _, err := a.Store.TransitionIssue(ctx, issueID, domain.IssueRunning, domain.IssueQueued); err != nil {
		return err
	}
	entry := QueueEntry{
		Issue: req.Issue, RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: req.StepID, Attempt: req.Attempt,
		ChangeRequestID: cr.ID.String(), Number: cr.Number, Branch: req.Branch, HeadSHA: req.HeadSHA,
		Gates: req.Gates, Method: req.Method, CILogs: req.CILogs, BatchSize: req.BatchSize, BatchWait: req.BatchWait,
		Title: fmt.Sprintf("%s: %s (#%d)", req.Issue.IssueKey, req.Issue.Title, cr.Number),
	}
	return a.signalQueue(ctx, entry)
}

// signalQueue puts the entry on its repo's queue, starting the queue workflow
// if none is running.
func (a *Activities) signalQueue(ctx context.Context, entry QueueEntry) error {
	id := MergeQueueWorkflowID(entry.Issue.Repo)
	_, err := a.Queue.SignalWithStartWorkflow(ctx, id, MergeQueueEnqueueSignal, entry,
		client.StartWorkflowOptions{ID: id, TaskQueue: a.TaskQueue}, mergeQueueWorkflow, MergeQueueInput{Repo: entry.Issue.Repo})
	if err != nil {
		return fmt.Errorf("enqueue on %s: %w", id, err)
	}
	return nil
}
