package activities

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// EndFlagRolloutRequest ends a flag's rollout: how far it got, and why it
// stopped short.
type EndFlagRolloutRequest struct {
	FlagID string
	RunID  string
	// StepRunID is the step that was in flight, ended as failed when it did
	// not complete; empty when none was.
	StepRunID string `json:",omitempty"`
	// Status is succeeded when the flag reached the last step, canceled when
	// the workflow was, else failed.
	Status domain.ExecStatus
	// HeldReason is why the rollout stopped, which holds the flag until a
	// person resumes it; empty with Status succeeded.
	HeldReason string `json:",omitempty"`
}

// EndFlagRollout records how a flag's rollout ended (D161): the run's status,
// and what holds the flag when the rollout stopped before its last step.
// Idempotent.
func (a *Activities) EndFlagRollout(ctx context.Context, req EndFlagRolloutRequest) error {
	flagID, err1 := uuid.Parse(req.FlagID)
	runID, err2 := uuid.Parse(req.RunID)
	if err := errors.Join(err1, err2); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if req.StepRunID != "" {
		if err := a.FinishStep(ctx, StepEnd{StepRunID: req.StepRunID}); err != nil {
			return err
		}
	}
	if req.HeldReason != "" {
		if _, err := a.Store.HoldFlag(ctx, flagID, req.HeldReason); err != nil {
			return err
		}
	}
	run, err := a.Store.GetRun(ctx, runID)
	if err != nil || run.Status.Terminal() {
		return err
	}
	if run.Status == domain.ExecPending {
		if run, err = a.Store.TransitionRun(ctx, runID, domain.ExecPending, domain.ExecRunning); err != nil {
			return err
		}
	}
	if !domain.CanTransitionExec(run.Status, req.Status) {
		return temporal.NewNonRetryableApplicationError("bad run status "+string(req.Status), "input", nil)
	}
	_, err = a.Store.TransitionRun(ctx, runID, run.Status, req.Status)
	return err
}
