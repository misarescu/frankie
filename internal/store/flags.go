package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewFlag is the input for UpsertFlag: a flag a release introduces (D159).
type NewFlag struct {
	ProjectID uuid.UUID
	Key       domain.FlagKey
	// IssueID is the issue that named the flag.
	IssueID   uuid.UUID
	ReleaseID *uuid.UUID
	// Stage is the rollout stage as it stands now, kept with the flag.
	Stage json.RawMessage
}

// FlagRow is a flag with the issue that named it, for lists.
type FlagRow struct {
	domain.Flag
	IssueKey   string
	IssueTitle string
	// CleanupIssueKey is the key of the flag's cleanup issue once intake
	// synced it (D163), else "".
	CleanupIssueKey string
}

// UpsertFlag records a flag as off. A flag the project already has is
// returned as it is, so a release that introduces it again changes nothing.
func (s *Store) UpsertFlag(ctx context.Context, in NewFlag) (domain.Flag, error) {
	if _, err := domain.ParseFlagKey(string(in.Key)); err != nil {
		return domain.Flag{}, fmt.Errorf("store: upsert flag: %w", err)
	}
	if in.IssueID == uuid.Nil {
		return domain.Flag{}, errors.New("store: upsert flag: no issue")
	}
	var stage []byte
	if len(in.Stage) > 0 {
		stage = in.Stage
	}
	row, err := s.q.UpsertFlag(ctx, db.UpsertFlagParams{ID: domain.NewID(), ProjectID: in.ProjectID, Key: string(in.Key),
		IssueID: in.IssueID, ReleaseID: in.ReleaseID, Stage: stage})
	if err != nil {
		return domain.Flag{}, mapErr("upsert flag", err)
	}
	return flagFromRow(row), nil
}

// GetFlag returns a project's flag by key.
func (s *Store) GetFlag(ctx context.Context, projectID uuid.UUID, key domain.FlagKey) (domain.Flag, error) {
	row, err := s.q.GetFlag(ctx, db.GetFlagParams{ProjectID: projectID, Key: string(key)})
	if err != nil {
		return domain.Flag{}, mapErr("get flag", err)
	}
	return flagFromRow(row), nil
}

// ListProjectFlags lists a project's flags, newest first, with the issue that
// named each.
func (s *Store) ListProjectFlags(ctx context.Context, projectID uuid.UUID) ([]FlagRow, error) {
	rows, err := s.q.ListProjectFlags(ctx, projectID)
	if err != nil {
		return nil, mapErr("list project flags", err)
	}
	out := make([]FlagRow, len(rows))
	for i, r := range rows {
		out[i] = FlagRow{Flag: flagFromRow(r.Flag), IssueKey: r.IssueKey, IssueTitle: r.IssueTitle, CleanupIssueKey: r.CleanupIssueKey}
	}
	return out, nil
}

func flagFromRow(r db.Flag) domain.Flag {
	return domain.Flag{ID: r.ID, ProjectID: r.ProjectID, Key: domain.FlagKey(r.Key), IssueID: r.IssueID, ReleaseID: r.ReleaseID,
		State: domain.RolloutState(r.State), Percentage: int(r.Percentage), AtFullSince: r.AtFullSince, HeldReason: r.HeldReason,
		CleanupIssueID: r.CleanupIssueID, CleanupIssueRef: r.CleanupIssueRef, Stage: json.RawMessage(r.Stage), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}
