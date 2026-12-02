package domain

import (
	"time"

	"github.com/google/uuid"
)

// ChangeSetStatus is where a change set is on its way to merging as one (D179).
type ChangeSetStatus string

// Change set statuses.
const (
	ChangeSetPending  ChangeSetStatus = "pending"  // submitted, waiting for the project's coordinator to admit it
	ChangeSetAdmitted ChangeSetStatus = "admitted" // its members are in their repositories' queues
	ChangeSetReady    ChangeSetStatus = "ready"    // every member is green and holds its queue's head
	ChangeSetMerging  ChangeSetStatus = "merging"  // members merge back to back, in the declared order
	ChangeSetMerged   ChangeSetStatus = "merged"   // every member merged
	ChangeSetReleased ChangeSetStatus = "released" // a member failed before any merged: back to the coder
	ChangeSetReverted ChangeSetStatus = "reverted" // a merge failed after earlier ones merged; each was reverted
	ChangeSetBroken   ChangeSetStatus = "broken"   // a revert failed too: a person acts
)

// Ended reports whether the change set has reached its end.
func (s ChangeSetStatus) Ended() bool {
	switch s {
	case ChangeSetMerged, ChangeSetReleased, ChangeSetReverted, ChangeSetBroken:
		return true
	}
	return false
}

// ChangeSet is the change requests of one run in several repositories, which
// merge as one (D165, D179).
type ChangeSet struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	IssueID   uuid.UUID
	RunID     uuid.UUID
	// StoryID is the story whose sub-issues' change requests the set holds, for a
	// set across issues (D199); IssueID and RunID are then the first member's.
	StoryID *uuid.UUID
	Status  ChangeSetStatus
	// Reason is why the set was released, reverted or broken.
	Reason    string
	CreatedAt time.Time
	UpdatedAt time.Time
}
