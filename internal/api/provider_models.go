package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/modelcatalog"
	"github.com/misarescu/frankie/internal/store"
)

// ModelCatalog lists what a provider offers and what a model costs
// (modelcatalog.Catalog, D170).
type ModelCatalog interface {
	Discover(ctx context.Context, kind, apiBase, key string) ([]modelcatalog.Model, error)
	Describe(ctx context.Context, kind, id string) (modelcatalog.Model, bool, error)
	Price(ctx context.Context, kind, id string, contextWindow int) (modelcatalog.Price, bool, error)
}

// modelRequest is a model variant as the API takes it (D170). It names the
// upstream model and the effort and window to ask of it; the variant's id and
// its prices are worked out here, never taken from the request. A request that
// names only an id is a model as before variants: the id is the upstream model.
type modelRequest struct {
	ID              string `json:"id"`
	UpstreamID      string `json:"upstream_id"`
	DisplayName     string `json:"display_name"`
	ReasoningEffort string `json:"reasoning_effort"`
	ContextWindow   *int   `json:"context_window"`
	RPM             *int   `json:"rpm"`
	TPM             *int   `json:"tpm"`
}

// modelError is a refused model with the status to answer.
type modelError struct {
	status int
	msg    string
}

func (e *modelError) Error() string { return e.msg }

func refuse(format string, args ...any) error {
	return &modelError{status: http.StatusBadRequest, msg: fmt.Sprintf(format, args...)}
}

