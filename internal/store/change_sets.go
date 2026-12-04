package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewChangeSet is the input for UpsertChangeSet. The ID is the caller's, so a
// retried Activity records the same set (D179).
type NewChangeSet struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	IssueID   uuid.UUID
	RunID     uuid.UUID
	// StoryID is set for a set across the sub-issues of a story (D199).
	StoryID *uuid.UUID
}

func changeSetFromRow(r db.ChangeSet) domain.ChangeSet {
	return domain.ChangeSet{ID: r.ID, ProjectID: r.ProjectID, IssueID: r.IssueID, RunID: r.RunID, StoryID: r.StoryID,
		Status: domain.ChangeSetStatus(r.Status), Reason: deref(r.Reason), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// UpsertChangeSet records a change set as pending; recording it again keeps its status.
func (s *Store) UpsertChangeSet(ctx context.Context, in NewChangeSet) (domain.ChangeSet, error) {
	row, err := s.q.InsertChangeSet(ctx, db.InsertChangeSetParams{ID: in.ID, ProjectID: in.ProjectID, IssueID: in.IssueID, RunID: in.RunID, StoryID: in.StoryID})
	if err != nil {
		return domain.ChangeSet{}, mapErr("insert change set", err)
	}
	return changeSetFromRow(row), nil
}

// GetChangeSet returns a change set.
func (s *Store) GetChangeSet(ctx context.Context, id uuid.UUID) (domain.ChangeSet, error) {
	row, err := s.q.GetChangeSet(ctx, id)
	if err != nil {
		return domain.ChangeSet{}, mapErr("get change set", err)
	}
	return changeSetFromRow(row), nil
}

// TransitionChangeSet moves a change set to status with the reason, unless it
// ended: an ended set keeps its status, which is returned, so a retried
// Activity is a no-op.
func (s *Store) TransitionChangeSet(ctx context.Context, id uuid.UUID, status domain.ChangeSetStatus, reason string) (domain.ChangeSet, error) {
	row, err := s.q.TransitionChangeSet(ctx, db.TransitionChangeSetParams{ID: id, Status: string(status), Reason: nonEmpty(reason)})
	if errors.Is(mapErr("", err), ErrNotFound) {
		return s.GetChangeSet(ctx, id)
	}
	if err != nil {
		return domain.ChangeSet{}, mapErr("transition change set", err)
	}
	return changeSetFromRow(row), nil
}

// ListChangeSetChangeRequests returns the change requests of a set, oldest first.
func (s *Store) ListChangeSetChangeRequests(ctx context.Context, setID uuid.UUID) ([]domain.ChangeRequest, error) {
	rows, err := s.q.ListChangeSetChangeRequests(ctx, &setID)
	if err != nil {
		return nil, mapErr("list change set change requests", err)
	}
	out := make([]domain.ChangeRequest, len(rows))
	for i, r := range rows {
		out[i] = changeRequestFromRow(r)
	}
	return out, nil
}

// SetChangeRequestChangeSet makes a change request a member of a change set.
func (s *Store) SetChangeRequestChangeSet(ctx context.Context, id, setID uuid.UUID) error {
	_, err := s.q.SetChangeRequestChangeSet(ctx, db.SetChangeRequestChangeSetParams{ID: id, ChangeSetID: &setID})
	return mapErr("set change request change set", err)
}

// MergeChangeSetIssues moves the issues of a merged change set across issues
// from queued to merged (D199): a member's own merge left its issue queued,
// since the set could still fail and be reverted. An issue already merged, or
// that moved on, is left as it is, so a retry is a no-op. It returns the issues
// it moved.
func (s *Store) MergeChangeSetIssues(ctx context.Context, setID uuid.UUID) ([]uuid.UUID, error) {
	var moved []uuid.UUID
	err := s.inTx(ctx, func(q *db.Queries) error {
		ids, err := q.ListChangeSetMergedIssues(ctx, &setID)
		if err != nil {
			return mapErr("list change set issues", err)
		}
		for _, id := range ids {
			_, err := q.TransitionIssue(ctx, db.TransitionIssueParams{ID: id, FromStatus: string(domain.IssueQueued), ToStatus: string(domain.IssueMerged)})
			if errors.Is(mapErr("", err), ErrNotFound) {
				continue
			}
			if err != nil {
				return mapErr("transition issue", err)
			}
			if err := appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: id,
				From: string(domain.IssueQueued), To: string(domain.IssueMerged)}); err != nil {
				return err
			}
			moved = append(moved, id)
		}
		return nil
	})
	return moved, err
}

// NewRevertChangeRequest is the input for UpsertRevertChangeRequest.
type NewRevertChangeRequest struct {
	NewChangeRequest
	// ChangeSetID is the set the reverted change request merged with, or
	// uuid.Nil for a revert a person asked for (D228).
	ChangeSetID uuid.UUID
	// RevertOf is the merged change request the new one takes back out.
	RevertOf uuid.UUID
}

// UpsertRevertChangeRequest records the change request that reverts a merged
// one of a change set (D179), or one a person reverts (D228). Recording the
// same (repo, number) again updates its head.
func (s *Store) UpsertRevertChangeRequest(ctx context.Context, in NewRevertChangeRequest) (domain.ChangeRequest, error) {
	if in.Repo == "" || in.Number < 1 || in.ProviderRef == "" || in.Branch == "" || in.HeadSHA == "" {
		return domain.ChangeRequest{}, errors.New("store: revert change request needs repo, number, provider ref, branch and head")
	}
	row, err := s.q.UpsertRevertChangeRequest(ctx, db.UpsertRevertChangeRequestParams{
		ID: domain.NewID(), IssueID: in.IssueID, RunID: in.RunID, Repo: in.Repo, Number: int32(in.Number),
		ProviderRef: in.ProviderRef, Branch: in.Branch, HeadSha: in.HeadSHA, ChangeSetID: optionalID(in.ChangeSetID), RevertOf: &in.RevertOf,
	})
	if err != nil {
		return domain.ChangeRequest{}, mapErr("upsert revert change request", err)
	}
	return changeRequestFromRow(row), nil
}

// RecordChangeRequestReverted marks a merged change request reverted, with a
// state_change event on its run. Recording it again is a no-op.
func (s *Store) RecordChangeRequestReverted(ctx context.Context, id uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		cr, err := q.MarkChangeRequestReverted(ctx, id)
		if err = mapErr("mark change request reverted", err); errors.Is(err, ErrNotFound) {
			cur, err := q.GetChangeRequest(ctx, id)
			if err != nil {
				return mapErr("get change request", err)
			}
			if cur.Status == string(domain.ChangeRequestReverted) {
				return nil
			}
			return fmt.Errorf("store: change request %s: %w: expected merged, found %s", id, ErrConflict, cur.Status)
		}
		if err != nil {
			return err
		}
		return appendStateChange(ctx, q, &cr.RunID, nil, domain.StateChange{Entity: "change_request", ID: id,
			From: string(domain.ChangeRequestMerged), To: string(domain.ChangeRequestReverted)})
	})
}

// GetChangeRequest returns a change request.
func (s *Store) GetChangeRequest(ctx context.Context, id uuid.UUID) (domain.ChangeRequest, error) {
	row, err := s.q.GetChangeRequest(ctx, id)
	if err != nil {
		return domain.ChangeRequest{}, mapErr("get change request", err)
	}
	return changeRequestFromRow(row), nil
}
