package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
)

// StartTriage creates the triage run with its snapshot (invariant 4) and
// records on the issue that triage runs, with the candidates it chooses among
// (in.TriageCandidates, D270). The issue keeps its status: triage only picks.
// Idempotent per Temporal execution, like StartWorkflowRun.
func (a *Activities) StartTriage(ctx context.Context, in IssueRunInput, snap snapshot.Snapshot) (StartRunResult, error) {
	run, err := a.startSnapshotRun(ctx, in, snap, "", "")
	if err != nil {
		return StartRunResult{}, err
	}
	issueID, runID := uuid.MustParse(in.IssueID), uuid.MustParse(run.RunID)
	if _, err := a.Store.BeginTriage(ctx, issueID, runID, in.TriageCandidates); err != nil {
		if errors.Is(err, store.ErrConflict) {
			// The issue has a decision already: this triage has nothing to do,
			// and its run must not hold the issue's slot.
			if _, terr := a.Store.TransitionRun(context.WithoutCancel(ctx), runID, domain.ExecRunning, domain.ExecFailed); terr != nil {
				a.Log.Warn("end the run of a triage that has nothing to do", "run", run.RunID, "error", terr)
			}
			return StartRunResult{}, temporal.NewNonRetryableApplicationError("the issue was triaged already", "conflict", err)
		}
		return StartRunResult{}, err
	}
	return run, nil
}

// TriageOutcome is how a triage session ended.
type TriageOutcome struct {
	IssueID   string
	RunID     string
	Succeeded bool   // the session ended normally
	Reason    string // why it did not
	Result    string // the triage role's final message: a pick
	// Fallback is the workflow the issue runs when the triage fails: the one
	// it would have run without triage.
	Fallback string
}

// FinishTriage records a triage (D270): a pick that is one of the candidates
// is recorded for the issue to run, or, with `triage: confirm`, to wait for a
// person; anything else (a failed session, a result outside the contract or a
// workflow that is no candidate) fails the run and leaves the issue on the
// workflow it would have run without triage. Triage never holds an issue
// back. It returns the reason, or "" when a workflow was picked.
func (a *Activities) FinishTriage(ctx context.Context, out TriageOutcome) (string, error) {
	issueID, err1 := uuid.Parse(out.IssueID)
	runID, err2 := uuid.Parse(out.RunID)
	if err := errors.Join(err1, err2); err != nil {
		return "", fmt.Errorf("finish triage: %w", err)
	}
	reason := out.Reason
	if out.Succeeded {
		pick, err := domain.ParseTriagePick([]byte(out.Result))
		if err == nil {
			is, gerr := a.Store.GetIssue(ctx, issueID)
			if gerr != nil {
				return "", gerr
			}
			if is.Triage == nil || !is.Triage.IsCandidate(pick.Workflow) {
				err = fmt.Errorf("triage picked %q, which is not one of the candidates", pick.Workflow)
			} else {
				p, gerr := a.Store.GetProject(ctx, is.ProjectID)
				if gerr != nil {
					return "", gerr
				}
				_, rerr := a.Store.RecordTriagePick(ctx, issueID, runID, pick, p.TriageMode == domain.TriageConfirm)
				return "", rerr
			}
		}
		reason = "the triage result is not a usable pick: " + err.Error()
	}
	if reason == "" {
		reason = "the triage did not finish"
	}
	a.Log.Warn("triage failed", "run", out.RunID, "reason", reason, "fallback", out.Fallback)
	// The transcript must say why the triage ended, not only that it did.
	payload, _ := json.Marshal(map[string]string{"message": "triage failed; the issue runs " + out.Fallback, "detail": reason})
	if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, Type: domain.EventError, Payload: payload}); err != nil {
		return "", err
	}
	_, err := a.Store.FailTriage(ctx, issueID, runID, out.Fallback, reason)
	return reason, err
}
