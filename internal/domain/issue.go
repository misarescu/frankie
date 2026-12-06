package domain

import (
	"time"

	"github.com/google/uuid"
)

// Project groups repos, issues and configuration. M1 carries only identity.
type Project struct {
	ID        uuid.UUID
	Name      string
	KeyPrefix string // immutable; see ValidKeyPrefix
	// SpecApproval: issues need an approved spec unless a label says otherwise (D64).
	SpecApproval bool
	// AutoPlans: a planner's breakdown is written at once, with no person's
	// approval (planApproval: auto, D273).
	AutoPlans bool
	// TriageMode is triage of the repo's config (D220, D270): TriageOff,
	// TriageAuto or TriageConfirm.
	TriageMode string
	// FlagsEnabled is flags.enabled of the repo's config (D159); FlagCleanupDays
	// is how many days a flag stays at full before its cleanup issue opens (D154).
	FlagsEnabled    bool
	FlagCleanupDays int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// IssueType is what an issue is called: a bug, which runs its own workflow, or
// otherwise a label its tracker gave it (D214). Frankie orders issues by their
// parents, not by type: an epic, a story and a task behave alike, and only a
// bug differs. Issues from Jira and Linear are an issue or a bug.
type IssueType string

// Issue types.
const (
	IssueEpic  IssueType = "epic"
	IssueStory IssueType = "story"
	IssueTask  IssueType = "task"
	IssueBug   IssueType = "bug"
	// IssueGeneric is an issue its tracker gave no level (D214).
	IssueGeneric IssueType = "issue"
)

// Valid reports whether t is a known issue type.
func (t IssueType) Valid() bool {
	switch t {
	case IssueEpic, IssueStory, IssueTask, IssueBug, IssueGeneric:
		return true
	}
	return false
}

// IsLabel reports whether t is a level name a tracker gave the issue (epic,
// story or task), which the UI shows as a badge and nothing depends on (D214).
func (t IssueType) IsLabel() bool {
	return t == IssueEpic || t == IssueStory || t == IssueTask
}

// IssueStatus is the lifecycle state of an issue.
type IssueStatus string

// Issue statuses.
const (
	IssueDraft         IssueStatus = "draft"
	IssueRefining      IssueStatus = "refining"
	IssueReady         IssueStatus = "ready"
	IssueRunning       IssueStatus = "running"
	IssueAwaitingHuman IssueStatus = "awaiting_human"
	IssueQueued        IssueStatus = "queued"
	IssueMerged        IssueStatus = "merged"
	IssueDone          IssueStatus = "done"
	IssueReleased      IssueStatus = "released"
	IssueFailed        IssueStatus = "failed"
	IssueCanceled      IssueStatus = "canceled"
)

// Valid reports whether s is a known issue status.
func (s IssueStatus) Valid() bool {
	_, ok := issueTransitions[s]
	return ok
}

// issueTransitions is the issue state machine (docs/spec/02-domain-model.md, "Issue status").
// failed and canceled are reachable from every state before merged; failed -> ready re-arms
// an issue for a new Run. awaiting_human -> merged records a change request merged on the
// provider by a person (D61), until the merge queue (M6) merges them itself.
// refining -> draft is a rejected or failed refinement (D66). failed -> canceled
// is a person giving up on an issue (D70). running and awaiting_human -> ready
// is a person stopping the run (D226): the issue waits to be started again.
// running -> ready is also a run that delegated the issue to sub-issues (D274).
// running -> done is a run that ended with its report on the tracker issue
// and no change request (D271); done is terminal, like released.
// Completing a parent (draft or ready
// -> merged) is not in this table: only CheckComplete allows it, for parents.
var issueTransitions = map[IssueStatus][]IssueStatus{
	IssueDraft:         {IssueRefining, IssueReady, IssueFailed, IssueCanceled},
	IssueRefining:      {IssueReady, IssueDraft, IssueFailed, IssueCanceled},
	IssueReady:         {IssueRunning, IssueFailed, IssueCanceled},
	IssueRunning:       {IssueAwaitingHuman, IssueQueued, IssueDone, IssueReady, IssueFailed, IssueCanceled},
	IssueAwaitingHuman: {IssueRunning, IssueMerged, IssueReady, IssueFailed, IssueCanceled},
	IssueQueued:        {IssueRunning, IssueMerged, IssueFailed, IssueCanceled},
	IssueMerged:        {IssueReleased},
	IssueReleased:      {},
	IssueDone:          {},
	IssueFailed:        {IssueReady, IssueCanceled},
	IssueCanceled:      {},
}

// CanTransitionIssue reports whether an issue may move from one status to another.
func CanTransitionIssue(from, to IssueStatus) bool {
	for _, next := range issueTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// Issue is a spec: the unit of work for the build lifecycle.
type Issue struct {
	ID                 uuid.UUID
	ProjectID          uuid.UUID
	Number             int        // per project, from 1
	Key                string     // <project key prefix>-<number>, e.g. frk-42
	ParentID           *uuid.UUID // nil for a root issue; see ValidParent
	Type               IssueType
	Title              string
	Spec               string
	AcceptanceCriteria []string
	Status             IssueStatus
	Priority           int
	SourceRef          string // empty when the issue is native
	Labels             []string
	CreatedBy          string
	// StartRequestedAt is set once someone asked to start the issue or a parent
	// of it (D62); StartRequestedBy says who.
	StartRequestedAt *time.Time
	StartRequestedBy string
	// FileHints are paths the issue is expected to touch; ChangedPaths the files
	// its latest change touched (D63).
	FileHints    []string
	ChangedPaths []string
	// Spec approval (D64): who approved the spec and when; the last rejection's
	// feedback and when it was given (a rejection holds a draft).
	SpecApprovedAt *time.Time
	SpecApprovedBy string
	SpecRejectedAt *time.Time
	SpecFeedback   string
	// FlagName is the feature flag the change ships behind (D159); empty for a
	// bug and for an issue without one.
	FlagName string
	// RepositoryID is the repository the issue's change is made in (D189): the
	// one its text names with a `Repo: <owner/name>` line. Nil is the project's
	// primary, or every repository of the project (D175).
	RepositoryID *uuid.UUID
	// Planned says a planner's breakdown or split wrote the issue (D178, D273).
	Planned bool
	// Triage is which workflow the issue runs and why, once triage looked at
	// it (D220, D270); nil before, and always nil in a project without triage.
	Triage *TriageDecision
	// SpecProposal is the refiner's result waiting for approval while the issue
	// is refining (D66); approving applies it.
	SpecProposal *RefinedSpec
	// PlanProposal is the planner's breakdown of an epic while it waits for a
	// person, is being written to the git host, or was sent back (D178).
	PlanProposal *PlanProposal
	// Closing by a person (D70): when and by whom a parent was completed or an
	// issue canceled, and why it was canceled.
	ClosedAt    *time.Time
	ClosedBy    string
	CloseReason string
	// StoppedAt is set when a person stopped the issue's run (D226), StoppedBy
	// says who: the scheduler leaves it until someone starts it again.
	StoppedAt *time.Time
	StoppedBy string
	// SourceClosedAt is when the provider issue was closed to match (D71).
	SourceClosedAt *time.Time
	// SourceUpdatedAt is the provider issue's updated_at as of the last sync or
	// edit of a draft, the precondition of an in-page edit (D153); nil until synced.
	SourceUpdatedAt *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ChangeRequestStatus is a change request's state on its provider.
type ChangeRequestStatus string

// Change request statuses.
const (
	ChangeRequestOpen   ChangeRequestStatus = "open"
	ChangeRequestMerged ChangeRequestStatus = "merged"
	ChangeRequestClosed ChangeRequestStatus = "closed" // closed without merging
	// ChangeRequestReverted is a merged change request a revert change request
	// took back out, after a later member of its change set failed (D179).
	ChangeRequestReverted ChangeRequestStatus = "reverted"
)

// ChangeRequest is a provider-neutral pull/merge request for an issue's branch.
type ChangeRequest struct {
	ID          uuid.UUID
	IssueID     uuid.UUID
	RunID       uuid.UUID
	Repo        string
	Number      int
	ProviderRef string // e.g. the PR URL
	Branch      string
	HeadSHA     string
	Status      string
	// MergeSHA is the commit the merge made on the base branch, when the merge
	// queue made it; a merge made by a person on the provider records none.
	MergeSHA string
	// MergedAt is when the control plane recorded the merge (D110).
	MergedAt *time.Time
	// ChangeSetID is the change set the change request merges with, when its
	// run changed several repositories (D179); RevertOf is the change request
	// a revert change request takes back out.
	ChangeSetID *uuid.UUID
	RevertOf    *uuid.UUID
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SpecEditKind says whose text an in-page edit of a spec changed (D153).
type SpecEditKind string

// Spec edit kinds.
const (
	SpecEditSource   SpecEditKind = "source"   // a draft's text on the provider
	SpecEditProposal SpecEditKind = "proposal" // the refiner's proposal, before approval
	SpecEditCopy     SpecEditKind = "copy"     // Frankie's own copy
)

// SpecEdit is one in-page edit of an issue's spec, listed in its Activity.
type SpecEdit struct {
	ID        uuid.UUID
	IssueID   uuid.UUID
	Kind      SpecEditKind
	EditedBy  string
	Note      string
	CreatedAt time.Time
}
