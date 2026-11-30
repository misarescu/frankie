package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/providers"
	"github.com/misarescu/frankie/internal/store"
)

// ProviderSync makes the gateway serve the models of the providers in
// Postgres (providers.Service, D166).
type ProviderSync interface {
	Reconcile(ctx context.Context) (gateway.SyncResult, error)
}

// providerSyncTimeout bounds the registration after a save. A save is never
// refused for a gateway that is down: the periodic reconcile catches up.
const providerSyncTimeout = 30 * time.Second

var providerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,62}$`)

type providerModelJSON struct {
	ID               string   `json:"id"`
	Ref              string   `json:"ref,omitempty"`
	InputUSDPerMTok  *float64 `json:"input_usd_per_mtok"`
	OutputUSDPerMTok *float64 `json:"output_usd_per_mtok"`
	RPM              *int     `json:"rpm"`
	TPM              *int     `json:"tpm"`
}

// providerJSON never carries the API key, only whether one is stored.
type providerJSON struct {
	ID        uuid.UUID           `json:"id"`
	Kind      string              `json:"kind"`
	Name      string              `json:"name"`
	API       config.API          `json:"api"`
	APIBase   string              `json:"api_base,omitempty"`
	HasKey    bool                `json:"has_key"`
	Models    []providerModelJSON `json:"models"`
	CreatedBy string              `json:"created_by,omitempty"`
	UpdatedBy string              `json:"updated_by,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// providerWriteJSON is what a save returns: the provider and whether the
// gateway serves it now.
type providerWriteJSON struct {
	providerJSON
	GatewaySynced bool   `json:"gateway_synced"`
	GatewayError  string `json:"gateway_error,omitempty"`
}

func providerView(p store.ModelProvider) providerJSON {
	api, _ := config.ProviderAPI(p.Kind)
	out := providerJSON{ID: p.ID, Kind: p.Kind, Name: p.Name, API: api, APIBase: p.APIBase, HasKey: p.HasKey(),
		Models: make([]providerModelJSON, len(p.Models)), CreatedBy: p.CreatedBy, UpdatedBy: p.UpdatedBy, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
	for i, m := range p.Models {
		out.Models[i] = providerModelJSON{ID: m.ID, Ref: p.Kind + "/" + m.ID, InputUSDPerMTok: m.InputUSDPerMTok,
			OutputUSDPerMTok: m.OutputUSDPerMTok, RPM: m.RPM, TPM: m.TPM}
	}
	return out
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListModelProviders(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]providerJSON, len(rows))
	for i, p := range rows {
		out[i] = providerView(p)
	}
	writeJSONStatus(w, http.StatusOK, out)
}

// listModels lists every model a run may use now, with the API it is served
// with, for the role and workflow editors (D166).
func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListModelProviders(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	models := providers.Profiles(rows, true).Models()
	if models == nil {
		models = []config.ServedModel{}
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{"models": models, "default": s.DefaultModel})
}

// modelRequest is a model as the API takes it.
type modelRequest struct {
	ID               string   `json:"id"`
	InputUSDPerMTok  *float64 `json:"input_usd_per_mtok"`
	OutputUSDPerMTok *float64 `json:"output_usd_per_mtok"`
	RPM              *int     `json:"rpm"`
	TPM              *int     `json:"tpm"`
}

func storeModels(in []modelRequest) ([]store.ProviderModel, error) {
	out := make([]store.ProviderModel, len(in))
	for i, m := range in {
		id := strings.TrimSpace(m.ID)
		switch {
		case m.InputUSDPerMTok != nil && *m.InputUSDPerMTok < 0, m.OutputUSDPerMTok != nil && *m.OutputUSDPerMTok < 0:
			return nil, fmt.Errorf("models[%d] (%s): a price cannot be negative", i, id)
		case m.RPM != nil && *m.RPM <= 0, m.TPM != nil && *m.TPM <= 0:
			return nil, fmt.Errorf("models[%d] (%s): rpm and tpm must be positive", i, id)
		case (m.InputUSDPerMTok == nil) != (m.OutputUSDPerMTok == nil):
			return nil, fmt.Errorf("models[%d] (%s): give both prices or neither", i, id)
		}
		out[i] = store.ProviderModel{ID: id, InputUSDPerMTok: m.InputUSDPerMTok, OutputUSDPerMTok: m.OutputUSDPerMTok, RPM: m.RPM, TPM: m.TPM}
	}
	return out, nil
}

