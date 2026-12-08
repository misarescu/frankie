package activities

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// VerifyChangeInput is one issue of a release a Verify run is given to prove (D286):
// the issue as the store has it, for the session's "changes to prove" section.
// A run another trigger started carries none.
type VerifyChangeInput struct {
	IssueID uuid.UUID
	Key     string
	Title   string
	Type    domain.IssueType
	Labels  []string
	// Flag is the feature flag the change ships behind (D159); empty for none.
	Flag string
	// Spec and AcceptanceCriteria are what a person asked the change to do;
	// either may be empty.
	Spec               string
	AcceptanceCriteria []string
}

// VerifyStart asks for a Verify run (M20, D249). Whoever starts one, a person
// from the API, the schedule, a release or the map's proof run, builds it the
// same way and hands it to a VerifyStarter.
type VerifyStart struct {
	ProjectID uuid.UUID
	// Target is the name of a target in the project's verify config.
	Target  string
	Trigger domain.VerifyTrigger
	// ReleaseID is the release that triggered the run; uuid.Nil for none.
	ReleaseID uuid.UUID
	// Changes are the release's issues the session proves (D286), one entry per
	// issue, in the order they merged. Empty for a trigger other than release.
	Changes []VerifyChangeInput
	// Ref is the branch the feature map and the workspace are read from; empty
	// means the base branch of the project's primary repository.
	Ref string
	// MaxJourneys, when positive, tells the session to walk at most that many
	// journeys of the map: a proof run of a draft map walks one (D251).
	MaxJourneys int
	// BudgetCapUSD, when positive, caps the run's budget below the target's.
	BudgetCapUSD float64
	// By is who or what asked: a person's name, or the trigger's own.
	By string
}

// VerifyStarter creates a Verify run and starts its workflow, returning the
// run's id. It refuses with the Err values below, which a caller maps to its
// own answer: a person is told, a schedule skips the tick.
type VerifyStarter interface {
	Start(ctx context.Context, in VerifyStart) (uuid.UUID, error)
}

// VerifyCreator is a VerifyStarter that can also make the run's row without
// starting its workflow, for a caller that runs the workflow itself as a child
// (the proof run of verify.prove, D251). Create returns the workflow's input.
type VerifyCreator interface {
	Create(ctx context.Context, in VerifyStart) (VerifyRunInput, error)
}

// Why a Verify run is not started.
var (
	// ErrVerifyTargetUnknown: the project's verify config has no such target.
	ErrVerifyTargetUnknown = errors.New("the project has no such verify target")
	// ErrVerifyNotOnDemand: the target does not let a person start a run.
	ErrVerifyNotOnDemand = errors.New("the target does not allow runs on demand")
	// ErrVerifyTargetBusy: a run of the target is queued or running.
	ErrVerifyTargetBusy = errors.New("a run of the target is already active")
	// ErrVerifyConfig: the repository's configuration cannot start a run (no
	// primary repository, or a config that does not parse). The wrapped error
	// says what to fix.
	ErrVerifyConfig = errors.New("the repository's verify configuration cannot start a run")
)
