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

// HintChannel is the Postgres channel the receiver notifies when it records a
// hint. The payload is the hint as JSON (domain.ProviderHint).
const HintChannel = "frankie_provider_hint"

// How long the receiver remembers deliveries (a replay inside the window is
// dropped) and hints.
const (
	WebhookDeliveryRetention = 7 * 24 * time.Hour
	ProviderHintRetention    = 24 * time.Hour
)

// WebhookSecret is what the receiver needs to check a delivery for a connection.
type WebhookSecret struct {
	Provider domain.GitProviderKind
	// Encrypted is empty when no secret is set.
	Encrypted []byte
}

// GetWebhookSecret returns a connection's provider and encrypted webhook secret;
// ErrNotFound for an unknown connection.
func (s *Store) GetWebhookSecret(ctx context.Context, connectionID uuid.UUID) (WebhookSecret, error) {
	row, err := s.q.GetGitConnectionWebhookSecret(ctx, connectionID)
	if err != nil {
		return WebhookSecret{}, mapErr("get webhook secret", err)
	}
	return WebhookSecret{Provider: domain.GitProviderKind(row.Provider), Encrypted: row.WebhookSecretCiphertext}, nil
}

// SetWebhookSecret stores a connection's encrypted webhook secret (D155). It
// leaves updated_at alone: the connector cache is keyed by it.
func (s *Store) SetWebhookSecret(ctx context.Context, connectionID uuid.UUID, encrypted []byte) error {
	n, err := s.q.SetGitConnectionWebhookSecret(ctx, db.SetGitConnectionWebhookSecretParams{ID: connectionID, WebhookSecretCiphertext: encrypted})
	if err != nil {
		return mapErr("set webhook secret", err)
	}
	if n == 0 {
		return fmt.Errorf("store: set webhook secret: %w", ErrNotFound)
	}
	return nil
}

// WebhookDelivery is one accepted delivery: its ID, for the replay guard, and
// what it reports changed.
type WebhookDelivery struct {
	ConnectionID uuid.UUID
	Provider     domain.GitProviderKind
	DeliveryID   string
	Hints        []domain.ProviderHint
}

// RecordWebhookDelivery remembers the delivery and records and announces its
// hints in one transaction. It records nothing and reports false when the
// delivery ID was seen before (a replay). Hints for repositories the
// connection does not have are dropped.
func (s *Store) RecordWebhookDelivery(ctx context.Context, d WebhookDelivery) (recorded bool, err error) {
	err = s.inTx(ctx, func(q *db.Queries) error {
		n, err := q.InsertWebhookDelivery(ctx, db.InsertWebhookDeliveryParams{Provider: string(d.Provider), DeliveryID: d.DeliveryID, ConnectionID: &d.ConnectionID})
		if err != nil {
			return mapErr("record webhook delivery", err)
		}
		if n == 0 {
			return nil
		}
		recorded = true
		repo := ""
		for _, h := range d.Hints {
			known, err := q.ConnectionHasRepository(ctx, db.ConnectionHasRepositoryParams{ConnectionID: d.ConnectionID, Lower: h.Repo})
			if err != nil {
				return mapErr("check hint repository", err)
			}
			if !known {
				continue
			}
			if repo == "" {
				repo = h.Repo
			}
			var number *int32
			if h.Number > 0 {
				v := int32(h.Number)
				number = &v
			}
			var sha *string
			if h.SHA != "" {
				sha = &h.SHA
			}
			row, err := q.InsertProviderHint(ctx, db.InsertProviderHintParams{ConnectionID: &d.ConnectionID, Repo: h.Repo, Kind: string(h.Kind), Number: number, Sha: sha})
			if err != nil {
				return mapErr("record provider hint", err)
			}
			h.ID = row.ID
			payload, err := json.Marshal(h)
			if err != nil {
				return fmt.Errorf("store: marshal provider hint: %w", err)
			}
			if err := q.NotifyProviderHint(ctx, string(payload)); err != nil {
				return mapErr("notify provider hint", err)
			}
		}
		if repo != "" {
			if err := q.SetWebhookDeliveryRepo(ctx, db.SetWebhookDeliveryRepoParams{Provider: string(d.Provider), DeliveryID: d.DeliveryID, Repo: &repo}); err != nil {
				return mapErr("record delivery repository", err)
			}
		}
		return nil
	})
	return recorded, err
}

