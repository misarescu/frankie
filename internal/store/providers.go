package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// helmProvidersBootstrapKey marks that llmGateway.providers of the Helm values
// seeded the table (D166), so providers removed or edited in the UI never come
// back on restart.
const helmProvidersBootstrapKey = "helm_providers"

// ProviderModel is one model a provider serves, with the prices and limits
// the gateway needs for it (D48, D53). A nil price or limit is unset.
type ProviderModel struct {
	ID                                string // the model id, unique across providers
	InputUSDPerMTok, OutputUSDPerMTok *float64
	RPM, TPM                          *int
}

// ModelProvider is a model provider (D166). Its API key stays sealed here;
// handlers must never serialize SealedKey.
type ModelProvider struct {
	ID        uuid.UUID
	Kind      string
	Name      string
	APIBase   string // empty means the provider's own
	SealedKey []byte // empty until a key is set
	CreatedBy string
	UpdatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
	Models    []ProviderModel
}

// HasKey reports whether an API key is stored.
func (p ModelProvider) HasKey() bool { return len(p.SealedKey) > 0 }

// NewModelProvider is the input to CreateModelProvider and the seed.
type NewModelProvider struct {
	Kind      string
	Name      string
	APIBase   string
	SealedKey []byte
	Models    []ProviderModel
	By        string
}

// UpdateModelProvider replaces a provider's name, base URL and models. A nil
// SealedKey keeps the stored key. The kind cannot change.
type UpdateModelProvider struct {
	ID        uuid.UUID
	Name      string
	APIBase   string
	SealedKey []byte
	Models    []ProviderModel
	By        string
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func providerFromDB(r db.ModelProvider, models []ProviderModel) ModelProvider {
	p := ModelProvider{ID: r.ID, Kind: r.Kind, Name: r.Name, SealedKey: r.ApiKeySealed, CreatedBy: r.CreatedBy,
		UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Models: models}
	if r.ApiBase != nil {
		p.APIBase = *r.ApiBase
	}
	return p
}

func int32Ptr(v *int) *int32 {
	if v == nil {
		return nil
	}
	n := int32(*v)
	return &n
}

func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

func addModels(ctx context.Context, q *db.Queries, id uuid.UUID, models []ProviderModel) error {
	for _, m := range models {
		err := q.AddModelProviderModel(ctx, db.AddModelProviderModelParams{ProviderID: id, ModelID: m.ID,
			InputUsdPerMtok: m.InputUSDPerMTok, OutputUsdPerMtok: m.OutputUSDPerMTok, Rpm: int32Ptr(m.RPM), Tpm: int32Ptr(m.TPM)})
		if err != nil {
			return mapErr("add provider model "+m.ID, err)
		}
	}
	return nil
}

func createProvider(ctx context.Context, q *db.Queries, in NewModelProvider) (ModelProvider, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ModelProvider{}, errors.New("store: create model provider: name is required")
	}
	row, err := q.CreateModelProvider(ctx, db.CreateModelProviderParams{ID: domain.NewID(), Kind: in.Kind, Name: name,
		ApiBase: optString(in.APIBase), ApiKeySealed: in.SealedKey, CreatedBy: in.By})
	if err != nil {
		return ModelProvider{}, mapErr("create model provider", err)
	}
	if err := addModels(ctx, q, row.ID, in.Models); err != nil {
		return ModelProvider{}, err
	}
	return providerFromDB(row, in.Models), nil
}

// CreateModelProvider adds a provider with its models. A name or model id
// another row has fails with ErrConflict.
func (s *Store) CreateModelProvider(ctx context.Context, in NewModelProvider) (ModelProvider, error) {
	var out ModelProvider
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		out, err = createProvider(ctx, q, in)
		return err
	})
	return out, err
}

