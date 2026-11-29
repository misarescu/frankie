package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// OpenFlagStep records one step of a flag's rollout as a step of the rollout's
// run and, when the step asks for a person's approval, opens its human gate,
// which the approvals inbox shows and whose decision the API signals to the
// rollout workflow (D161). It returns the step run's ID, which is also the ID
// of the driver's deployment for the step. Idempotent: a retry finds the step
// and the approval it opened.
func (a *Activities) OpenFlagStep(ctx context.Context, s FlagStep) (string, error) {
	runID, err1 := uuid.Parse(s.RunID)
	flagID, err2 := uuid.Parse(s.FlagID)
	if err := errors.Join(err1, err2); err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if s.Index < 0 || s.Index >= len(s.Stage.Steps) {
		return "", temporal.NewNonRetryableApplicationError(fmt.Sprintf("step %d of %d", s.Index, len(s.Stage.Steps)), "input", nil)
	}
	st := s.Step()
	kind := domain.StepAction
	if st.Approval() {
		kind = domain.StepGate
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: runID, StepID: s.StepID(), Attempt: 1, Kind: kind})
	if err != nil {
		return "", err
	}
	if !st.Approval() {
		return step.ID.String(), nil
	}
	flag, err := a.Store.GetFlagByID(ctx, flagID)
	if err != nil {
		return "", err
	}
	reason, sha, err := a.flagGateReason(ctx, flag, st)
	if err != nil {
		return "", err
	}
	if err := a.OpenHumanGate(ctx, HumanGateRequest{RunID: s.RunID, StepRunID: step.ID.String(), StepID: s.StepID(),
		Reason: reason, CommitSHA: sha, ExpiresAt: s.ExpiresAt}); err != nil {
		return "", err
	}
	return step.ID.String(), nil
}

// flagGateReason asks a person to roll a flag out to a step, and says what the
// step means; sha is the commit of the release that introduced the flag.
func (a *Activities) flagGateReason(ctx context.Context, flag domain.Flag, st config.RolloutStep) (reason, sha string, err error) {
	is, err := a.Store.GetIssue(ctx, flag.IssueID)
	if err != nil {
		return "", "", err
	}
	what := fmt.Sprintf("%s: %s", is.Key, is.Title)
	if flag.ReleaseID != nil {
		rel, err := a.Store.GetRelease(ctx, *flag.ReleaseID)
		if err != nil {
			return "", "", err
		}
		sha = rel.SHA
		what += fmt.Sprintf(", released in %s", short(rel.SHA))
	}
	state, pct := FlagStepState(st)
	return fmt.Sprintf("Roll flag `%s` out to %s.\n\nThe flag keeps %s behind it. It is shown to %s now. "+
		"Approve to show it to %s, or reject to hold the rollout here: the flag stays where it is and a member can resume it from the project's Flags page.",
		flag.Key, flagStepWords(state, pct), what, flagExposure(flag.State, flag.Percentage), describeFlagStep(st)), sha, nil
}

// flagStepWords names where a step puts a flag, for a gate's first line.
func flagStepWords(state domain.RolloutState, pct int) string {
	switch state {
	case domain.RolloutInternal:
		return "internal users"
	case domain.RolloutTestPool:
		return "the test pool"
	case domain.RolloutPercentage:
		return fmt.Sprintf("%d%% of users", pct)
	}
	return "everyone"
}

// flagExposure says who sees a flag's feature in a state.
func flagExposure(state domain.RolloutState, pct int) string {
	switch state {
	case domain.RolloutOff:
		return "nobody"
	case domain.RolloutInternal:
		return "the internal users only"
	case domain.RolloutTestPool:
		return "the internal users and the test pool"
	case domain.RolloutPercentage:
		return fmt.Sprintf("%d%% of all users, besides the internal users and the test pool", pct)
	}
	return "everyone"
}
