// Package providers keeps the model providers an administrator sets in the UI
// (D166) and the LLM gateway in step: Postgres owns the providers and their
// sealed API keys, the gateway's own database holds the models it serves, and
// Reconcile makes the second equal the first. The same table answers which
// models a run may use when it starts, so a provider added in the UI serves
// the next step with no restart.
package providers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/modelcatalog"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// ErrNoGateway means this control plane has no gateway admin address or key,
// so there is nothing to register models with.
var ErrNoGateway = errors.New("providers: the gateway is not configured")

// ErrNoKey means API keys cannot be sealed: FRANKIE_CREDENTIALS_KEY is not set.
var ErrNoKey = errors.New("providers: the credentials encryption key is not configured")

// ModelSyncer is the gateway's model registration (internal/gateway).
type ModelSyncer interface {
	SyncModels(ctx context.Context, want []gateway.ModelSpec) (gateway.SyncResult, error)
}

// Service reads the providers and keeps the gateway in step with them.
type Service struct {
	Store *store.Store
	// Box opens the sealed API keys; nil when no credentials key is set.
	Box *secrets.Box
	// Gateway registers the models; nil when the gateway is not configured.
	Gateway ModelSyncer
	// Prices answers what each model costs; nil keeps the stored prices as they are.
	Prices PriceCatalog
	Log    *slog.Logger
	// Retry is how soon Run tries again after a failure; default 15 seconds.
	Retry time.Duration

	// mu orders reconciliations: two at once could each add the same model.
	mu sync.Mutex
}

// Providers lists the providers that serve models now: those with an API key.
// A provider seeded from a Secret that does not exist yet serves nothing until
// a key is set. It is what a run is checked against when it starts.
func (s *Service) Providers(ctx context.Context) (config.Providers, error) {
	rows, err := s.Store.ListModelProviders(ctx)
	if err != nil {
		return nil, err
	}
	return Profiles(rows, true), nil
}

// Profiles turns stored providers into profiles; withKeyOnly drops those
// without an API key.
func Profiles(rows []store.ModelProvider, withKeyOnly bool) config.Providers {
	out := config.Providers{}
	for _, p := range rows {
		if withKeyOnly && !p.HasKey() {
			continue
		}
		prof := config.Provider{Name: p.Name, Kind: p.Kind}
		for _, m := range p.Models {
			prof.Models = append(prof.Models, m.ID)
			window := 0
			if m.ContextWindow != nil {
				window = *m.ContextWindow
				if prof.Windows == nil {
					prof.Windows = map[string]int{}
				}
				prof.Windows[m.ID] = window
			}
			if m.Priced() {
				if prof.Prices == nil {
					prof.Prices = map[string]config.Price{}
				}
				prof.Prices[m.ID] = config.Price{Input: *m.InputUSDPerMTok, Output: *m.OutputUSDPerMTok}
			}
			if label := modelcatalog.VariantLabel(m.DisplayName, m.Upstream(), m.ReasoningEffort, window); label != m.ID {
				if prof.Labels == nil {
					prof.Labels = map[string]string{}
				}
				prof.Labels[m.ID] = label
			}
		}
		out = append(out, prof)
	}
	return out
}

