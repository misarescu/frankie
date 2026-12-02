package activities

import (
	"cmp"
	"context"
	"encoding/json"

	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/drivers"
)

// The Activities below change the feature flags of a stage that verifies a
// release in both flag states (D162): the stage's flag driver (ReleaseStage.Flags)
// edits the flag file the stage's app reads, while the stage's own driver
// deploys the app. The flag driver's state is the workflow's: each Activity
// returns the state it ended in, and the next one gets it back as
// StageRequest.FlagDriverState. Retries are safe: a flag driver takes a repeated
// Publish, Promote or Rollback as the same change (D160).

// flagCall resolves a stage's flag driver and the request it gets for the
// deployment: the stage's flags as the subject's, its own state.
func (a *Activities) flagCall(ctx context.Context, req StageRequest) (drivers.Driver, drivers.Request, error) {
	if req.Stage.Flags == nil {
		return nil, drivers.Request{}, temporal.NewNonRetryableApplicationError("stage "+req.Stage.Name+" has no flags", "input", nil)
	}
	c, err := a.resolve(ctx, req)
	if err != nil {
		return nil, drivers.Request{}, err
	}
	d, err := a.driverRegistry().Get(req.Stage.Flags.Driver)
	if err != nil {
		return nil, drivers.Request{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	r := c.request
	r.Stage.Config = orEmptyObject(req.Stage.Flags.Config)
	r.Subject.Flags = req.Stage.Flags.Keys
	r.Deployment.State = orEmptyObject(req.FlagDriverState)
	return d, r, nil
}

func orEmptyObject(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(drivers.EmptyState)
	}
	return raw
}

// PublishStageFlags adds the release's flags to the stage's flag file, off, and
// returns the flag driver's state.
func (a *Activities) PublishStageFlags(ctx context.Context, req StageRequest) (json.RawMessage, error) {
	d, r, err := a.flagCall(ctx, req)
	if err != nil {
		return nil, err
	}
	state, err := d.Publish(ctx, r)
	if err != nil {
		return nil, driverError("publish the flags to "+req.Stage.Name, err)
	}
	return json.RawMessage(state), nil
}

// PromoteStageFlags moves each of the release's flags to full in the stage's
// flag file and returns the flag driver's state.
func (a *Activities) PromoteStageFlags(ctx context.Context, req StageRequest) (json.RawMessage, error) {
	d, r, err := a.flagCall(ctx, req)
	if err != nil {
		return nil, err
	}
	for _, key := range req.Stage.Flags.Keys {
		state, err := d.Promote(ctx, r, drivers.RolloutStep{Name: config.StepFull, Percentage: 100, Flag: key})
		if err != nil {
			return nil, driverError("turn "+key+" on in "+req.Stage.Name, err)
		}
		r.Deployment.State = state
	}
	return json.RawMessage(r.Deployment.State), nil
}

// AwaitStageFlags waits, as AwaitStage does, until the stage's flag driver
// reports that what it changed is served.
func (a *Activities) AwaitStageFlags(ctx context.Context, req StageRequest) (StageStatus, error) {
	d, r, err := a.flagCall(ctx, req)
	if err != nil {
		return StageStatus{}, err
	}
	return a.awaitDriver(ctx, d, r, req.Stage.Name+" flags", req.subject().SHA, cmp.Or(req.Stage.ReadyTimeout, a.Release.stageTimeout()))
}

// RollbackStageFlags puts the stage's flag file back to what it was before the
// deployment and returns the flag driver's state.
func (a *Activities) RollbackStageFlags(ctx context.Context, req StageRequest) (json.RawMessage, error) {
	d, r, err := a.flagCall(ctx, req)
	if err != nil {
		return nil, err
	}
	state, err := d.Rollback(ctx, r)
	if err != nil {
		return nil, driverError("roll back the flags of "+req.Stage.Name, err)
	}
	return json.RawMessage(state), nil
}
