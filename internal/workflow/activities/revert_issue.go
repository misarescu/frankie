package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
)

// RevertIssueInput is a person's revert of a merged issue (D228): the change
// request to take back out, why, and who asked.
type RevertIssueInput struct {
	IssueID         string
	IssueKey        string
	ChangeRequestID string
	Reason          string
	By              string
}

// RevertWorkflowID is the ID of the workflow that reverts a change request: one
// at a time per change request.
func RevertWorkflowID(changeRequestID string) string { return "revert-" + changeRequestID }

// RevertStepID is the step a revert run records its revert under; the queue's
// steps for it are recorded under it too.
const RevertStepID = "revert"

// RevertWorkflowVersion is the workflow version a revert run records.
const RevertWorkflowVersion = domain.RevertRunVersion

// RevertStarted is the revert's run and what takes the change back out, or
// why it cannot be made.
type RevertStarted struct {
	Refused string `json:",omitempty"`
	RunID   string `json:",omitempty"`
	Request RevertRequest
}

// StartRevert checks a person's revert (D228) and records its run: a run of
// the issue, with the definition the reverted change request's run merged it
// under, whose one step takes the change back out. The revert passes the same
// command gates in the merge queue as the change did, and merges the way it
// did. Idempotent: a retry finds the run its execution made.
func (a *Activities) StartRevert(ctx context.Context, in RevertIssueInput) (RevertStarted, error) {
	issueID, err1 := uuid.Parse(in.IssueID)
	crID, err2 := uuid.Parse(in.ChangeRequestID)
	if err := errors.Join(err1, err2); err != nil {
		return RevertStarted{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	is, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return RevertStarted{}, err
	}
	crs, err := a.Store.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return RevertStarted{}, err
	}
	exec := activity.GetInfo(ctx).WorkflowExecution
	run, err := a.Store.GetRunByTemporalRunID(ctx, exec.RunID)
	var cr domain.ChangeRequest
	switch {
	case errors.Is(err, store.ErrNotFound):
		cr, err = domain.CheckRevert(is, crs, in.Reason)
		if errors.Is(err, domain.ErrCannotRevert) {
			return RevertStarted{Refused: err.Error()}, nil
		}
		if err != nil {
			return RevertStarted{}, err
		}
		if cr.ID != crID {
			return RevertStarted{Refused: fmt.Sprintf("%s merged change request #%d, not the one asked to revert", is.Key, cr.Number)}, nil
		}
		merged, err := a.Store.GetRun(ctx, cr.RunID)
		if err != nil {
			return RevertStarted{}, err
		}
		run, err = a.Store.CreateRun(ctx, store.NewRun{IssueID: issueID, WorkflowSnapshot: merged.WorkflowSnapshot,
			WorkflowVersion: RevertWorkflowVersion, TemporalWorkflowID: exec.ID, TemporalRunID: exec.RunID})
		if errors.Is(err, store.ErrConflict) {
			return RevertStarted{Refused: fmt.Sprintf("%s has a run going; revert it once that run ended", is.Key)}, nil
		}
		if err != nil {
			return RevertStarted{}, fmt.Errorf("start revert run: %w", err)
		}
	case err != nil:
		return RevertStarted{}, err
	default:
		i := -1
		for n := range crs {
			if crs[n].ID == crID {
				i = n
			}
		}
		if i < 0 {
			return RevertStarted{}, temporal.NewNonRetryableApplicationError("the change request is not the issue's", "input", nil)
		}
		cr = crs[i]
	}
	if run.Status == domain.ExecPending {
		payload, _ := json.Marshal(domain.Intervention{Action: domain.InterventionRevert, By: in.By, Text: in.Reason, Delivered: true})
		if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &run.ID, Type: domain.EventIntervention, Payload: payload}); err != nil {
			return RevertStarted{}, err
		}
		if _, err := a.Store.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
			return RevertStarted{}, err
		}
	}
	var snap snapshot.Snapshot
	if err := json.Unmarshal(run.WorkflowSnapshot, &snap); err != nil {
		return RevertStarted{}, temporal.NewNonRetryableApplicationError("the merged run's definition does not decode", "input", err)
	}
	base, err := a.repoBaseBranch(ctx, is.ProjectID, cr.Repo)
	if err != nil {
		return RevertStarted{}, err
	}
	if base == "" {
		return RevertStarted{RunID: run.ID.String(), Refused: fmt.Sprintf("%s is no longer a repository of the project", cr.Repo)}, nil
	}
	var suites *SuiteSelection
	if snap.Suites != nil {
		// Nothing of Frankie's has checked the revert: the queue runs every
		// queue-phase suite on it (M20, D244).
		primary, err := a.primaryRepoName(ctx, is.ProjectID)
		if err != nil {
			return RevertStarted{}, err
		}
		suites = &SuiteSelection{Suites: snap.Suites, Repo: cmp.Or(primary, cr.Repo)}
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: RevertStepID, Attempt: 1, Kind: domain.StepAction})
	if err != nil {
		return RevertStarted{}, err
	}
	issue := IssueRunInput{IssueID: is.ID.String(), IssueKey: is.Key, Title: is.Title, SourceURL: is.SourceRef,
		Repo: cr.Repo, BaseBranch: base, Labels: is.Labels, Type: string(is.Type), EgressAllow: snap.EgressAllow}
	return RevertStarted{RunID: run.ID.String(), Request: RevertRequest{
		Issue: issue, RunID: run.ID.String(), WorkflowID: exec.ID, Coordinator: exec.ID,
		StepRunID: step.ID.String(), StepID: RevertStepID, Attempt: 1,
		Member: MemberResult{Repo: cr.Repo, BaseBranch: base, ChangeRequestID: cr.ID.String(), Merged: true, MergeSHA: cr.MergeSHA},
		Branch: cr.Branch, Number: cr.Number,
		Gates: QueueGatesOf(snap.Workflow, "", suites), Method: cmp.Or(snap.MergeMethod, domain.MergeSquash), CILogs: snap.CILogs,
		Why: fmt.Sprintf("Reverted from Frankie by %s: %s", cmp.Or(in.By, "someone"), strings.TrimSpace(in.Reason)),
	}}, nil
}

