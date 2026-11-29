package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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

// GetFlagByID returns a flag by its ID.
func (s *Store) GetFlagByID(ctx context.Context, id uuid.UUID) (domain.Flag, error) {
	row, err := s.q.GetFlagByID(ctx, id)
	if err != nil {
		return domain.Flag{}, mapErr("get flag", err)
	}
	return flagFromRow(row), nil
}

// SetFlagState records where a rollout step moved the flag (D161): its state
// and, in the percentage state, its percentage. It clears what held the
// rollout, and stamps AtFullSince once when the flag reaches full, which
// starts its cleanup clock (D154); a flag below full has none. Setting the
// state it has changes nothing, so a retry is harmless.
func (s *Store) SetFlagState(ctx context.Context, id uuid.UUID, state domain.RolloutState, percentage int) (domain.Flag, error) {
	switch {
	case !state.Valid():
		return domain.Flag{}, fmt.Errorf("store: set flag state: %q is not a rollout state", state)
	case (state == domain.RolloutPercentage) != (percentage > 0) || percentage < 0 || percentage > 99:
		return domain.Flag{}, fmt.Errorf("store: set flag state: %d%% does not go with %s", percentage, state)
	}
	row, err := s.q.SetFlagState(ctx, db.SetFlagStateParams{ID: id, State: string(state), Percentage: int32(percentage)})
	if err != nil {
		return domain.Flag{}, mapErr("set flag state", err)
	}
	return flagFromRow(row), nil
}

// HoldFlag records why a flag's rollout waits (D161); its state stays.
func (s *Store) HoldFlag(ctx context.Context, id uuid.UUID, reason string) (domain.Flag, error) {
	if strings.TrimSpace(reason) == "" {
		return domain.Flag{}, errors.New("store: hold flag: no reason")
	}
	row, err := s.q.HoldFlag(ctx, db.HoldFlagParams{ID: id, HeldReason: reason})
	if err != nil {
		return domain.Flag{}, mapErr("hold flag", err)
	}
	return flagFromRow(row), nil
}

// ListFlagRuns returns the flag's rollout runs, newest first.
func (s *Store) ListFlagRuns(ctx context.Context, id uuid.UUID) ([]domain.Run, error) {
	rows, err := s.q.ListFlagRuns(ctx, &id)
	if err != nil {
		return nil, mapErr("list flag runs", err)
	}
	out := make([]domain.Run, 0, len(rows))
	for _, r := range rows {
		run, err := runFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, nil
}

// FlagsRolling returns the IDs of the project's flags whose rollout runs: a run
// of the flag has not ended (D161).
func (s *Store) FlagsRolling(ctx context.Context, projectID uuid.UUID) (map[uuid.UUID]bool, error) {
	ids, err := s.q.ListFlagsWithActiveRun(ctx, projectID)
	if err != nil {
		return nil, mapErr("list flags with an active run", err)
	}
	out := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// FlagGate is the human gate a flag's rollout waits at.
type FlagGate struct {
	FlagKey   domain.FlagKey
	StepRunID uuid.UUID
	RunID     uuid.UUID
	// Step is the rollout step the gate asks about, e.g. percentage-25.
	Step      string
	Reason    string
	ExpiresAt time.Time
}

// ListPendingFlagGates lists the gates of a project's flags that wait for a
// decision (D161), by flag key.
func (s *Store) ListPendingFlagGates(ctx context.Context, projectID uuid.UUID) ([]FlagGate, error) {
	rows, err := s.q.ListPendingFlagGates(ctx, projectID)
	if err != nil {
		return nil, mapErr("list pending flag gates", err)
	}
	out := make([]FlagGate, len(rows))
	for i, r := range rows {
		out[i] = FlagGate{FlagKey: domain.FlagKey(r.FlagKey), StepRunID: r.StepRunID, RunID: r.RunID, Step: r.StepID, Reason: r.Reason, ExpiresAt: r.ExpiresAt}
	}
	return out, nil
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
