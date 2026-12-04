package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// Tracker webhooks (M19, D238): the receiver, the registrar and intake read
// and write a tracker connection's webhook state here; git connections' is in
// webhooks.go.

// TrackerWebhookSecret is what the receiver needs to check a delivery for a
// tracker connection.
type TrackerWebhookSecret struct {
	// Kind is the tracker kind ("jira", "linear") and AuthType "token" or "oauth".
	Kind     string
	AuthType string
	// Encrypted is empty when the connection has no webhook secret of its own.
	Encrypted []byte
}

// GetTrackerWebhookSecret returns a tracker connection's kind, auth type and
// encrypted webhook secret; ErrNotFound for an unknown connection.
func (s *Store) GetTrackerWebhookSecret(ctx context.Context, id uuid.UUID) (TrackerWebhookSecret, error) {
	row, err := s.q.GetTrackerConnectionWebhookSecret(ctx, id)
	if err != nil {
		return TrackerWebhookSecret{}, mapErr("get tracker webhook secret", err)
	}
	return TrackerWebhookSecret{Kind: row.Kind, AuthType: row.AuthType, Encrypted: row.WebhookSecretCiphertext}, nil
}

// SetTrackerWebhookSecret stores a tracker connection's encrypted webhook
// secret. It leaves updated_at alone, as the git connections' does.
func (s *Store) SetTrackerWebhookSecret(ctx context.Context, id uuid.UUID, encrypted []byte) error {
	n, err := s.q.SetTrackerConnectionWebhookSecret(ctx, db.SetTrackerConnectionWebhookSecretParams{ID: id, WebhookSecretCiphertext: encrypted})
	if err != nil {
		return mapErr("set tracker webhook secret", err)
	}
	if n == 0 {
		return fmt.Errorf("store: set tracker webhook secret: %w", ErrNotFound)
	}
	return nil
}

// SetTrackerWebhookResult records what the last registration did: when the
// webhooks expire (nil when they do not) and the error, empty on success.
func (s *Store) SetTrackerWebhookResult(ctx context.Context, id uuid.UUID, expires *time.Time, message string) error {
	n, err := s.q.SetTrackerConnectionWebhookResult(ctx, db.SetTrackerConnectionWebhookResultParams{ID: id, WebhookExpiresAt: expires, WebhookError: message})
	if err != nil {
		return mapErr("set tracker webhook result", err)
	}
	if n == 0 {
		return fmt.Errorf("store: set tracker webhook result: %w", ErrNotFound)
	}
	return nil
}

// ListTrackerConnectionScopes lists the scopes (Jira project or Linear team
// keys) the projects that use a connection take issues from, once each.
func (s *Store) ListTrackerConnectionScopes(ctx context.Context, id uuid.UUID) ([]string, error) {
	rows, err := s.q.ListTrackerConnectionScopes(ctx, &id)
	if err != nil {
		return nil, mapErr("list tracker connection scopes", err)
	}
	return rows, nil
}

// TrackerWebhookDelivery is one accepted delivery of a tracker connection: its
// ID, for the replay guard, and the scopes whose issues it reports changed.
type TrackerWebhookDelivery struct {
	ConnectionID uuid.UUID
	// Kind is the tracker kind; with the delivery ID it identifies a delivery.
	Kind       string
	DeliveryID string
	Scopes     []string
}

// RecordTrackerWebhookDelivery remembers the delivery and records and
// announces a hint for each scope a project takes issues from, in one
// transaction. It records nothing and reports false when the delivery ID was
// seen before. Scopes no project uses are dropped.
func (s *Store) RecordTrackerWebhookDelivery(ctx context.Context, d TrackerWebhookDelivery) (recorded bool, err error) {
	err = s.inTx(ctx, func(q *db.Queries) error {
		n, err := q.InsertTrackerWebhookDelivery(ctx, db.InsertTrackerWebhookDeliveryParams{Provider: d.Kind, DeliveryID: d.DeliveryID, TrackerConnectionID: &d.ConnectionID})
		if err != nil {
			return mapErr("record tracker webhook delivery", err)
		}
		if n == 0 {
			return nil
		}
		recorded = true
		seen := map[string]bool{}
		for _, scope := range d.Scopes {
			if scope == "" || seen[strings.ToLower(scope)] {
				continue
			}
			seen[strings.ToLower(scope)] = true
			used, err := q.TrackerScopeInUse(ctx, db.TrackerScopeInUseParams{TrackerConnectionID: &d.ConnectionID, Lower: scope})
			if err != nil {
				return mapErr("check hint scope", err)
			}
			if !used {
				continue
			}
			row, err := q.InsertTrackerProviderHint(ctx, db.InsertTrackerProviderHintParams{TrackerConnectionID: &d.ConnectionID, Scope: scope, Kind: string(domain.HintIssue)})
			if err != nil {
				return mapErr("record tracker provider hint", err)
			}
			payload, err := json.Marshal(domain.ProviderHint{ID: row.ID, Kind: domain.HintIssue, TrackerConnection: d.ConnectionID.String(), Scope: scope})
			if err != nil {
				return fmt.Errorf("store: marshal provider hint: %w", err)
			}
			if err := q.NotifyProviderHint(ctx, string(payload)); err != nil {
				return mapErr("notify provider hint", err)
			}
		}
		return nil
	})
	return recorded, err
}

// ListTrackerProviderHints lists the hints recorded for a tracker connection,
// oldest first.
func (s *Store) ListTrackerProviderHints(ctx context.Context, id uuid.UUID) ([]domain.ProviderHint, error) {
	rows, err := s.q.ListTrackerProviderHints(ctx, &id)
	if err != nil {
		return nil, mapErr("list tracker provider hints", err)
	}
	out := make([]domain.ProviderHint, len(rows))
	for i, r := range rows {
		out[i] = domain.ProviderHint{ID: r.ID, Kind: domain.HintKind(r.Kind), TrackerConnection: id.String(), Scope: r.Scope}
	}
	return out, nil
}

// LastTrackerWebhookDeliveries says when each tracker connection last had a
// delivery accepted, within WebhookDeliveryRetention.
func (s *Store) LastTrackerWebhookDeliveries(ctx context.Context) (map[uuid.UUID]time.Time, error) {
	rows, err := s.q.LastWebhookDeliveryPerTrackerConnection(ctx)
	if err != nil {
		return nil, mapErr("last tracker webhook delivery", err)
	}
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, r := range rows {
		if r.TrackerConnectionID != nil {
			out[*r.TrackerConnectionID] = r.LastAt
		}
	}
	return out, nil
}
