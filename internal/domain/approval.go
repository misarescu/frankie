package domain

import (
	"time"

	"github.com/google/uuid"
)

// ApprovalStatus is where a human gate's decision stands.
type ApprovalStatus string

// Approval statuses.
const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalTimedOut ApprovalStatus = "timed_out"
	// ApprovalChangesRequested sends the change back to the coder (D92).
	ApprovalChangesRequested ApprovalStatus = "changes_requested"
)

// Valid reports whether s is a known approval status.
func (s ApprovalStatus) Valid() bool {
	switch s {
	case ApprovalPending, ApprovalApproved, ApprovalRejected, ApprovalTimedOut, ApprovalChangesRequested:
		return true
	}
	return false
}

// Approval is the decision a human gate waits for (docs/spec/03): why it is
// asked, what to look at, and, once made, who decided and why.
type Approval struct {
	ID               uuid.UUID
	StepRunID        uuid.UUID
	RunID            uuid.UUID
	Reason           string
	CommitSHA        string
	ChangeRequestURL string
	Status           ApprovalStatus
	DecidedBy        string
	Comment          string
	ExpiresAt        time.Time
	DecidedAt        *time.Time
	CreatedAt        time.Time
	// CanRequestChanges: a person may send the change back to the coder
	// instead of approving or rejecting it (D92).
	CanRequestChanges bool
	// Advice is what the release agent proposed for the gate (M17, D211); nil
	// when it proposed nothing. It never decides: a person does.
	Advice *Advice
}

// Advice decisions: what the release agent proposes a person does at a gate.
const (
	AdviceAdvance = "advance"
	AdviceHold    = "hold"
)

// Advice is the release agent's proposal for a human gate (M17, D211), kept
// with the approval it is about. A later proposal replaces the earlier one.
type Advice struct {
	// By names the agent that proposed it, e.g. agent:release-agent.
	By       string    `json:"by"`
	Decision string    `json:"decision"` // AdviceAdvance or AdviceHold
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
}

// ValidAdviceDecision reports whether s is a decision an agent may propose.
func ValidAdviceDecision(s string) bool { return s == AdviceAdvance || s == AdviceHold }