// primaryRepoName is the full name of the project's primary repository, or ""
// when it has none.
func (a *Activities) primaryRepoName(ctx context.Context, projectID uuid.UUID) (string, error) {
	repos, err := a.Store.ListProjectRepos(ctx, projectID)
	if err != nil {
		return "", err
	}
	for _, r := range repos {
		if r.Primary {
			return r.FullName, nil
		}
	}
	return "", nil
}

// repoBaseBranch is the base branch of a repository of the project, or ""
// when the project no longer links it.
func (a *Activities) repoBaseBranch(ctx context.Context, projectID uuid.UUID, repo string) (string, error) {
	repos, err := a.Store.ListProjectRepos(ctx, projectID)
	if err != nil {
		return "", err
	}
	for _, r := range repos {
		if strings.EqualFold(r.FullName, repo) {
			return cmp.Or(r.BaseBranch, "main"), nil
		}
	}
	return "", nil
}

// RevertFinish is how a person's revert ended (D228).
type RevertFinish struct {
	RunID     string
	StepRunID string `json:",omitempty"`
	// ChangeRequestID is the change request the revert takes back out.
	ChangeRequestID string
	Succeeded       bool
	Reason          string `json:",omitempty"`
}

// FinishRevert records how a person's revert ended (D228): the reverted change
// request reads reverted once its revert merged, and the run and its step end
// succeeded or failed, a failed run's transcript saying why. The issue keeps
// its status. Idempotent.
func (a *Activities) FinishRevert(ctx context.Context, in RevertFinish) error {
	runID, err1 := uuid.Parse(in.RunID)
	crID, err2 := uuid.Parse(in.ChangeRequestID)
	if err := errors.Join(err1, err2); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if in.Succeeded {
		if err := a.Store.RecordChangeRequestReverted(ctx, crID); err != nil {
			return err
		}
	}
	if in.StepRunID != "" {
		if err := a.FinishStep(ctx, StepEnd{StepRunID: in.StepRunID, Succeeded: in.Succeeded}); err != nil {
			return err
		}
	}
	r, err := a.Store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if r.Status.Terminal() {
		return nil
	}
	to := domain.ExecFailed
	if in.Succeeded {
		to = domain.ExecSucceeded
	}
	if !in.Succeeded {
		payload, _ := json.Marshal(map[string]string{"message": "revert failed", "detail": in.Reason})
		if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, Type: domain.EventError, Payload: payload}); err != nil {
			return err
		}
	}
	if r.Status == domain.ExecPending {
		if _, err := a.Store.TransitionRun(ctx, runID, domain.ExecPending, domain.ExecRunning); err != nil {
			return err
		}
	}
	_, err = a.Store.TransitionRun(ctx, runID, domain.ExecRunning, to)
	return err
}
