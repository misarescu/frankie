package activities

import (
	"cmp"
	"context"
)

// AwaitFlag asks the stage's driver, every Release.PollInterval, whether the
// stage serves the flag as the step set it, until it does, the driver reports
// it failed, or the stage's readyTimeout passes (Release.StageTimeout when it
// sets none; D161). It heartbeats while it waits.
func (a *Activities) AwaitFlag(ctx context.Context, s FlagStep) (StageStatus, error) {
	t, err := a.resolveFlagStep(ctx, s)
	if err != nil {
		return StageStatus{}, err
	}
	return a.awaitDriver(ctx, t.driver, t.request, s.Stage.Name, t.release.SHA, cmp.Or(s.Stage.ReadyTimeout, a.Release.stageTimeout()))
}
