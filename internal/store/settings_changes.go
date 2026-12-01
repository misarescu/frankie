package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// maxSettingsChangesListed bounds the deployment-wide changes the Connections
// page lists.
const maxSettingsChangesListed = 20

// SettingsChange is one deployment-wide admin change to a git connection or
// repository (D181), with the signed-in person who made it.
type SettingsChange struct {
	ID        uuid.UUID
	Kind      string
	Subject   string
	Actor     string
	Detail    map[string]any
	CreatedAt time.Time
}

// RecordSettingsChange records an admin change. detail holds what a reader
// needs after the subject is gone (project key, issue count, ...).
func (s *Store) RecordSettingsChange(ctx context.Context, kind, subject, actor string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("store: record settings change: %w", err)
	}
	_, err = s.q.CreateSettingsChange(ctx, db.CreateSettingsChangeParams{ID: domain.NewID(), Kind: kind, Subject: subject, Actor: actor, Detail: raw})
	return mapErr("record settings change", err)
}

// ListSettingsChanges lists the latest admin changes, newest first.
func (s *Store) ListSettingsChanges(ctx context.Context) ([]SettingsChange, error) {
	rows, err := s.q.ListSettingsChanges(ctx, maxSettingsChangesListed)
	if err != nil {
		return nil, mapErr("list settings changes", err)
	}
	out := make([]SettingsChange, len(rows))
	for i, r := range rows {
		detail := map[string]any{}
		if len(r.Detail) > 0 {
			if err := json.Unmarshal(r.Detail, &detail); err != nil {
				return nil, fmt.Errorf("store: decode settings change %s: %w", r.ID, err)
			}
		}
		out[i] = SettingsChange{ID: r.ID, Kind: r.Kind, Subject: r.Subject, Actor: r.Actor, Detail: detail, CreatedAt: r.CreatedAt}
	}
	return out, nil
}
