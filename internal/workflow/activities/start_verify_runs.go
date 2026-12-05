package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// StartVerifyRunsRequest names the targets to start after a release passed a
// stage (M20, D250).
type StartVerifyRunsRequest struct {
	ReleaseID string
	Stage     string
	Targets   []string
}

// StartVerifyRuns starts a Verify run for each target of a stage that passed,
// with trigger release (M20, D250). A target with an active run, or one the
// project's config no longer has, is skipped: the release never waits on a
// Verify run and never fails for one. A run that cannot start for another
// reason is reported once every target was tried. Not idempotent across
// retries, but a second start of a target finds its first run active or
// finished, and findings are filed per fingerprint.
func (a *Activities) StartVerifyRuns(ctx context.Context, req StartVerifyRunsRequest) error {
	if a.VerifyStarter == nil || len(req.Targets) == 0 {
		return nil
	}
	id, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("start verify runs: bad release id", "input", err)
	}
	rel, err := a.Store.GetRelease(ctx, id)
	if err != nil {
		return fmt.Errorf("start verify runs: release: %w", err)
	}
	var errs []error
	for _, target := range req.Targets {
		_, err := a.VerifyStarter.Start(ctx, VerifyStart{ProjectID: rel.ProjectID, Target: target, Trigger: domain.VerifyTriggerRelease,
			ReleaseID: rel.ID, By: "release " + req.Stage})
		switch {
		case err == nil:
		case errors.Is(err, ErrVerifyTargetBusy), errors.Is(err, ErrVerifyTargetUnknown):
			a.Log.Info("verify: run after a release skipped", "release", req.ReleaseID, "stage", req.Stage, "target", target, "reason", err.Error())
		default:
			errs = append(errs, fmt.Errorf("target %s: %w", target, err))
		}
	}
	return errors.Join(errs...)
}
