package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// FlagRolloutStarted identifies the run that is a rollout.
type FlagRolloutStarted struct {
	RunID string
}

// StartFlagRolloutRun records the run of this execution of a flag's rollout
// and starts it (D161). The run keeps what the rollout runs with, as an
// issue's run keeps its snapshot (invariant 4). The flag stops being held: a
// rollout that runs is not waiting for anyone to resume it. A run an earlier
// execution left open is ended, since nothing runs it. Idempotent: a retry
// finds the run of its execution.
func (a *Activities) StartFlagRolloutRun(ctx context.Context, in FlagRolloutInput) (FlagRolloutStarted, error) {
	flagID, err := uuid.Parse(in.FlagID)
	if err != nil {
		return FlagRolloutStarted{}, temporal.NewNonRetryableApplicationError("bad flag id", "input", err)
	}
	exec := activity.GetInfo(ctx).WorkflowExecution
	run, err := a.Store.GetRunByTemporalRunID(ctx, exec.RunID)
	if errors.Is(err, store.ErrNotFound) {
		run, err = a.createFlagRun(ctx, flagID, in, exec.ID, exec.RunID)
	}
	if err != nil {
		return FlagRolloutStarted{}, err
	}
	if run.Status == domain.ExecPending {
		if run, err = a.Store.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
			return FlagRolloutStarted{}, err
		}
	}
	flag, err := a.Store.GetFlagByID(ctx, flagID)
	if err != nil {
		return FlagRolloutStarted{}, err
	}
	if flag.HeldReason != "" {
		if _, err := a.Store.SetFlagState(ctx, flagID, flag.State, flag.Percentage); err != nil {
			return FlagRolloutStarted{}, err
		}
	}
	return FlagRolloutStarted{RunID: run.ID.String()}, nil
}

func (a *Activities) createFlagRun(ctx context.Context, flagID uuid.UUID, in FlagRolloutInput, workflowID, temporalRunID string) (domain.Run, error) {
	earlier, err := a.Store.ListFlagRuns(ctx, flagID)
	if err != nil {
		return domain.Run{}, err
	}
	for _, r := range earlier {
		if !r.Status.Terminal() {
			if _, err := a.Store.TransitionRun(ctx, r.ID, r.Status, domain.ExecCanceled); err != nil {
				return domain.Run{}, err
			}
		}
	}
	snap, err := json.Marshal(struct {
		FlagRollout FlagRolloutInput `json:"flagRollout"`
	}{in})
	if err != nil {
		return domain.Run{}, temporal.NewNonRetryableApplicationError("encode the flag rollout", "input", err)
	}
	run, err := a.Store.CreateRun(ctx, store.NewRun{FlagID: flagID, WorkflowSnapshot: snap, WorkflowVersion: flagRolloutVersion,
		TemporalWorkflowID: workflowID, TemporalRunID: temporalRunID})
	if errors.Is(err, store.ErrConflict) { // a concurrent attempt of this activity created it
		return a.Store.GetRunByTemporalRunID(ctx, temporalRunID)
	}
	if err != nil {
		return domain.Run{}, fmt.Errorf("start flag rollout run: %w", err)
	}
	return run, nil
}
