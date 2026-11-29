package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// StartFlagRolloutsRequest asks to start the rollouts of the flags a release
// introduced, at the progressive stage that published them.
type StartFlagRolloutsRequest struct {
	ReleaseID string
	Repo      string
	Flags     []string
	Stage     ReleaseStage
}

// StartFlagRollouts records each of a release's flags as off, with the issue
// that named it and the rollout stage as the release snapshotted it, and starts
// its rollout (D161). It returns the keys of the rollouts it started. A flag
// that is further along, or held for a person to resume, or whose rollout runs,
// is left alone: releasing the flag's feature again must not move it. Idempotent:
// a retry starts what the first attempt did not.
func (a *Activities) StartFlagRollouts(ctx context.Context, req StartFlagRolloutsRequest) ([]string, error) {
	relID, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return nil, temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	rel, err := a.Store.GetRelease(ctx, relID)
	if err != nil {
		return nil, err
	}
	project, err := a.Store.GetProject(ctx, rel.ProjectID)
	if err != nil {
		return nil, err
	}
	stage, err := json.Marshal(req.Stage)
	if err != nil {
		return nil, temporal.NewNonRetryableApplicationError("encode the rollout stage", "input", err)
	}
	issueOf := map[string]uuid.UUID{} // flag key -> the first issue of the release that names it
	for _, id := range rel.IssueIDs {
		is, err := a.Store.GetIssue(ctx, id)
		if err != nil {
			return nil, err
		}
		if _, seen := issueOf[is.FlagName]; !seen && is.FlagName != "" {
			issueOf[is.FlagName] = is.ID
		}
	}

	var started []string
	for _, key := range req.Flags {
		fk, err := domain.ParseFlagKey(key)
		if err != nil {
			return nil, temporal.NewNonRetryableApplicationError(err.Error(), "input", err)
		}
		issueID := issueOf[key]
		if issueID == uuid.Nil {
			return nil, temporal.NewNonRetryableApplicationError(fmt.Sprintf("no issue of release %s names the flag %s", rel.ID, key), "input", nil)
		}
		flag, err := a.Store.UpsertFlag(ctx, store.NewFlag{ProjectID: project.ID, Key: fk, IssueID: issueID, ReleaseID: &rel.ID, Stage: stage})
		if err != nil {
			return nil, err
		}
		if flag.State != domain.RolloutOff || flag.HeldReason != "" || a.Rollouts == nil {
			continue
		}
		// A flag keeps the stage it was introduced at (invariant 4), also when
		// a later release names it again.
		flagStage, found, err := FlagStage(flag)
		if err != nil {
			return nil, temporal.NewNonRetryableApplicationError(err.Error(), "input", err)
		}
		if !found {
			flagStage = req.Stage
		}
		err = a.Rollouts.StartFlagRollout(ctx, FlagRolloutInput{FlagID: flag.ID.String(), Project: project.KeyPrefix, Key: fk, Repo: req.Repo, Stage: flagStage})
		switch {
		case errors.Is(err, ErrRolloutRunning):
		case err != nil:
			return nil, fmt.Errorf("start the rollout of flag %s: %w", key, err)
		default:
			started = append(started, key)
		}
	}
	return started, nil
}