// listProviders reads every provider with its models.
func listProviders(ctx context.Context, q *db.Queries) ([]ModelProvider, error) {
	rows, err := q.ListModelProviders(ctx)
	if err != nil {
		return nil, mapErr("list model providers", err)
	}
	models, err := q.ListModelProviderModels(ctx)
	if err != nil {
		return nil, mapErr("list model provider models", err)
	}
	byProvider := map[uuid.UUID][]ProviderModel{}
	for _, m := range models {
		byProvider[m.ProviderID] = append(byProvider[m.ProviderID], ProviderModel{ID: m.ModelID,
			InputUSDPerMTok: m.InputUsdPerMtok, OutputUSDPerMTok: m.OutputUsdPerMtok, RPM: intPtr(m.Rpm), TPM: intPtr(m.Tpm)})
	}
	out := make([]ModelProvider, len(rows))
	for i, r := range rows {
		out[i] = providerFromDB(r, byProvider[r.ID])
	}
	return out, nil
}

// ListModelProviders lists every provider, oldest first, with its models.
func (s *Store) ListModelProviders(ctx context.Context) ([]ModelProvider, error) {
	return listProviders(ctx, s.q)
}

// GetModelProvider loads a provider with its models.
func (s *Store) GetModelProvider(ctx context.Context, id uuid.UUID) (ModelProvider, error) {
	all, err := s.ListModelProviders(ctx)
	if err != nil {
		return ModelProvider{}, err
	}
	for _, p := range all {
		if p.ID == id {
			return p, nil
		}
	}
	return ModelProvider{}, fmt.Errorf("store: get model provider: %w", ErrNotFound)
}

// UpdateModelProvider replaces a provider's name, base URL and models, and its
// key when one is given.
func (s *Store) UpdateModelProvider(ctx context.Context, in UpdateModelProvider) (ModelProvider, error) {
	var out ModelProvider
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetModelProvider(ctx, in.ID)
		if err != nil {
			return mapErr("get model provider", err)
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = cur.Name
		}
		key := cur.ApiKeySealed
		if len(in.SealedKey) > 0 {
			key = in.SealedKey
		}
		row, err := q.UpdateModelProvider(ctx, db.UpdateModelProviderParams{ID: in.ID, Name: name, ApiBase: optString(in.APIBase),
			ApiKeySealed: key, UpdatedBy: in.By})
		if err != nil {
			return mapErr("update model provider", err)
		}
		if err := q.DeleteModelProviderModels(ctx, in.ID); err != nil {
			return mapErr("replace provider models", err)
		}
		if err := addModels(ctx, q, in.ID, in.Models); err != nil {
			return err
		}
		out = providerFromDB(row, in.Models)
		return nil
	})
	return out, err
}

// DeleteModelProvider removes a provider and its models.
func (s *Store) DeleteModelProvider(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteModelProvider(ctx, id)
	if err != nil {
		return mapErr("delete model provider", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete model provider: %w", ErrNotFound)
	}
	return nil
}

// SeedModelProvidersOnce imports the Helm values' providers once per database
// (D166), guarded by bootstrap_markers("helm_providers"), and returns the names
// it added. With nothing to seed it marks nothing, so a chart that lists
// providers later still seeds. A seed whose name or model ids the table already
// has is skipped, so a provider set up in the UI first is never overwritten.
func (s *Store) SeedModelProvidersOnce(ctx context.Context, seeds []NewModelProvider) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var added []string
	err := s.inTx(ctx, func(q *db.Queries) error {
		applied, err := q.HasBootstrapMarker(ctx, helmProvidersBootstrapKey)
		if err != nil {
			return mapErr("check provider bootstrap marker", err)
		}
		if applied {
			return nil
		}
		have, err := listProviders(ctx, q)
		if err != nil {
			return err
		}
		names, models := map[string]bool{}, map[string]bool{}
		for _, p := range have {
			names[p.Name] = true
			for _, m := range p.Models {
				models[m.ID] = true
			}
		}
		for _, in := range seeds {
			if names[in.Name] {
				continue
			}
			var fresh []ProviderModel
			for _, m := range in.Models {
				if !models[m.ID] {
					fresh = append(fresh, m)
				}
			}
			if len(fresh) == 0 {
				continue
			}
			in.Models = fresh
			if _, err := createProvider(ctx, q, in); err != nil {
				return err
			}
			names[in.Name] = true
			for _, m := range fresh {
				models[m.ID] = true
			}
			added = append(added, in.Name)
		}
		if err := q.MarkBootstrapApplied(ctx, helmProvidersBootstrapKey); err != nil {
			return mapErr("mark provider bootstrap applied", err)
		}
		return nil
	})
	return added, err
}
