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
		// A story is planned to be split across repositories (D198); an epic
		// to be broken down (D178). The issue says which, so the workflow
		// that records the outcome is the same for both.
		is, err := a.Store.GetIssue(ctx, issueID)
		if err != nil {
			return "", fmt.Errorf("finish plan: %w", err)
		}
		var b domain.IssueBreakdown
		kind, what := domain.PlanBreakdown, "an issue breakdown"
		if is.Type == domain.IssueStory {
			kind, what = domain.PlanSplit, "a split of the story"
			var linked []string
			if linked, err = a.Store.LinkedRepoNames(ctx, is.ProjectID); err != nil {
				return "", fmt.Errorf("finish plan: %w", err)
			}
			b, err = domain.ParseIssueSplit([]byte(out.Result), linked)
		} else {
			b, err = domain.ParseIssueBreakdown([]byte(out.Result))
		}
		if err == nil {
			return "", a.Store.RecordPlan(ctx, issueID, runID, kind, b)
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