// validateProviderSet checks the providers as they would stand after a save,
// like a Helm seed is checked: kinds, unique names, model ids well formed and
// unique across providers (D48).
func validateProviderSet(others []store.ModelProvider, candidate store.ModelProvider) error {
	all := make([]store.ModelProvider, 0, len(others)+1)
	all = append(all, others...)
	all = append(all, candidate)
	return providers.Profiles(all, false).Validate()
}

func cleanAPIBase(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	u, err := domain.NormalizeConnectionURL(raw)
	if err != nil {
		return "", fmt.Errorf("api_base: %w", err)
	}
	return u, nil
}

// secretRefRE matches what LiteLLM reads as a reference to a secret instead of
// a literal (os.environ/NAME, aws_secret_manager/NAME, ...). A key written like
// that would send the gateway's own environment to the provider's base URL.
var secretRefRE = regexp.MustCompile(`^[a-z0-9_.]+/`)

func cleanKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	switch {
	case strings.ContainsAny(key, " \t\r\n"):
		return "", errors.New("api_key must not contain whitespace")
	case secretRefRE.MatchString(key):
		return "", errors.New("api_key must be the key itself, not a reference such as os.environ/NAME")
	}
	return key, nil
}

func (s *Server) createProvider(w http.ResponseWriter, r *http.Request) {
	if s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Kind    string         `json:"kind"`
		Name    string         `json:"name"`
		APIBase string         `json:"api_base"`
		APIKey  string         `json:"api_key"`
		Models  []modelRequest `json:"models"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if _, ok := config.ProviderAPI(req.Kind); !ok {
		http.Error(w, fmt.Sprintf("kind %q is unknown (known: %s)", req.Kind, strings.Join(config.ProviderKinds(), ", ")), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if !providerNameRE.MatchString(name) {
		http.Error(w, "name must be 1 to 63 letters, digits, spaces, dots, dashes or underscores", http.StatusBadRequest)
		return
	}
	apiBase, err := cleanAPIBase(req.APIBase)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	key, err := cleanKey(req.APIKey)
	if err == nil && key == "" {
		err = errors.New("api_key is required")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	models, err := storeModels(req.Models)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cand := store.ModelProvider{Kind: req.Kind, Name: name, Models: models}
	if !s.validProviderSet(w, r, uuid.Nil, cand) {
		return
	}
	sealed, err := s.Secrets.Encrypt([]byte(key))
	if err != nil {
		http.Error(w, "encrypt api key failed", http.StatusInternalServerError)
		return
	}
	rec, err := s.Store.CreateModelProvider(r.Context(), store.NewModelProvider{Kind: req.Kind, Name: name, APIBase: apiBase,
		SealedKey: sealed, Models: models, By: actorName(r)})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a provider with that name, or a model id another provider serves, already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("model provider created", "provider", rec.Name, "kind", rec.Kind, "models", len(rec.Models), "by", actorName(r))
	s.writeProvider(w, r, http.StatusCreated, rec)
}

// validProviderSet validates the set of providers with candidate in place of
// the one with id (uuid.Nil for a new one), answering 400 on failure.
func (s *Server) validProviderSet(w http.ResponseWriter, r *http.Request, id uuid.UUID, candidate store.ModelProvider) bool {
	rows, err := s.Store.ListModelProviders(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return false
	}
	others := rows[:0:0]
	for _, p := range rows {
		if p.ID != id {
			others = append(others, p)
		}
	}
	if err := validateProviderSet(others, candidate); err != nil {
		http.Error(w, strings.ReplaceAll(err.Error(), "\n", "; "), http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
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
	// Absent fields keep what is stored; the key in particular is never required again.
	var req struct {
		Kind    *string         `json:"kind"`
		Name    *string         `json:"name"`
		APIBase *string         `json:"api_base"`
		APIKey  *string         `json:"api_key"`
		Models  *[]modelRequest `json:"models"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if req.Kind != nil && *req.Kind != cur.Kind {
		http.Error(w, "a provider's kind cannot change; add a new provider", http.StatusBadRequest)
		return
	}
	name := cur.Name
	if req.Name != nil {
		if name = strings.TrimSpace(*req.Name); !providerNameRE.MatchString(name) {
			http.Error(w, "name must be 1 to 63 letters, digits, spaces, dots, dashes or underscores", http.StatusBadRequest)
			return
		}
	}
	apiBase := cur.APIBase
	if req.APIBase != nil {
		if apiBase, err = cleanAPIBase(*req.APIBase); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	models := cur.Models
	if req.Models != nil {
		if models, err = storeModels(*req.Models); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	var sealed []byte
	if req.APIKey != nil {
		key, err := cleanKey(*req.APIKey)
		if err == nil && key == "" {
			err = errors.New("api_key, when given, must not be empty; leave it out to keep the stored one")
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if s.Secrets == nil {
			http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
			return
		}
		if sealed, err = s.Secrets.Encrypt([]byte(key)); err != nil {
			http.Error(w, "encrypt api key failed", http.StatusInternalServerError)
			return
		}
	}
	if !s.validProviderSet(w, r, id, store.ModelProvider{Kind: cur.Kind, Name: name, Models: models}) {
		return
	}
	if ref := s.defaultModelOf(cur); ref != "" && !hasModel(models, strings.TrimPrefix(ref, cur.Kind+"/")) {
		http.Error(w, fmt.Sprintf("%s is the platform's default model (agent.model); it stays served by this provider", ref), http.StatusConflict)
		return
	}
	rec, err := s.Store.UpdateModelProvider(r.Context(), store.UpdateModelProvider{ID: id, Name: name, APIBase: apiBase, SealedKey: sealed, Models: models, By: actorName(r)})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a provider with that name, or a model id another provider serves, already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("model provider updated", "provider", rec.Name, "kind", rec.Kind, "models", len(rec.Models), "keyReplaced", sealed != nil, "by", actorName(r))
	s.writeProvider(w, r, http.StatusOK, rec)
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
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
	if ref := s.defaultModelOf(cur); ref != "" {
		http.Error(w, fmt.Sprintf("%s is the platform's default model (agent.model) and this provider serves it; change the default first", ref), http.StatusConflict)
		return
	}
	if err := s.Store.DeleteModelProvider(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "provider not found", http.StatusNotFound)
			return
		}
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("model provider deleted", "provider", cur.Name, "kind", cur.Kind, "by", actorName(r))
	synced, syncErr := s.syncProviders(r)
	writeJSONStatus(w, http.StatusOK, map[string]any{"deleted": cur.ID, "gateway_synced": synced, "gateway_error": syncErr})
}

// defaultModelOf is the platform default model ref when p serves it, else "".
func (s *Server) defaultModelOf(p store.ModelProvider) string {
	kind, model, ok := strings.Cut(s.DefaultModel, "/")
	if ok && kind == p.Kind && hasModel(p.Models, model) {
		return s.DefaultModel
	}
	return ""
}

func hasModel(models []store.ProviderModel, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// syncProviders registers the saved providers' models with the gateway. The
// save stands whatever happens here; a failure is reported for the person to
// see and the periodic reconcile retries.
func (s *Server) syncProviders(r *http.Request) (bool, string) {
	if s.Providers == nil {
		return false, "model registration is not available on this control plane"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), providerSyncTimeout)
	defer cancel()
	if _, err := s.Providers.Reconcile(ctx); err != nil {
		s.Log.Warn("registering models after a provider save failed", "error", err)
		return false, err.Error()
	}
	return true, ""
}

func (s *Server) writeProvider(w http.ResponseWriter, r *http.Request, status int, rec store.ModelProvider) {
	synced, syncErr := s.syncProviders(r)
	writeJSONStatus(w, status, providerWriteJSON{providerJSON: providerView(rec), GatewaySynced: synced, GatewayError: syncErr})
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
