package activities

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// previewGateStep names the human gate of a preview check in `human` mode.
const previewGateStep = "approve"

// PreviewGateRequest asks a person to say whether a change request's head is
// checked in a preview (D151).
type PreviewGateRequest struct {
	CheckID   string
	RunID     string
	Repo      string
	Number    int
	URL       string
	HeadSHA   string
	ExpiresAt time.Time
}

// OpenPreviewGate records a preview check's human gate as a step of its run,
// opens its approval, which the inbox shows and whose decision the API signals
// to the check's workflow, and marks the check waiting. It returns the gate's
// step run ID. Idempotent: a retry finds the step and the approval it opened.
func (a *Activities) OpenPreviewGate(ctx context.Context, req PreviewGateRequest) (string, error) {
	runID, err := uuid.Parse(req.RunID)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad run id", "input", err)
	}
	checkID, err := uuid.Parse(req.CheckID)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad preview check id", "input", err)
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: runID, StepID: previewGateStep, Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		return "", err
	}
	reason := fmt.Sprintf("The project asks a person before it checks a change request nobody ran an issue for in a preview. "+
		"Approve to check %s#%d at %s in a preview and set the %s commit status, or reject to leave it unchecked.",
		req.Repo, req.Number, short(req.HeadSHA), domain.PreviewStatusContext)
	if err := a.OpenHumanGate(ctx, HumanGateRequest{RunID: req.RunID, StepRunID: step.ID.String(), StepID: previewGateStep,
		Reason: reason, CommitSHA: req.HeadSHA, ChangeRequestURL: req.URL, ExpiresAt: req.ExpiresAt}); err != nil {
		return "", err
	}
	if _, err := a.Store.SetPreviewCheckStatus(ctx, checkID, domain.PreviewCheckWaiting, "waiting for a person to approve the check", ""); err != nil {
		return "", err
	}
	return step.ID.String(), nil
}