func writeModelError(w http.ResponseWriter, err error) {
	var me *modelError
	if errors.As(err, &me) {
		http.Error(w, me.msg, me.status)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// resolveModels turns the requested variants into what is stored: each gets its
// id and a price from the catalog. A model with no price anywhere is refused,
// because a model without one is not capped by any budget (D53, invariant 1).
// A catalog that does not know a model a provider already holds at that price
// leaves the price alone, so an edit never takes a working model away.
func (s *Server) resolveModels(ctx context.Context, kind string, have []store.ProviderModel, in []modelRequest) ([]store.ProviderModel, error) {
	byID := map[string]store.ProviderModel{}
	for _, m := range have {
		byID[m.ID] = m
	}
	out := make([]store.ProviderModel, len(in))
	for i, m := range in {
		id, upstream := strings.TrimSpace(m.ID), strings.TrimSpace(m.UpstreamID)
		effort := strings.ToLower(strings.TrimSpace(m.ReasoningEffort))
		window := 0
		if m.ContextWindow != nil {
			window = *m.ContextWindow
		}
		switch {
		case m.RPM != nil && *m.RPM <= 0, m.TPM != nil && *m.TPM <= 0:
			return nil, refuse("models[%d] (%s): rpm and tpm must be positive", i, id)
		case !modelcatalog.ValidEffort(effort):
			return nil, refuse("models[%d] (%s): reasoning effort %q is not one of %s", i, id, effort, strings.Join(modelcatalog.SortEfforts(allEfforts), ", "))
		case m.ContextWindow != nil && window <= 0:
			return nil, refuse("models[%d] (%s): the context window must be positive", i, id)
		case upstream == "" && id == "":
			return nil, refuse("models[%d]: a model needs an upstream id", i)
		case upstream == "" && (effort != "" || window > 0):
			return nil, refuse("models[%d] (%s): name the upstream model to set an effort or a context window", i, id)
		}
		if upstream == "" {
			upstream = id
		} else {
			id = modelcatalog.VariantID(upstream, effort, window)
		}
		model := store.ProviderModel{ID: id, UpstreamID: upstream, DisplayName: strings.TrimSpace(m.DisplayName), ReasoningEffort: effort,
			ContextWindow: m.ContextWindow, RPM: m.RPM, TPM: m.TPM}
		if len(model.DisplayName) > 200 {
			return nil, refuse("models[%d] (%s): the display name is longer than 200 characters", i, id)
		}
		if err := s.priceModel(ctx, kind, byID[id], &model); err != nil {
			return nil, err
		}
		out[i] = model
	}
	return out, nil
}

// allEfforts lists every level the API accepts, for the error that names them.
var allEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// priceModel sets the model's prices from the catalog; before is what is
// stored under the same id, zero when none.
func (s *Server) priceModel(ctx context.Context, kind string, before store.ProviderModel, m *store.ProviderModel) error {
	window := 0
	if m.ContextWindow != nil {
		window = *m.ContextWindow
	}
	var price modelcatalog.Price
	var found bool
	var err error
	if s.Catalog != nil {
		price, found, err = s.Catalog.Price(ctx, kind, m.Upstream(), window)
	}
	if found {
		in, out, at := price.InputUSDPerMTok, price.OutputUSDPerMTok, time.Now()
		m.InputUSDPerMTok, m.OutputUSDPerMTok, m.PriceSource, m.PriceFetchedAt = &in, &out, price.Source, &at
		return nil
	}
	sameModel := before.ID != "" && before.Upstream() == m.Upstream() && ptrInt(before.ContextWindow) == window
	if before.Priced() && sameModel {
		m.InputUSDPerMTok, m.OutputUSDPerMTok, m.PriceSource, m.PriceFetchedAt = before.InputUSDPerMTok, before.OutputUSDPerMTok, before.PriceSource, before.PriceFetchedAt
		return nil
	}
	switch {
	case s.Catalog == nil:
		return &modelError{status: http.StatusServiceUnavailable, msg: fmt.Sprintf("model %s: this control plane has no price catalog, so it cannot price a new model", m.ID)}
	case err != nil:
		return &modelError{status: http.StatusBadGateway, msg: fmt.Sprintf("model %s: the price catalogs could not be read (%v); try again", m.ID, err)}
	}
	return refuse("model %s: no catalog has a price for %s, and a model without a price is not capped by budgets, so it cannot be saved", m.ID, m.Upstream())
}

func ptrInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// discoverModels lists the models a provider's API offers, with the efforts
// and context windows each supports and the catalog's price (D170). The key is
// the request's, or the stored one of providerId when a provider is being
// edited; it goes to the provider and nowhere else.
func (s *Server) discoverModels(w http.ResponseWriter, r *http.Request) {
	if s.Catalog == nil {
		http.Error(w, "this control plane has no model catalog", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Kind       string `json:"kind"`
		APIBase    string `json:"api_base"`
		APIKey     string `json:"api_key"`
		ProviderID string `json:"provider_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	kind, apiBase, key := req.Kind, req.APIBase, req.APIKey
	if req.ProviderID != "" {
		id, err := uuid.Parse(req.ProviderID)
		if err != nil {
			http.Error(w, "invalid provider id", http.StatusBadRequest)
			return
		}
		cur, err := s.Store.GetModelProvider(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "provider not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		kind = cur.Kind
		if strings.TrimSpace(apiBase) == "" {
			apiBase = cur.APIBase
		}
		if strings.TrimSpace(key) == "" && cur.HasKey() {
			if s.Secrets == nil {
				http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
				return
			}
			raw, err := s.Secrets.Decrypt(cur.SealedKey)
			if err != nil {
				http.Error(w, "the stored API key could not be opened", http.StatusInternalServerError)
				return
			}
			key = string(raw)
		}
	}
	if _, ok := config.ProviderAPI(kind); !ok {
		http.Error(w, fmt.Sprintf("kind %q is unknown (known: %s)", kind, strings.Join(config.ProviderKinds(), ", ")), http.StatusBadRequest)
		return
	}
	base, err := cleanAPIBase(apiBase)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if key, err = cleanKey(key); err == nil && key == "" {
		err = errors.New("an API key is required to list a provider's models")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	models, err := s.Catalog.Discover(r.Context(), kind, base, key)
	if err != nil {
		var se *modelcatalog.StatusError
		if errors.As(err, &se) && se.Rejected() {
			http.Error(w, fmt.Sprintf("the provider rejected the API key (HTTP %d)", se.Code), http.StatusBadRequest)
			return
		}
		s.Log.Warn("listing a provider's models failed", "kind", kind, "error", err)
		http.Error(w, "the provider's model list could not be read: "+err.Error(), http.StatusBadGateway)
		return
	}
	if models == nil {
		models = []modelcatalog.Model{}
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"models": models})
}

// lookupModel is what the catalogs know of a model id the provider did not list,
// for a custom id: its price and, where known, windows and efforts.
func (s *Server) lookupModel(w http.ResponseWriter, r *http.Request) {
	if s.Catalog == nil {
		http.Error(w, "this control plane has no model catalog", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(req.ID)
	if _, ok := config.ProviderAPI(req.Kind); !ok || id == "" {
		http.Error(w, "a known kind and a model id are required", http.StatusBadRequest)
		return
	}
	m, found, err := s.Catalog.Describe(r.Context(), req.Kind, id)
	if err != nil && !found {
		http.Error(w, "the price catalogs could not be read: "+err.Error(), http.StatusBadGateway)
		return
	}
	if !found {
		writeJSONStatus(w, http.StatusOK, map[string]any{"found": false})
		return
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"found": true, "model": m})
}
