package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewChangeRequest is the input for UpsertChangeRequest.
type NewChangeRequest struct {
	IssueID     uuid.UUID
	RunID       uuid.UUID
	Repo        string
	Number      int
	ProviderRef string
	Branch      string
	HeadSHA     string
}

// UpsertChangeRequest records a change request; recording the same (repo, number)
// again updates its head and run, so retried Activities stay idempotent.
func (s *Store) UpsertChangeRequest(ctx context.Context, in NewChangeRequest) (domain.ChangeRequest, error) {
	if in.Repo == "" || in.Number < 1 || in.ProviderRef == "" || in.Branch == "" || in.HeadSHA == "" {
		return domain.ChangeRequest{}, errors.New("store: change request needs repo, number, provider ref, branch and head")
	}
	row, err := s.q.UpsertChangeRequest(ctx, db.UpsertChangeRequestParams{
		ID: domain.NewID(), IssueID: in.IssueID, RunID: in.RunID, Repo: in.Repo,
		Number: int32(in.Number), ProviderRef: in.ProviderRef, Branch: in.Branch, HeadSha: in.HeadSHA,
	})
	if err != nil {
		return domain.ChangeRequest{}, mapErr("upsert change request", err)
	}
	return changeRequestFromRow(row), nil
}

// ListChangeRequestsForIssue returns an issue's change requests, oldest first.
func (s *Store) ListChangeRequestsForIssue(ctx context.Context, issueID uuid.UUID) ([]domain.ChangeRequest, error) {
	rows, err := s.q.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return nil, mapErr("list change requests", err)
	}
	out := make([]domain.ChangeRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, changeRequestFromRow(r))
	}
	return out, nil
}

func changeRequestFromRow(r db.ChangeRequest) domain.ChangeRequest {
	return domain.ChangeRequest{
		ID: r.ID, IssueID: r.IssueID, RunID: r.RunID, Repo: r.Repo, Number: int(r.Number),
		ProviderRef: r.ProviderRef, Branch: r.Branch, HeadSHA: r.HeadSha, Status: r.Status,
		MergeSHA: deref(r.MergeSha), MergedAt: r.MergedAt, ChangeSetID: r.ChangeSetID, RevertOf: r.RevertOf,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// ListChangeRequestsAwaitingMerge returns the open change requests of issues in
// awaiting_human, oldest first: the ones a person may merge on the provider (D61).
func (s *Store) ListChangeRequestsAwaitingMerge(ctx context.Context) ([]domain.ChangeRequest, error) {
	rows, err := s.q.ListChangeRequestsAwaitingMerge(ctx)
	if err != nil {
		return nil, mapErr("list change requests awaiting merge", err)
	}
	out := make([]domain.ChangeRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, changeRequestFromRow(r))
	}
	return out, nil
}

// RecordChangeRequestMerged marks an open change request merged and moves its issue
// from awaiting_human (D61) or queued (the merge queue's merge, D121) to merged in
// one transaction, each with a state_change event, so the release the merge asks
// for contains the issue. An issue in any other status keeps it: the change
// request is still recorded as merged. mergeSHA is the commit the merge made, or empty when unknown (a merge
// made by a person); with the time of the merge, it decides which releases contain
// the issue (D110). Recording a merge again is a no-op.
func (s *Store) RecordChangeRequestMerged(ctx context.Context, id uuid.UUID, mergeSHA string) (domain.Issue, error) {
	var issueID uuid.UUID
	err := s.inTx(ctx, func(q *db.Queries) error {
		cr, changed, err := finishChangeRequest(ctx, q, id, domain.ChangeRequestMerged, mergeSHA)
		if err != nil {
			return err
		}
		issueID = cr.IssueID
		if !changed || cr.RevertOf != nil {
			// A revert change request takes a merge back out: the issue is not merged by it (D179).
			return nil
		}
		// An issue across several repositories is merged with its last
		// change request (M15, D175).
		others, err := q.CountRepositoriesLeftToMerge(ctx, db.CountRepositoriesLeftToMergeParams{RunID: cr.RunID, ID: cr.ID})
		if err != nil {
			return mapErr("count repositories left to merge", err)
		}
		if others > 0 {
			return nil
		}
		if cr.ChangeSetID != nil {
			// A member of a change set across issues is merged with the set: the
			// others may still fail, and its merge is then reverted (D199).
			open, err := q.IsJointChangeSetOpen(ctx, *cr.ChangeSetID)
			if err != nil {
				return mapErr("check change set", err)
			}
			if open {
				return nil
			}
		}
		for _, from := range []domain.IssueStatus{domain.IssueAwaitingHuman, domain.IssueQueued} {
			_, err = q.TransitionIssue(ctx, db.TransitionIssueParams{ID: cr.IssueID,
				FromStatus: string(from), ToStatus: string(domain.IssueMerged)})
			if errors.Is(mapErr("", err), ErrNotFound) {
				continue
			}
			if err != nil {
				return mapErr("transition issue", err)
			}
			return appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: cr.IssueID,
				From: string(from), To: string(domain.IssueMerged)})
		}
		return nil // the issue moved on (e.g. a new run); only the change request is merged
	})
	if err != nil {
		return domain.Issue{}, err
	}
	return s.GetIssue(ctx, issueID)
}

