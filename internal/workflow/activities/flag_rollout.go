package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

// A flag's rollout (D161): a Run of the flag with one step per rollout step of
// the progressive stage the flag was introduced at. The types and helpers here
// are shared by the Activities that run it and by the workflow.

// FlagRolloutWorkflowType is the rollout workflow's registered type name.
const FlagRolloutWorkflowType = "FlagRollout"

// flagRolloutVersion is the workflow version recorded on a flag's runs.
const flagRolloutVersion = "flag-rollout"

// FlagRolloutWorkflowID names the workflow that rolls one flag of a project
// out, by the project's key prefix: one per flag, so a flag has one rollout at
// a time.
func FlagRolloutWorkflowID(project string, key domain.FlagKey) string {
	return fmt.Sprintf("flag/%s/%s", project, key)
}

// ErrRolloutRunning is what a RolloutStarter returns when the flag's rollout
// is already running.
var ErrRolloutRunning = errors.New("a rollout of the flag is running")

// RolloutStarter starts a flag's rollout workflow; the control plane's
// Temporal adapter is one. It returns ErrRolloutRunning when the flag's
// workflow is running.
type RolloutStarter interface {
	StartFlagRollout(ctx context.Context, in FlagRolloutInput) error
}

// FlagRolloutInput is one rollout of a flag, with what the project's
// configuration said when the release that introduced the flag ran (invariant
// 4): the rollout stage and its steps.
type FlagRolloutInput struct {
	FlagID string
	// Project is the key prefix of the flag's project, Key the flag's key.
	Project string
	Key     domain.FlagKey
	Repo    string
	Stage   ReleaseStage
	// From is the index in Stage.Steps of the step the rollout starts at: 0
	// for a new flag, the step after where a held flag stands when resumed.
	From int
	// By is the person who resumed the rollout; empty when a release started it.
	By string `json:",omitempty"`
}

// FlagStep is one step of a flag's rollout as the workflow carries it between
// the Activities that run it.
type FlagStep struct {
	FlagID string
	RunID  string
	Repo   string
	Stage  ReleaseStage
	// Index is the step's place in Stage.Steps.
	Index int
	// StepRunID is the step's StepRun once OpenFlagStep recorded it; its ID is
	// the ID of the driver's deployment, so a retried promotion is the same one.
	StepRunID string `json:",omitempty"`
	// DriverState is what the driver returned from Promote.
	DriverState json.RawMessage `json:",omitempty"`
	// ExpiresAt is when the step's human gate times out.
	ExpiresAt time.Time `json:",omitzero"`
}

// Step is the rollout step.
func (s FlagStep) Step() config.RolloutStep { return s.Stage.Steps[s.Index] }

// StepID names the step in its run: internal, test-pool, percentage-25, full.
func (s FlagStep) StepID() string { return flagStepID(s.Step()) }

func flagStepID(st config.RolloutStep) string {
	if st.Name == config.StepPercentage {
		return fmt.Sprintf("%s-%d", st.Name, st.Percentage)
	}
	return st.Name
}

// FlagStepState is where the step puts a flag: its state and, in the
// percentage state, its percentage.
func FlagStepState(st config.RolloutStep) (domain.RolloutState, int) {
	switch st.Name {
	case config.StepInternal:
		return domain.RolloutInternal, 0
	case config.StepTestPool:
		return domain.RolloutTestPool, 0
	case config.StepPercentage:
		return domain.RolloutPercentage, st.Percentage
	}
	return domain.RolloutFull, 0
}

// NextFlagStep is the index of the first step that puts the flag somewhere
// more exposed than it stands, which is where a rollout resumes: the step a
// rejection or a failure stopped at, or after the last one that passed.
// It is len(steps) when the flag has reached the last.
func NextFlagStep(steps []config.RolloutStep, state domain.RolloutState, percentage int) int {
	for i, st := range steps {
		s, pct := FlagStepState(st)
		if s.Rank() > state.Rank() || (s == state && pct > percentage) {
			return i
		}
	}
	return len(steps)
}

// describeFlagStep says who a step opens the flag to.
func describeFlagStep(st config.RolloutStep) string {
	switch st.Name {
	case config.StepInternal:
		return "the project's internal users"
	case config.StepTestPool:
		return "the internal users and the test pool"
	case config.StepPercentage:
		return fmt.Sprintf("%d%% of all users, besides the internal users and the test pool", st.Percentage)
	}
	return "everyone"
}

// flagStepTarget is what the driver calls of a rollout step need.
type flagStepTarget struct {
	flag    domain.Flag
	release domain.Release
	driver  drivers.Driver
	request drivers.Request
}

// resolveFlagStep finds what a step's driver calls need: the flag, its release
// (the subject of the driver's request), the stage's driver, and the request,
// whose deployment is the step's.
func (a *Activities) resolveFlagStep(ctx context.Context, s FlagStep) (flagStepTarget, error) {
	flagID, err1 := uuid.Parse(s.FlagID)
	depID, err2 := uuid.Parse(s.StepRunID)
	if err := errors.Join(err1, err2); err != nil {
		return flagStepTarget{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if s.Index < 0 || s.Index >= len(s.Stage.Steps) {
		return flagStepTarget{}, temporal.NewNonRetryableApplicationError(fmt.Sprintf("step %d of %d", s.Index, len(s.Stage.Steps)), "input", nil)
	}
	d, err := a.driverRegistry().Get(s.Stage.Driver)
	if err != nil {
		return flagStepTarget{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	flag, err := a.Store.GetFlagByID(ctx, flagID)
	if err != nil {
		return flagStepTarget{}, err
	}
	if flag.ReleaseID == nil {
		return flagStepTarget{}, temporal.NewNonRetryableApplicationError("flag "+string(flag.Key)+" has no release", "input", nil)
	}
	rel, err := a.Store.GetRelease(ctx, *flag.ReleaseID)
	if err != nil {
		return flagStepTarget{}, err
	}
	state := s.DriverState
	if len(state) == 0 {
		state = json.RawMessage(drivers.EmptyState)
	}
	return flagStepTarget{flag: flag, release: rel, driver: d, request: drivers.Request{
		Stage:      drivers.Stage{Name: s.Stage.Name, Config: s.Stage.Config},
		Subject:    drivers.Subject{Repo: s.Repo, SHA: rel.SHA, ReleaseID: rel.ID},
		Deployment: drivers.Deployment{ID: depID, State: state},
	}}, nil
}

// FlagStage is the rollout stage a flag was introduced at, as its row kept it
// (invariant 4); false when the row has none.
func FlagStage(f domain.Flag) (ReleaseStage, bool, error) {
	if len(f.Stage) == 0 {
		return ReleaseStage{}, false, nil
	}
	var st ReleaseStage
	if err := json.Unmarshal(f.Stage, &st); err != nil {
		return ReleaseStage{}, false, fmt.Errorf("flag %s: decode its rollout stage: %w", f.Key, err)
	}
	return st, true, nil
}
