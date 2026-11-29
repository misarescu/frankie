package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// PreviewStatusContext names the commit status Frankie sets on the head of a
// change request it checks in a preview (D151, D158), so branch protection
// can require it.
const PreviewStatusContext = "frankie/preview"

// ErrProviderUnsupported means the provider cannot do what was asked, e.g.
// Bitbucket has no commit status writes (D158).
var ErrProviderUnsupported = errors.New("not supported by the git provider")

// OpenChangeRequest is an open change request as a provider lists it, for the
// poller that finds those no run opened (D158).
type OpenChangeRequest struct {
	Number int
	URL    string
	Title  string
	// Branch is the source branch; BaseBranch the one it targets.
	Branch     string
	BaseBranch string
	HeadSHA    string
	// Fork: the source branch lives in another repository, which Frankie's
	// pods cannot clone and whose code is not Frankie's to run (D158).
	Fork  bool
	Draft bool
}

// PreviewCheckStatus is where a preview check of a change request's head
// stands (D151).
type PreviewCheckStatus string

// Preview check statuses. Waiting is a human gate's wait; Inconclusive means
// the check could not judge the head (no room, the preview never ran it, the
// CI did not finish); Canceled is a check a newer head superseded.
const (
	PreviewCheckRunning      PreviewCheckStatus = "running"
	PreviewCheckWaiting      PreviewCheckStatus = "waiting"
	PreviewCheckPassed       PreviewCheckStatus = "passed"
	PreviewCheckFailed       PreviewCheckStatus = "failed"
	PreviewCheckInconclusive PreviewCheckStatus = "inconclusive"
	PreviewCheckRejected     PreviewCheckStatus = "rejected"
	PreviewCheckCanceled     PreviewCheckStatus = "canceled"
)

// Valid reports whether s is a known status.
func (s PreviewCheckStatus) Valid() bool {
	switch s {
	case PreviewCheckRunning, PreviewCheckWaiting, PreviewCheckPassed, PreviewCheckFailed,
		PreviewCheckInconclusive, PreviewCheckRejected, PreviewCheckCanceled:
		return true
	}
	return false
}

// Active reports whether the check still runs or waits.
func (s PreviewCheckStatus) Active() bool {
	return s == PreviewCheckRunning || s == PreviewCheckWaiting
}

// PreviewCheck is one check of the head of a change request no run opened,
// in a preview of it (D151, D158). Its run is the one whose subject it is.
type PreviewCheck struct {
	ID                 uuid.UUID
	Repo               string
	Number             int
	ChangeRequestURL   string
	Title              string
	Branch             string
	BaseBranch         string
	HeadSHA            string
	Status             PreviewCheckStatus
	Summary            string
	PreviewURL         string
	TemporalWorkflowID string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	FinishedAt         *time.Time
}
