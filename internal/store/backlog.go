package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// The backlog's actions on drafts (D227). Each takes drafts only and changes
// all of them or none.

// MarkDraftsReady approves each draft's spec as written and makes it ready,
// as approving a spec from the inbox does (D64).
func (s *Store) MarkDraftsReady(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error) {
	if strings.TrimSpace(by) == "" {
		return nil, errors.New("store: mark ready: empty person")
	}
	var out []domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		drafts, err := draftsTx(ctx, q, ids)
		if err != nil {
			return err
		}
		for _, d := range drafts {
			is, err := approveSpecTx(ctx, q, d.ID, by)
			if err != nil {
				return err
			}
			out = append(out, is)
		}
		return nil
	})
	return out, err
}

// ArchiveDrafts cancels each draft, and what is under it, with
// domain.ArchiveReason; the provider issue closes to match (D71).
func (s *Store) ArchiveDrafts(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error) {
	if by == "" {
		return nil, errors.New("store: archive: empty person")
	}
	var out []domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		drafts, err := draftsTx(ctx, q, ids)
		if err != nil {
			return err
		}
		for _, d := range drafts {
			closed, err := s.cancelIssueTx(ctx, q, d.ID, by, domain.ArchiveReason)
			if err != nil {
				return err
			}
			out = append(out, closed...)
		}
		return nil
	})
	return out, err
}

// MergeDuplicates keeps the oldest of the drafts and cancels the others as its
// duplicates (domain.Duplicates); the caller tells the kept issue at its
// provider (domain.DuplicatesComment).
func (s *Store) MergeDuplicates(ctx context.Context, ids []uuid.UUID, by string) (kept domain.Issue, dups []domain.Issue, err error) {
	if by == "" {
		return domain.Issue{}, nil, errors.New("store: merge duplicates: empty person")
	}
	err = s.inTx(ctx, func(q *db.Queries) error {
		drafts, err := draftsTx(ctx, q, ids)
		if err != nil {
			return err
		}
		if kept, dups, err = domain.Duplicates(drafts); err != nil {
			return err
		}
		for _, d := range dups {
			if _, err := s.cancelIssueTx(ctx, q, d.ID, by, domain.DuplicateReason(kept)); err != nil {
				return err
			}
		}
		return nil
	})
	return kept, dups, err
}

// draftsTx reads the issues and refuses any that is not a draft.
func draftsTx(ctx context.Context, q *db.Queries, ids []uuid.UUID) ([]domain.Issue, error) {
	out := make([]domain.Issue, 0, len(ids))
	for _, id := range ids {
		row, err := q.GetIssue(ctx, id)
		if err != nil {
			return nil, mapErr("get issue", err)
		}
		is := issueFromRow(row)
		if err := domain.CheckDraft(is); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		out = append(out, is)
	}
	return out, nil
}
