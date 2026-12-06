package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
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
// for a person's decision, or, with planApproval: auto, is written at once (D273); anything else (a failed session or a result outside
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
			return "", a.recordPlan(ctx, issueID, a.endsRun(issueID, runID, kind, b))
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

// planAuthor is who a plan written without a person's approval is recorded as
// (planApproval: auto, D273).
const planAuthor = "agent:planner"

// planAutoBudget bounds the writing of a plan inside the activity, whose own
// deadline (two minutes) follows; a plan that takes longer stops cleanly and
// the retry continues after the issues written.
const planAutoBudget = 100 * time.Second

// PlanWriter writes the issues of a plan to the project's tracker; the
// *issuewrite.Writer satisfies it, as it does for an approval in the web UI.
type PlanWriter interface {
	WritePlan(ctx context.Context, issues issuewrite.IssueReader, epic domain.Issue, p domain.PlanProposal, by string) ([]string, error)
}

// planRecorder is how a plan's proposal is recorded, and how a retried activity
// tells that an earlier attempt did: the planning run records it as the run's
// end (FinishPlan), a delegating run inside its own run (ProposePlan, D274).
type planRecorder struct {
	// recorded says whether an earlier attempt recorded the proposal.
	recorded func(ctx context.Context) (bool, error)
	// record records it, and marks it recorded.
	record func(ctx context.Context) error
}

// endsRun records a planning run's proposal and ends the run as succeeded, the
// mark that it was recorded.
func (a *Activities) endsRun(issueID, runID uuid.UUID, kind domain.PlanKind, b domain.IssueBreakdown) planRecorder {
	return planRecorder{
		recorded: func(ctx context.Context) (bool, error) {
			run, err := a.Store.GetRun(ctx, runID)
			return run.Status == domain.ExecSucceeded, err
		},
		record: func(ctx context.Context) error { return a.Store.RecordPlan(ctx, issueID, runID, kind, b) },
	}
}

// recordPlan records the planner's breakdown on the issue and, when the
// project's planApproval is auto, writes it at once through the same path an
// approval takes (D273); otherwise the plan waits in the inbox (D178). Retrying
// the activity continues after the issues already written.
func (a *Activities) recordPlan(ctx context.Context, issueID uuid.UUID, rec planRecorder) error {
	auto, err := a.autoPlans(ctx, issueID)
	if err != nil {
		return err
	}
	done, err := rec.recorded(ctx)
	if err != nil {
		return err
	}
	cur, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return err
	}
	switch {
	case done && (!auto || cur.PlanProposal == nil):
		// A retry after the plan was recorded, and written or left to a person.
		return nil
	case !done:
		if err := rec.record(ctx); err != nil {
			return err
		}
	}
	if !auto {
		return nil
	}
	epic, proposal, err := a.Store.ClaimPlanApproval(ctx, issueID, planAuthor, time.Now())
	if err != nil {
		return fmt.Errorf("approve plan of %s: %w", cur.Key, err)
	}
	wctx, cancel := context.WithTimeout(ctx, planAutoBudget)
	defer cancel()
	warnings, werr := a.PlanWriter.WritePlan(wctx, a.Store, epic, proposal, planAuthor)
	if werr != nil {
		a.Log.Warn("write plan", "issue", epic.Key, "error", werr)
		if err := a.Store.StopPlanApproval(context.WithoutCancel(ctx), issueID, werr.Error()); err != nil {
			a.Log.Warn("stop plan approval", "issue", epic.Key, "error", err)
		}
		if errors.Is(werr, domain.ErrIssueRelationUnsupported) {
			// A retry cannot change that; the plan waits in the inbox with the reason.
			return nil
		}
		return fmt.Errorf("write plan of %s: %w", epic.Key, werr)
	}
	for _, w := range warnings {
		a.Log.Warn("plan item written with a warning", "issue", epic.Key, "warning", w)
	}
	if err := a.Store.FinishPlanApproval(context.WithoutCancel(ctx), issueID); err != nil {
		return fmt.Errorf("finish plan approval of %s: %w", epic.Key, err)
	}
	a.Log.Info("plan written without approval", "issue", epic.Key, "items", len(proposal.Items))
	return nil
}

// autoPlans says whether the issue's project writes plans at once and this
// worker can.
func (a *Activities) autoPlans(ctx context.Context, issueID uuid.UUID) (bool, error) {
	if a.PlanWriter == nil {
		return false, nil
	}
	is, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return false, err
	}
	p, err := a.Store.GetProject(ctx, is.ProjectID)
	if err != nil {
		return false, err
	}
	return p.AutoPlans, nil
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
