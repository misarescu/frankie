package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// CheckDelegation refuses, before the lead step spends anything, an issue whose
// work cannot be delegated (D274): the planner API's own rules (D178, D214). A
// bug is not delegated, the issue must be on its tracker for its sub-issues to
// hang under it, and the git host must keep a parent and blockers on an issue.
// It returns the reason, or "" when the issue may be delegated.
func (a *Activities) CheckDelegation(ctx context.Context, in IssueRunInput) (string, error) {
	id, err := uuid.Parse(in.IssueID)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad issue id", "input", err)
	}
	is, err := a.Store.GetIssue(ctx, id)
	if err != nil {
		return "", err
	}
	switch {
	case is.Type == domain.IssueBug:
		return "a bug is not delegated: it is fixed in one change request", nil
	case is.SourceRef == "":
		return "the issue is not on its tracker, so there is nothing to hang its sub-issues under", nil
	case is.PlanProposal != nil && is.PlanProposal.State != domain.PlanRejected:
		return "a plan already waits for a decision in the approvals inbox", nil
	}
	repo, err := a.Store.GetPrimaryRepoForProject(ctx, is.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return "the project has no repository", nil
	}
	if err != nil {
		return "", err
	}
	if !repo.Provider.KeepsRelations() {
		return domain.NoRelationsMessage, nil
	}
	return "", nil
}

// ProposeRequest is the lead step's breakdown to record as the issue's plan.
type ProposeRequest struct {
	IssueID   string
	RunID     string
	StepRunID string // the plan.propose step's run, which marks the proposal recorded
	Result    string // the lead's final message: an issue breakdown
}

// ProposePlan is the plan.propose action (D274): it records the lead step's
// breakdown on the issue exactly as FinishPlan records a planner's (D178, D273)
// and, unlike it, leaves the run to end its own way. With planApproval: auto the
// sub-issues are written at once; otherwise the breakdown waits for a person in
// the approvals inbox. It returns the reason when the result is not a
// breakdown, and "" when the plan was recorded.
//
// The step run is the mark a retry reads: it is running once the proposal is
// recorded, so a retried activity writes nothing twice.
func (a *Activities) ProposePlan(ctx context.Context, in ProposeRequest) (string, error) {
	issueID, err1 := uuid.Parse(in.IssueID)
	runID, err2 := uuid.Parse(in.RunID)
	stepID, err3 := uuid.Parse(in.StepRunID)
	if err := errors.Join(err1, err2, err3); err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	b, err := domain.ParseIssueBreakdown([]byte(in.Result))
	if err != nil {
		reason := "the lead's result is not an issue breakdown: " + err.Error()
		a.Log.Warn("delegation failed", "run", in.RunID, "reason", reason)
		return reason, nil
	}
	rec := planRecorder{
		recorded: func(ctx context.Context) (bool, error) {
			step, err := a.Store.GetStepRun(ctx, stepID)
			return step.Status != domain.ExecPending, err
		},
		record: func(ctx context.Context) error {
			if err := a.Store.RecordProposal(ctx, issueID, runID, domain.PlanBreakdown, b); err != nil {
				return err
			}
			if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil && !errors.Is(err, domain.ErrInvalidTransition) {
				return fmt.Errorf("mark the proposal recorded: %w", err)
			}
			return nil
		},
	}
	return "", a.recordPlan(ctx, issueID, rec)
}
