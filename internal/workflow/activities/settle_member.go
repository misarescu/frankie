package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// SettleRequest asks the provider what became of a member's change request when
// the queue's word about it is missing or not to be believed (D179).
type SettleRequest struct {
	// Issue is the issue as the member's repository alone sees it.
	Issue           IssueRunInput
	ChangeRequestID string
	Number          int
	// HeadSHA is the commit the member's checks passed on.
	HeadSHA string
	Method  domain.MergeMethod
	Title   string
}

// SettleResult is whether the change request is on the base branch.
type SettleResult struct {
	Merged bool
	// MergeSHA is the commit the merge made, when the provider still says; a
	// revert needs it.
	MergeSHA string `json:",omitempty"`
	// Reason says why a merged change request has no known merge commit.
	Reason string `json:",omitempty"`
}

// SettleMember reads a member's change request from the provider and records a
// merge the queue did not report: a merge whose Activity exhausted its retries
// after the provider had merged, one that outlived the coordinator's wait, or one
// a person made by hand while the set waited. The coordinator then counts the
// member as merged and reverts it with the others when the set fails, instead of
// leaving a change on a base branch that nothing accounts for. The merge commit
// is read as the queue's own retry reads it: asking to merge a change request
// that is merged returns its merge commit (D87). Idempotent.
func (a *Activities) SettleMember(ctx context.Context, req SettleRequest) (SettleResult, error) {
	crID, err := uuid.Parse(req.ChangeRequestID)
	if err != nil {
		return SettleResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	status, err := a.GitHub.ChangeRequestStatus(ctx, req.Issue.Repo, req.Number)
	if err != nil {
		return SettleResult{}, err
	}
	if status != domain.ChangeRequestMerged {
		return SettleResult{}, nil
	}
	res := SettleResult{Merged: true}
	sha, err := a.GitHub.MergeChangeRequest(ctx, req.Issue.Repo, req.Number, domain.MergeRequest{HeadSHA: req.HeadSHA, Method: req.Method, Title: req.Title})
	switch {
	case err == nil:
		res.MergeSHA = sha
	case errors.Is(err, domain.ErrHeadMoved) || errors.Is(err, domain.ErrNotMergeable):
		res.Reason = fmt.Sprintf("the merge commit could not be read back: %s", err)
	default:
		return SettleResult{}, err
	}
	if _, err := a.Store.RecordChangeRequestMerged(ctx, crID, res.MergeSHA); err != nil {
		return SettleResult{}, err
	}
	return res, nil
}
