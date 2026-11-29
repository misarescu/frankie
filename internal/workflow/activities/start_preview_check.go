package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// previewCheckWorkflowVersion is the workflow version recorded on a preview
// check's run.
const previewCheckWorkflowVersion = "preview-check"

// PreviewCheckInput is one check of the head of an open change request no
// run opened (D151, D158), with what the project's configuration said when
// the poller found it (invariant 4).
type PreviewCheckInput struct {
	Repo             string
	Number           int
	ChangeRequestURL string
	Title            string
	// Branch is the change request's source branch, in Repo; BaseBranch the
	// one it targets.
	Branch     string
	BaseBranch string
	HeadSHA    string
	// Mode is config.PreviewChecksAuto, or config.PreviewChecksHuman when a
	// person decides first.
	Mode  string
	Stage config.Stage
	// CILogs bound what is read of failed CI checks' logs.
	CILogs domain.CILogLimits `json:",omitzero"`
}

// PreviewCheckWorkflowID names the workflow that checks one head of a change
// request; a newer head is another workflow, which the poller starts and the
// older one is canceled for.
func PreviewCheckWorkflowID(repo string, number int, headSHA string) string {
	return fmt.Sprintf("preview-check-%s-%d-%s", strings.ReplaceAll(repo, "/", "-"), number, headSHA[:min(len(headSHA), 12)])
}

// Issue is the input the preview Activities take for the check: a check has
// no issue, so its key names the change request.
func (in PreviewCheckInput) Issue() IssueRunInput {
	return IssueRunInput{IssueKey: fmt.Sprintf("pr-%d", in.Number), Title: in.Title, Repo: in.Repo, BaseBranch: in.BaseBranch}
}

// PreviewCheckStarted identifies the check and the run that is its subject.
type PreviewCheckStarted struct {
	CheckID string
	RunID   string
}

// StartPreviewCheck records the check of the change request's head and the run
// whose subject it is, and starts the run. Idempotent: a retry gets the check
// and the run it recorded.
func (a *Activities) StartPreviewCheck(ctx context.Context, in PreviewCheckInput) (PreviewCheckStarted, error) {
	exec := activity.GetInfo(ctx).WorkflowExecution
	check, err := a.Store.UpsertPreviewCheck(ctx, store.NewPreviewCheck{Repo: in.Repo, Number: in.Number, ChangeRequestURL: in.ChangeRequestURL,
		Title: in.Title, Branch: in.Branch, BaseBranch: in.BaseBranch, HeadSHA: in.HeadSHA, TemporalWorkflowID: exec.ID})
	if err != nil {
		return PreviewCheckStarted{}, temporal.NewNonRetryableApplicationError(err.Error(), "input", err)
	}
	// The run keeps what the check ran with, as an issue's run keeps its snapshot (invariant 4).
	snap, err := json.Marshal(struct {
		PreviewCheck PreviewCheckInput `json:"previewCheck"`
	}{in})
	if err != nil {
		return PreviewCheckStarted{}, temporal.NewNonRetryableApplicationError("encode preview check", "input", err)
	}
	run, err := a.Store.PreviewCheckRun(ctx, store.NewRun{PreviewCheckID: check.ID, WorkflowSnapshot: snap, WorkflowVersion: previewCheckWorkflowVersion,
		TemporalWorkflowID: exec.ID, TemporalRunID: exec.RunID})
	if err != nil {
		return PreviewCheckStarted{}, fmt.Errorf("start preview check run: %w", err)
	}
	if run.Status == domain.ExecPending {
		if run, err = a.Store.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
			return PreviewCheckStarted{}, err
		}
	}
	return PreviewCheckStarted{CheckID: check.ID.String(), RunID: run.ID.String()}, nil
}