// RecordChangeRequestClosed marks an open change request closed without a merge.
// Its issue keeps its status: what a rejected change request means for the issue is
// open question 11. Recording it again is a no-op.
func (s *Store) RecordChangeRequestClosed(ctx context.Context, id uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		_, _, err := finishChangeRequest(ctx, q, id, domain.ChangeRequestClosed, "")
		return err
	})
}

// finishChangeRequest moves a change request from open to status with a
// state_change event on its run. changed is false when it already had status.
// mergeSHA is recorded only on a merge.
func finishChangeRequest(ctx context.Context, q *db.Queries, id uuid.UUID, status domain.ChangeRequestStatus, mergeSHA string) (cr db.ChangeRequest, changed bool, err error) {
	cr, err = q.FinishChangeRequest(ctx, db.FinishChangeRequestParams{ID: id, Status: string(status), MergeSha: nonEmpty(mergeSHA)})
	if err = mapErr("finish change request", err); errors.Is(err, ErrNotFound) {
		cur, err := q.GetChangeRequest(ctx, id)
		if err != nil {
			return cur, false, mapErr("get change request", err)
		}
		if cur.Status == string(status) {
			return cur, false, nil
		}
		return cur, false, fmt.Errorf("store: change request %s: %w: expected open, found %s", id, ErrConflict, cur.Status)
	}
	if err != nil {
		return cr, false, err
	}
	return cr, true, appendStateChange(ctx, q, &cr.RunID, nil, domain.StateChange{Entity: "change_request", ID: id,
		From: string(domain.ChangeRequestOpen), To: string(status)})
}

// MergedChangeRequest is a change request an issue's run merged, with its
// issue, and whether a person's revert of it is in flight (D228).
type MergedChangeRequest struct {
	domain.ChangeRequest
	IssueKey    string
	IssueTitle  string
	IssueStatus domain.IssueStatus
	Reverting   bool
}

// ListRecentMergedChangeRequests lists up to limit of a project's change
// requests that merged, or were reverted since, newest first (D228). Reverts
// are not listed.
func (s *Store) ListRecentMergedChangeRequests(ctx context.Context, projectID uuid.UUID, limit int) ([]MergedChangeRequest, error) {
	rows, err := s.q.ListRecentMergedChangeRequests(ctx, db.ListRecentMergedChangeRequestsParams{ProjectID: projectID, MaxRows: int32(limit)})
	if err != nil {
		return nil, mapErr("list recent merged change requests", err)
	}
	out := make([]MergedChangeRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, MergedChangeRequest{ChangeRequest: changeRequestFromRow(r.ChangeRequest), IssueKey: r.IssueKey, IssueTitle: r.IssueTitle,
			IssueStatus: domain.IssueStatus(r.IssueStatus), Reverting: r.Reverting})
	}
	return out, nil
}

// ChangeRequestRef returns a change request's address on its provider, ErrNotFound
// when no run recorded it (M20.1, D264).
func (s *Store) ChangeRequestRef(ctx context.Context, repo string, number int) (string, error) {
	ref, err := s.q.GetChangeRequestRef(ctx, db.GetChangeRequestRefParams{Repo: repo, Number: int32(number)})
	if err != nil {
		return "", mapErr("get change request ref", err)
	}
	return ref, nil
}
