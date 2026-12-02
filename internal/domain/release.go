package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// ReleaseStatus is the lifecycle state shared by Releases and their
// Deployments (docs/spec/02-domain-model.md, D110).
type ReleaseStatus string

// Release and deployment statuses. rolled_back is a failure whose stage was
// put back to what it ran before.
const (
	ReleasePending    ReleaseStatus = "pending"
	ReleaseInProgress ReleaseStatus = "in_progress"
	ReleaseSucceeded  ReleaseStatus = "succeeded"
	ReleaseFailed     ReleaseStatus = "failed"
	ReleaseRolledBack ReleaseStatus = "rolled_back"
)

// releaseTransitions: a release (or deployment) starts, then succeeds or
// fails; a failed one is rolled back once its driver has undone it (FR-RL-2),
// or straight from in_progress when the rollback is part of the failure. One
// that never started can fail (e.g. it was superseded or its project's stages
// are invalid).
var releaseTransitions = map[ReleaseStatus][]ReleaseStatus{
	ReleasePending:    {ReleaseInProgress, ReleaseFailed},
	ReleaseInProgress: {ReleaseSucceeded, ReleaseFailed, ReleaseRolledBack},
	ReleaseFailed:     {ReleaseRolledBack},
	ReleaseSucceeded:  {},
	ReleaseRolledBack: {},
}

// Valid reports whether s is a known release status.
func (s ReleaseStatus) Valid() bool {
	_, ok := releaseTransitions[s]
	return ok
}

// Terminal reports whether nothing follows s. failed is not terminal: a
// rollback may still follow it.
func (s ReleaseStatus) Terminal() bool {
	return s.Valid() && len(releaseTransitions[s]) == 0
}

// Finished reports whether s is an outcome: succeeded, failed or rolled back.
func (s ReleaseStatus) Finished() bool {
	return s == ReleaseSucceeded || s == ReleaseFailed || s == ReleaseRolledBack
}

// CanTransitionRelease reports whether a Release or Deployment may move from
// one status to another.
func CanTransitionRelease(from, to ReleaseStatus) bool {
	for _, next := range releaseTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// ReleaseCommit is the commit of one repository of a project that a release
// records (D180).
type ReleaseCommit struct {
	Repo string
	SHA  string
}

// Release is a commit of every repository of a project plus the issues it
// contains (D110, D180): the merged issues not yet released whose change
// requests merged no later than the commit of their repository. It moves
// through the project's stages; when it succeeds, its issues are released.
type Release struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	// Repo and SHA are the primary repository's commit, the one the release's
	// workflow, version and provider release belong to.
	Repo string
	SHA  string
	// Commits are the commits of every repository of the project, in the
	// project's order, the primary's included. A release made before D180
	// records the primary's alone.
	Commits []ReleaseCommit
	Status  ReleaseStatus
	// IssueIDs are the issues it contains, in the order they merged.
	IssueIDs []uuid.UUID
	// Reason says why it failed or was rolled back.
	Reason string
	// BugIssueRef is the bug issue opened on the provider when its
	// verification failed (D115), e.g. a GitHub issue URL.
	BugIssueRef string
	// Bump, Notes and NotesSource are what the release agent, or its
	// fallback, prepared (D129).
	Bump        Bump
	Notes       string
	NotesSource NotesSource
	// Version is the version a succeeded release got, e.g. v0.3.0;
	// ProviderReleaseURL its provider release; PublishError why publishing it
	// failed (D129).
	Version            string
	ProviderReleaseURL string
	PublishError       string
	// Versions are the version each repository of the release got, in the
	// project's order, the primary's included (D186). A repository with no
	// change since its last version has none. Bump through PublishError above
	// are the primary's.
	Versions   []ReleaseVersion
	CreatedAt  time.Time
	UpdatedAt  time.Time
	FinishedAt *time.Time
}

// ReleaseVersion is what one repository of a release got (D186): the bump and
// notes the release agent, or its fallback, prepared, then the version, once the
// release succeeded, and its provider release.
type ReleaseVersion struct {
	Repo string
	// SHA is the repository's commit the version names.
	SHA         string
	Bump        Bump
	Notes       string
	NotesSource NotesSource
	// Version is e.g. v0.3.0; ProviderReleaseURL its provider release;
	// PublishError why publishing it failed.
	Version            string
	ProviderReleaseURL string
	PublishError       string
}

// VersionOf is repo's version in the release, if it has a row for it.
func (r Release) VersionOf(repo string) (ReleaseVersion, bool) {
	for _, v := range r.Versions {
		if v.Repo == repo {
			return v, true
		}
	}
	return ReleaseVersion{}, false
}

// CommitOf is repo's commit in the release.
func (r Release) CommitOf(repo string) (string, bool) {
	for _, c := range r.Commits {
		if c.Repo == repo {
			return c.SHA, true
		}
	}
	return "", false
}

// Verification is how a stage's verification of a release ended (D116), as
// its deployment records it (D130). Failures name the failed tests and the
// issues they are tagged with (FR-TA-3). Inconclusive: the verification could
// not judge the release, so its failure is the stage's, not a bug in it.
type Verification struct {
	Passed       bool          `json:"passed"`
	Inconclusive bool          `json:"inconclusive,omitempty"`
	Summary      string        `json:"summary"`
	Failures     []TestFailure `json:"failures,omitempty"`
	// FlagState is the state the release's feature flags were in while the
	// suite ran, FlagsOff or FlagsOn; empty when the release has no flags
	// (D162).
	FlagState string `json:"flag_state,omitempty"`
}

// The flag states a verification runs in (D162).
const (
	FlagsOff = "off"
	FlagsOn  = "on"
)

// Deployment is a Release at one Stage: what its driver did and how it ended.
type Deployment struct {
	ID        uuid.UUID
	ReleaseID uuid.UUID
	Stage     string
	Driver    string
	// Repo is the repository whose commit the stage deploys, the one that
	// declares the stage (D185); empty for a deployment recorded before it,
	// which means the release's primary.
	Repo string
	// DriverState is the driver's own record of what it did (e.g. the GitOps
	// commit it made), opaque to the control plane and handed back to the
	// driver for Status and Rollback (D109).
	DriverState json.RawMessage
	Status      ReleaseStatus
	// Reason says why it failed or was rolled back.
	Reason string
	// Verification is how the stage's verification ended, once it ran (D130).
	Verification *Verification
	// FlagVerifications is how the verification of each flag state ended, in
	// the order they ran, for a release with feature flags (D162).
	FlagVerifications []Verification
	// NotDeployed are the repositories of the release's commits the stage's
	// driver did not deploy (D180); not an error.
	NotDeployed []string
	StartedAt   *time.Time
	FinishedAt  *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}
