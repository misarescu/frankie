package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
)

// StartPlan creates the planning run with its snapshot (invariant 4). The epic
// keeps its status: planning only proposes (D178). Idempotent per Temporal
// execution, like StartWorkflowRun.
func (a *Activities) StartPlan(ctx context.Context, in IssueRunInput, snap snapshot.Snapshot) (StartRunResult, error) {
	return a.startSnapshotRun(ctx, in, snap, "", "")
}

// PlanOutcome is how a planning session ended.
type PlanOutcome struct {
	IssueID   string
	RunID     string
	Succeeded bool   // the session ended normally
	Reason    string // why it did not
	Result    string // the planner's final message: an issue breakdown
	// Split says the planning was of an issue to split across repositories
	// (D198), not of a breakdown into sub-issues (D178). The issue's type does
	// not say (D214); the run's input does, so the workflow passes it on.
	Split bool `json:",omitempty"`
}

// FinishPlan records a planning run (D178): a valid breakdown waits on the epic
// for a person's decision; anything else (a failed session or a result outside
// the contract) fails the run, and the person starts the planner again. It
// returns the reason, or "" when the breakdown waits for a decision.
func (a *Activities) FinishPlan(ctx context.Context, out PlanOutcome) (string, error) {
	issueID, err1 := uuid.Parse(out.IssueID)
	runID, err2 := uuid.Parse(out.RunID)
	if err := errors.Join(err1, err2); err != nil {
		return "", fmt.Errorf("finish plan: %w", err)
	}
	reason := out.Reason
	if out.Succeeded {
		// An issue is planned to be split across repositories (D198) or to be
		// broken down into sub-issues (D178); the outcome says which, so the
		// workflow that records it is the same for both.
		kind, what := domain.PlanBreakdown, "an issue breakdown"
		if out.Split {
			kind, what = domain.PlanSplit, "a split of the issue"
		}
		b, err := a.parsePlan(ctx, issueID, out)
		if err == nil {
			return "", a.Store.RecordPlan(ctx, issueID, runID, kind, b)
		}
		var se *planStoreError
		if errors.As(err, &se) {
			return "", fmt.Errorf("finish plan: %w", se.err)
		}
		reason = "the planner's result is not " + what + ": " + err.Error()
	}
	if reason == "" {
		reason = "the planning did not finish"
	}
	a.Log.Warn("planning failed", "run", out.RunID, "reason", reason)
	// The transcript must say why the planning ended, not only that it did.
	payload, _ := json.Marshal(map[string]string{"message": "planning failed", "detail": reason})
	if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, Type: domain.EventError, Payload: payload}); err != nil {
		return "", err
	}
	return reason, a.Store.FailPlan(ctx, runID)
}

// planStoreError tells a store failure from a result that is not a plan.
type planStoreError struct{ err error }

func (e *planStoreError) Error() string { return e.err.Error() }

// parsePlan reads the planner's result as the contract its planning has: the
// split of an issue across the project's repositories, or a breakdown.
func (a *Activities) parsePlan(ctx context.Context, issueID uuid.UUID, out PlanOutcome) (domain.IssueBreakdown, error) {
	if !out.Split {
		return domain.ParseIssueBreakdown([]byte(out.Result))
	}
	is, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return domain.IssueBreakdown{}, &planStoreError{err}
	}
	linked, err := a.Store.LinkedRepoNames(ctx, is.ProjectID)
	if err != nil {
		return domain.IssueBreakdown{}, &planStoreError{err}
	}
	return domain.ParseIssueSplit([]byte(out.Result), linked)
}
