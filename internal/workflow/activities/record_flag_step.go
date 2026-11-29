package activities

import (
	"context"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"
)

// RecordFlagStep records that the stage serves the flag as the step set it
// (D161): the flag's new state, and, when it reached full, the time its cleanup
// clock starts; it clears what held the rollout. The step run ends as it did:
// a gate keeps the decision, an automatic step succeeds. Idempotent.
func (a *Activities) RecordFlagStep(ctx context.Context, s FlagStep) error {
	flagID, err := uuid.Parse(s.FlagID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad flag id", "input", err)
	}
	if s.Index < 0 || s.Index >= len(s.Stage.Steps) {
		return temporal.NewNonRetryableApplicationError("step out of range", "input", nil)
	}
	state, pct := FlagStepState(s.Step())
	if _, err := a.Store.SetFlagState(ctx, flagID, state, pct); err != nil {
		return err
	}
	return a.FinishStep(ctx, StepEnd{StepRunID: s.StepRunID, Succeeded: true})
}