// ListProviderHints lists the hints recorded for a connection, oldest first.
func (s *Store) ListProviderHints(ctx context.Context, connectionID uuid.UUID) ([]domain.ProviderHint, error) {
	rows, err := s.q.ListProviderHints(ctx, &connectionID)
	if err != nil {
		return nil, mapErr("list provider hints", err)
	}
	out := make([]domain.ProviderHint, len(rows))
	for i, r := range rows {
		out[i] = domain.ProviderHint{ID: r.ID, Repo: r.Repo, Kind: domain.HintKind(r.Kind)}
		if r.Number != nil {
			out[i].Number = int(*r.Number)
		}
		if r.Sha != nil {
			out[i].SHA = *r.Sha
		}
	}
	return out, nil
}

// PruneWebhookRecords deletes deliveries and hints older than their retention.
func (s *Store) PruneWebhookRecords(ctx context.Context, now time.Time) error {
	if _, err := s.q.PruneWebhookDeliveries(ctx, now.Add(-WebhookDeliveryRetention)); err != nil {
		return mapErr("prune webhook deliveries", err)
	}
	if _, err := s.q.PruneProviderHints(ctx, now.Add(-ProviderHintRetention)); err != nil {
		return mapErr("prune provider hints", err)
	}
	return nil
}

// Repository webhook statuses (D155).
const (
	WebhookRegistered = "registered"
	WebhookError      = "error"
)

// RepositoryWebhook is the last result of registering a repository's webhook.
type RepositoryWebhook struct {
	RepositoryID uuid.UUID
	Status       string
	HookID       string
	Message      string
	CheckedAt    time.Time
}

// SetRepositoryWebhook records the result of the latest registration attempt.
func (s *Store) SetRepositoryWebhook(ctx context.Context, repositoryID uuid.UUID, status, hookID, message string) error {
	if status != WebhookRegistered && status != WebhookError {
		return fmt.Errorf("store: repository webhook: invalid status %q", status)
	}
	return mapErr("set repository webhook", s.q.UpsertRepositoryWebhook(ctx, db.UpsertRepositoryWebhookParams{
		RepositoryID: repositoryID, Status: status, HookID: hookID, Message: message}))
}

// ListRepositoryWebhooks returns the last registration result of each
// repository that has one, by repository ID.
func (s *Store) ListRepositoryWebhooks(ctx context.Context) (map[uuid.UUID]RepositoryWebhook, error) {
	rows, err := s.q.ListRepositoryWebhooks(ctx)
	if err != nil {
		return nil, mapErr("list repository webhooks", err)
	}
	out := make(map[uuid.UUID]RepositoryWebhook, len(rows))
	for _, r := range rows {
		out[r.RepositoryID] = RepositoryWebhook{RepositoryID: r.RepositoryID, Status: r.Status, HookID: r.HookID, Message: r.Message, CheckedAt: r.CheckedAt}
	}
	return out, nil
}

// ListConnectionRepositories lists the repositories registered under a connection.
func (s *Store) ListConnectionRepositories(ctx context.Context, connectionID uuid.UUID) ([]domain.Repository, error) {
	rows, err := s.q.ListConnectionRepositories(ctx, connectionID)
	if err != nil {
		return nil, mapErr("list connection repositories", err)
	}
	out := make([]domain.Repository, len(rows))
	for i, r := range rows {
		out[i] = repoFromDB(r)
	}
	return out, nil
}

// LastWebhookDeliveries says when each connection, and each repository, last
// had a delivery accepted. A delivery counts when it reported something
// Frankie uses; a ping or an ignored event is not recorded, and one dropped as
// a replay belongs to the connection that recorded it first. Only the
// retention window is known, so a key missing from a map has had none in
// WebhookDeliveryRetention. A repository is known from deliveries recorded
// since the repo column existed.
func (s *Store) LastWebhookDeliveries(ctx context.Context) (byConnection, byRepository map[uuid.UUID]time.Time, err error) {
	conns, err := s.q.LastWebhookDeliveryPerConnection(ctx)
	if err != nil {
		return nil, nil, mapErr("last webhook delivery per connection", err)
	}
	repos, err := s.q.LastWebhookDeliveryPerRepository(ctx)
	if err != nil {
		return nil, nil, mapErr("last webhook delivery per repository", err)
	}
	byConnection = make(map[uuid.UUID]time.Time, len(conns))
	for _, c := range conns {
		if c.ConnectionID != nil {
			byConnection[*c.ConnectionID] = c.LastAt
		}
	}
	byRepository = make(map[uuid.UUID]time.Time, len(repos))
	for _, r := range repos {
		byRepository[r.RepositoryID] = r.LastAt
	}
	return byConnection, byRepository, nil
}
