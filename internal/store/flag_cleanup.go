package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// ListFlagsDueCleanup lists a project's flags that have been at full for the
// project's cleanup days at now and have no cleanup issue, opened or recorded
// (D154, D163), oldest first.
func (s *Store) ListFlagsDueCleanup(ctx context.Context, projectID uuid.UUID, now time.Time) ([]domain.Flag, error) {
	rows, err := s.q.ListFlagsDueCleanup(ctx, db.ListFlagsDueCleanupParams{ProjectID: projectID, Now: now})
	if err != nil {
		return nil, mapErr("list flags due cleanup", err)
	}
	return flagsFromRows(rows), nil
}

// ListFlagsAwaitingCleanupIssue lists a project's flags whose cleanup issue is
// opened on the provider but not yet synced into an issue of the factory.
func (s *Store) ListFlagsAwaitingCleanupIssue(ctx context.Context, projectID uuid.UUID) ([]domain.Flag, error) {
	rows, err := s.q.ListFlagsAwaitingCleanupIssue(ctx, projectID)
	if err != nil {
		return nil, mapErr("list flags awaiting cleanup issue", err)
	}
	return flagsFromRows(rows), nil
}

// SetFlagCleanupRef records the provider's reference to the issue opened to
// remove a flag (D163). The first reference recorded stays, so recording one
// again changes nothing: the flag is returned as it is. ErrNotFound for no such flag.
func (s *Store) SetFlagCleanupRef(ctx context.Context, id uuid.UUID, ref string) (domain.Flag, error) {
	if strings.TrimSpace(ref) == "" {
		return domain.Flag{}, errors.New("store: a cleanup issue needs a reference")
	}
	row, err := s.q.SetFlagCleanupRef(ctx, db.SetFlagCleanupRefParams{ID: id, Ref: ref})
	if err != nil {
		return domain.Flag{}, mapErr("set flag cleanup ref", err)
	}
	return flagFromRow(row), nil
}

// SetFlagCleanupIssue links a flag to the factory's issue that intake synced
// from its cleanup issue (D163). The first one linked stays.
func (s *Store) SetFlagCleanupIssue(ctx context.Context, id, issueID uuid.UUID) (domain.Flag, error) {
	row, err := s.q.SetFlagCleanupIssue(ctx, db.SetFlagCleanupIssueParams{ID: id, IssueID: &issueID})
	if err != nil {
		return domain.Flag{}, mapErr("set flag cleanup issue", err)
	}
	return flagFromRow(row), nil
}

func flagsFromRows(rows []db.Flag) []domain.Flag {
	out := make([]domain.Flag, len(rows))
	for i, r := range rows {
		out[i] = flagFromRow(r)
	}
	return out
}
