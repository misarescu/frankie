package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// DriverCredential is a credential a release driver uses to reach a system
// other than the git provider (D207). Its secret stays sealed here; handlers
// must never serialize SealedSecret.
type DriverCredential struct {
	ID           uuid.UUID
	Name         string
	Kind         string
	Endpoint     string
	Username     string
	SealedSecret []byte
	SecretHint   string
	CreatedBy    string
	UpdatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// NewDriverCredential is the input to CreateDriverCredential.
type NewDriverCredential struct {
	Name, Kind, Endpoint, Username string
	SealedSecret                   []byte
	SecretHint                     string
	By                             string
}

// UpdateDriverCredential replaces a credential's endpoint and username. A nil
// SealedSecret keeps the stored secret and its hint. The name and kind cannot
// change.
type UpdateDriverCredential struct {
	ID                 uuid.UUID
	Endpoint, Username string
	SealedSecret       []byte
	SecretHint         string
	By                 string
}

func driverCredentialFromDB(r db.DriverCredential) DriverCredential {
	return DriverCredential{ID: r.ID, Name: r.Name, Kind: r.Kind, Endpoint: r.Endpoint, Username: r.Username,
		SealedSecret: r.SecretSealed, SecretHint: r.SecretHint, CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// CreateDriverCredential adds a credential. A name another row has fails with
// ErrConflict.
func (s *Store) CreateDriverCredential(ctx context.Context, in NewDriverCredential) (DriverCredential, error) {
	row, err := s.q.CreateDriverCredential(ctx, db.CreateDriverCredentialParams{ID: domain.NewID(), Name: in.Name, Kind: in.Kind,
		Endpoint: in.Endpoint, Username: in.Username, SecretSealed: in.SealedSecret, SecretHint: in.SecretHint, CreatedBy: in.By})
	if err != nil {
		return DriverCredential{}, mapErr("create driver credential", err)
	}
	return driverCredentialFromDB(row), nil
}

// GetDriverCredential loads a credential by id.
func (s *Store) GetDriverCredential(ctx context.Context, id uuid.UUID) (DriverCredential, error) {
	row, err := s.q.GetDriverCredential(ctx, id)
	if err != nil {
		return DriverCredential{}, mapErr("get driver credential", err)
	}
	return driverCredentialFromDB(row), nil
}

// GetDriverCredentialByName loads a credential by its name, which a stage's
// config gives.
func (s *Store) GetDriverCredentialByName(ctx context.Context, name string) (DriverCredential, error) {
	row, err := s.q.GetDriverCredentialByName(ctx, name)
	if err != nil {
		return DriverCredential{}, mapErr("get driver credential by name", err)
	}
	return driverCredentialFromDB(row), nil
}

// ListDriverCredentials lists every credential by name.
func (s *Store) ListDriverCredentials(ctx context.Context) ([]DriverCredential, error) {
	rows, err := s.q.ListDriverCredentials(ctx)
	if err != nil {
		return nil, mapErr("list driver credentials", err)
	}
	out := make([]DriverCredential, len(rows))
	for i, r := range rows {
		out[i] = driverCredentialFromDB(r)
	}
	return out, nil
}

// UpdateDriverCredential changes a credential's endpoint, username and, when
// given, its secret.
func (s *Store) UpdateDriverCredential(ctx context.Context, in UpdateDriverCredential) (DriverCredential, error) {
	var out DriverCredential
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetDriverCredential(ctx, in.ID)
		if err != nil {
			return mapErr("get driver credential", err)
		}
		sealed, hint := cur.SecretSealed, cur.SecretHint
		if len(in.SealedSecret) > 0 {
			sealed, hint = in.SealedSecret, in.SecretHint
		}
		row, err := q.UpdateDriverCredential(ctx, db.UpdateDriverCredentialParams{ID: in.ID, Endpoint: in.Endpoint,
			Username: in.Username, SecretSealed: sealed, SecretHint: hint, UpdatedBy: in.By})
		if err != nil {
			return mapErr("update driver credential", err)
		}
		out = driverCredentialFromDB(row)
		return nil
	})
	return out, err
}

// DeleteDriverCredential removes a credential. A stage that names it fails
// from then on, for good (D207).
func (s *Store) DeleteDriverCredential(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteDriverCredential(ctx, id)
	if err != nil {
		return mapErr("delete driver credential", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete driver credential: %w", ErrNotFound)
	}
	return nil
}