// Reconcile registers the models of every provider with a key at the gateway
// and removes the ones it registered that are gone. It is idempotent.
func (s *Service) Reconcile(ctx context.Context) (gateway.SyncResult, error) {
	if s.Gateway == nil {
		return gateway.SyncResult{}, ErrNoGateway
	}
	if s.Box == nil {
		return gateway.SyncResult{}, ErrNoKey
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.Store.ListModelProviders(ctx)
	if err != nil {
		return gateway.SyncResult{}, err
	}
	var want []gateway.ModelSpec
	for _, p := range rows {
		if !p.HasKey() {
			continue
		}
		key, err := s.Box.Decrypt(p.SealedKey)
		if err != nil {
			return gateway.SyncResult{}, fmt.Errorf("providers: open the key of %s: %w", p.Name, err)
		}
		for _, m := range p.Models {
			spec := gateway.ModelSpec{
				Name: m.ID, Model: p.Kind + "/" + m.Upstream(), APIKey: string(key), APIBase: p.APIBase,
				InputUSDPerMTok: m.InputUSDPerMTok, OutputUSDPerMTok: m.OutputUSDPerMTok, RPM: m.RPM, TPM: m.TPM,
				ReasoningEffort: m.ReasoningEffort,
			}
			// The header covers a client that sends no beta of its own; Claude
			// Code does, so its step also gets the beta in its environment.
			if m.ContextWindow != nil {
				if beta := config.ContextBeta(p.Kind, *m.ContextWindow); beta != "" {
					spec.Headers = map[string]string{"anthropic-beta": beta}
				}
			}
			want = append(want, spec)
		}
	}
	return s.Gateway.SyncModels(ctx, want)
}

// defaultRetry is how soon Run tries again after a failed reconcile, so a
// gateway still starting alongside the control plane gets its models quickly.
const defaultRetry = 15 * time.Second

// Run reconciles now and then every interval until ctx ends, so a gateway that
// lost its database recovers its models.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	for {
		wait := interval
		res, err := s.Reconcile(ctx)
		switch {
		case errors.Is(err, ErrNoGateway), errors.Is(err, ErrNoKey):
			s.Log.Info("model registration is off", "reason", err)
			return
		case err != nil:
			wait = cmp.Or(s.Retry, defaultRetry)
			s.Log.Warn("model registration failed", "error", err, "retryIn", wait)
		case len(res.Added)+len(res.Removed) > 0:
			s.Log.Info("models registered with the gateway", "added", len(res.Added), "removed", len(res.Removed))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Seed is a provider from the Helm values' llmGateway.providers (D166). It
// seeds the table once; the UI owns the provider afterwards.
type Seed struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	APIBase string `json:"apiBase"`
	// RPM and TPM apply to each of the provider's models.
	RPM    *int        `json:"rpm"`
	TPM    *int        `json:"tpm"`
	Models []SeedModel `json:"models"`
	// KeyEnv names the environment variable that holds the key, which the
	// chart fills from the provider's Secret when it exists.
	KeyEnv string `json:"keyEnv"`
	// Key is what KeyEnv held; read by LoadConfigFile, never from JSON.
	Key string `json:"-"`
}

// SeedModel is a model of a Seed with its optional prices.
type SeedModel struct {
	ID               string   `json:"id"`
	InputUSDPerMTok  *float64 `json:"inputUSDPerMTok"`
	OutputUSDPerMTok *float64 `json:"outputUSDPerMTok"`
}

// ValidateSeeds checks seeds as a save would: known kinds, unique names, model
// ids unique across providers.
func ValidateSeeds(seeds []Seed) error {
	ps := make(config.Providers, len(seeds))
	for i, sd := range seeds {
		ps[i] = config.Provider{Name: sd.Name, Kind: sd.Kind}
		for _, m := range sd.Models {
			ps[i].Models = append(ps[i].Models, m.ID)
		}
	}
	return ps.Validate()
}

// SeedOnce imports seeds into an empty database, once (D166). It does
// nothing when there are none, and skips what the table already holds.
func (s *Service) SeedOnce(ctx context.Context, seeds []Seed) error {
	if len(seeds) == 0 {
		return nil
	}
	if s.Box == nil {
		s.Log.Warn("llmGateway.providers is set but FRANKIE_CREDENTIALS_KEY is not: not seeding model providers")
		return nil
	}
	in := make([]store.NewModelProvider, 0, len(seeds))
	for _, sd := range seeds {
		np := store.NewModelProvider{Kind: sd.Kind, Name: sd.Name, APIBase: sd.APIBase, By: "system:helm-seed"}
		if key := strings.TrimSpace(sd.Key); key != "" {
			sealed, err := s.Box.Encrypt([]byte(key))
			if err != nil {
				return fmt.Errorf("providers: seal the key of %s: %w", sd.Name, err)
			}
			np.SealedKey = sealed
		}
		for _, m := range sd.Models {
			np.Models = append(np.Models, store.ProviderModel{ID: m.ID, InputUSDPerMTok: m.InputUSDPerMTok, OutputUSDPerMTok: m.OutputUSDPerMTok, RPM: sd.RPM, TPM: sd.TPM})
		}
		in = append(in, np)
	}
	added, err := s.Store.SeedModelProvidersOnce(ctx, in)
	if err != nil {
		return fmt.Errorf("providers: seed from Helm: %w", err)
	}
	if len(added) > 0 {
		s.Log.Info("seeded model providers from Helm into Postgres", "providers", added)
	}
	return nil
}
