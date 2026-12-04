package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/webhookreg"
)

type connectionJSON struct {
	ID              uuid.UUID                   `json:"id"`
	Name            string                      `json:"name"`
	Provider        domain.GitProviderKind      `json:"provider"`
	AuthType        domain.ConnectionAuthType   `json:"auth_type"`
	BaseURL         string                      `json:"base_url"`
	APIURL          string                      `json:"api_url,omitempty"`
	AppID           *int64                      `json:"app_id,omitempty"`
	InstallationID  *int64                      `json:"installation_id,omitempty"`
	Username        string                      `json:"username,omitempty"`
	CredentialHint  string                      `json:"credential_hint"`
	RepositoryCount int                         `json:"repository_count"`
	Capabilities    domain.ProviderCapabilities `json:"capabilities"`
	CreatedBy       string                      `json:"created_by,omitempty"`
	CreatedAt       time.Time                   `json:"created_at"`
	UpdatedAt       time.Time                   `json:"updated_at"`
	// Webhooks (D152, D155): whether the receiver takes this connection's
	// deliveries, whether a secret is set, where the provider delivers (empty
	// until webhooks.publicURL is set) and whether Frankie registers the hooks.
	WebhookSupported bool   `json:"webhook_supported"`
	WebhookSecretSet bool   `json:"webhook_secret_set"`
	WebhookURL       string `json:"webhook_url,omitempty"`
	WebhookAutomatic bool   `json:"webhook_automatic"`
	// WebhookLastDeliveryAt is when a delivery that reported something Frankie
	// uses was last accepted for this connection; absent when none arrived in
	// the 7 days the receiver keeps them.
	WebhookLastDeliveryAt *time.Time `json:"webhook_last_delivery_at,omitempty"`
}

func (s *Server) connectionView(r store.GitConnectionRecord) connectionJSON {
	out := s.connectionBase(r)
	out.WebhookSupported = webhookreg.Supported(r)
	out.WebhookSecretSet = r.WebhookSecretSet()
	if s.Webhooks != nil && out.WebhookSupported {
		out.WebhookURL = s.Webhooks.DeliveryURL(r.ID)
		out.WebhookAutomatic = out.WebhookURL != "" && r.AuthType == domain.AuthTypeToken
	}
	return out
}

func (s *Server) connectionBase(r store.GitConnectionRecord) connectionJSON {
	return connectionJSON{
		ID:              r.ID,
		Name:            r.Name,
		Provider:        r.Provider,
		AuthType:        r.AuthType,
		BaseURL:         r.BaseURL,
		APIURL:          r.APIURL,
		AppID:           r.AppID,
		InstallationID:  r.InstallationID,
		Username:        r.Username,
		CredentialHint:  r.CredentialHint,
		RepositoryCount: r.RepositoryCount,
		Capabilities:    domain.CapabilitiesFor(r.Provider),
		CreatedBy:       r.CreatedBy,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
	}
}

type repositoryJSON struct {
	ID             uuid.UUID              `json:"id"`
	ConnectionID   uuid.UUID              `json:"connection_id"`
	ConnectionName string                 `json:"connection_name"`
	Provider       domain.GitProviderKind `json:"provider"`
	FullName       string                 `json:"full_name"`
	CloneURL       string                 `json:"clone_url"`
	BaseBranch     string                 `json:"base_branch"`
	// Projects are the projects that link the repository, by name: it can
	// belong to several (D190), the primary of at most one.
	Projects     []repositoryProjectJSON     `json:"projects"`
	Capabilities domain.ProviderCapabilities `json:"capabilities"`
	Warnings     []string                    `json:"warnings,omitempty"`
	// Webhook is the last result of registering this repository's webhook
	// (D155); absent when none was tried.
	Webhook *webhookJSON `json:"webhook,omitempty"`
	// WebhookLastDeliveryAt is the same for this repository, from the accepted
	// delivery's first repository; absent when none is known in 7 days.
	WebhookLastDeliveryAt *time.Time `json:"webhook_last_delivery_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// repositoryProjectJSON is a project that links a repository, with what
// deleting the repository touches there (the project is removed with its last
// repository only when it has no issues and no releases).
type repositoryProjectJSON struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	KeyPrefix       string    `json:"key_prefix"`
	Primary         bool      `json:"primary"`
	IssueCount      int64     `json:"issue_count"`
	ReleaseCount    int64     `json:"release_count"`
	RepositoryCount int64     `json:"repository_count"`
}

func toRepositoryProjectsJSON(in []store.RepositoryProject) []repositoryProjectJSON {
	out := make([]repositoryProjectJSON, len(in))
	for i, p := range in {
		out[i] = repositoryProjectJSON{ID: p.ID, Name: p.Name, KeyPrefix: p.KeyPrefix, Primary: p.Primary,
			IssueCount: p.IssueCount, ReleaseCount: p.ReleaseCount, RepositoryCount: p.RepositoryCount}
	}
	return out
}

type webhookJSON struct {
	Status    string    `json:"status"`
	HookID    string    `json:"hook_id,omitempty"`
	Message   string    `json:"message,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

func toRepositoryJSON(r store.RepositoryDetail, warnings []string) repositoryJSON {
	return repositoryJSON{
		ID:             r.ID,
		ConnectionID:   r.ConnectionID,
		ConnectionName: r.ConnectionName,
		Provider:       r.ConnectionProvider,
		FullName:       r.FullName,
		CloneURL:       r.CloneURL,
		BaseBranch:     r.BaseBranch,
		Projects:       toRepositoryProjectsJSON(r.Projects),
		Capabilities:   domain.CapabilitiesFor(r.ConnectionProvider),
		Warnings:       warnings,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListGitConnections(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	last, _, err := s.Store.LastWebhookDeliveries(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]connectionJSON, len(rows))
	for i, c := range rows {
		out[i] = s.connectionView(c)
		if t, ok := last[c.ID]; ok {
			out[i].WebhookLastDeliveryAt = &t
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	if s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name           string                    `json:"name"`
		Provider       domain.GitProviderKind    `json:"provider"`
		AuthType       domain.ConnectionAuthType `json:"auth_type"`
		BaseURL        string                    `json:"base_url"`
		APIURL         string                    `json:"api_url"`
		AppID          *int64                    `json:"app_id"`
		InstallationID *int64                    `json:"installation_id"`
		Username       string                    `json:"username"`
		Credential     string                    `json:"credential"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !req.Provider.Valid() {
		http.Error(w, "provider must be github, gitlab, or bitbucket", http.StatusBadRequest)
		return
	}
	if req.AuthType == "" {
		req.AuthType = domain.AuthTypeToken
	}
	if !req.AuthType.ValidFor(req.Provider) {
		http.Error(w, fmt.Sprintf("auth_type %q is not valid for %s", req.AuthType, req.Provider), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	cred := strings.TrimSpace(req.Credential)
	if cred == "" {
		http.Error(w, "credential is required", http.StatusBadRequest)
		return
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = req.Provider.DefaultBaseURL()
	}
	baseURL, err := domain.NormalizeConnectionURL(baseURL)
	if err != nil {
		http.Error(w, "invalid base_url: "+err.Error(), http.StatusBadRequest)
		return
	}
	var apiURL string
	if strings.TrimSpace(req.APIURL) != "" {
		apiURL, err = domain.NormalizeConnectionURL(req.APIURL)
		if err != nil {
			http.Error(w, "invalid api_url: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if req.AuthType == domain.AuthTypeGitHubApp {
		if req.AppID == nil || *req.AppID <= 0 || req.InstallationID == nil || *req.InstallationID <= 0 {
			http.Error(w, "app_id and installation_id must be positive integers for github_app", http.StatusBadRequest)
			return
		}
	} else {
		req.AppID = nil
		req.InstallationID = nil
	}

	preview := domain.GitConnection{
		Name:           name,
		Provider:       req.Provider,
		AuthType:       req.AuthType,
		BaseURL:        baseURL,
		APIURL:         apiURL,
		AppID:          req.AppID,
		InstallationID: req.InstallationID,
		Username:       strings.TrimSpace(req.Username),
	}
	if _, err := router.BuildProvider(preview, cred); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	enc, err := s.Secrets.Encrypt([]byte(cred))
	if err != nil {
		http.Error(w, "encrypt credential failed", http.StatusInternalServerError)
		return
	}
	hint := secrets.Hint(string(req.AuthType), cred, req.AppID, req.InstallationID)

	rec, err := s.Store.CreateGitConnection(r.Context(), store.NewGitConnection{
		Name:                name,
		Provider:            req.Provider,
		AuthType:            req.AuthType,
		BaseURL:             baseURL,
		APIURL:              apiURL,
		AppID:               req.AppID,
		InstallationID:      req.InstallationID,
		Username:            strings.TrimSpace(req.Username),
		EncryptedCredential: enc,
		CredentialHint:      hint,
		CreatedBy:           actorName(r),
	})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a connection with that name already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordChange(r, "connection.created", rec.Name, map[string]any{"provider": rec.Provider})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(s.connectionView(rec))
}

func (s *Server) updateConnection(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid connection id", http.StatusBadRequest)
		return
	}
	cur, err := s.Store.GetGitConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}

	var req struct {
		Name           string  `json:"name"`
		BaseURL        string  `json:"base_url"`
		APIURL         *string `json:"api_url"`
		AppID          *int64  `json:"app_id"`
		InstallationID *int64  `json:"installation_id"`
		Username       *string `json:"username"`
		Credential     string  `json:"credential"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	baseURL := cur.BaseURL
	if strings.TrimSpace(req.BaseURL) != "" {
		baseURL, err = domain.NormalizeConnectionURL(req.BaseURL)
		if err != nil {
			http.Error(w, "invalid base_url: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	apiURL := cur.APIURL
	if req.APIURL != nil {
		if strings.TrimSpace(*req.APIURL) == "" {
			apiURL = ""
		} else {
			apiURL, err = domain.NormalizeConnectionURL(*req.APIURL)
			if err != nil {
				http.Error(w, "invalid api_url: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
	}
	username := cur.Username
	if req.Username != nil {
		username = strings.TrimSpace(*req.Username)
	}
	appID := cur.AppID
	instID := cur.InstallationID
	if cur.AuthType == domain.AuthTypeGitHubApp {
		if req.AppID != nil {
			if *req.AppID <= 0 {
				http.Error(w, "app_id must be positive", http.StatusBadRequest)
				return
			}
			appID = req.AppID
		}
		if req.InstallationID != nil {
			if *req.InstallationID <= 0 {
				http.Error(w, "installation_id must be positive", http.StatusBadRequest)
				return
			}
			instID = req.InstallationID
		}
	}

	var enc []byte
	var hint string
	if cred := strings.TrimSpace(req.Credential); cred != "" {
		if s.Secrets == nil {
			http.Error(w, "credentials encryption key is not configured", http.StatusServiceUnavailable)
			return
		}
		preview := cur.GitConnection
		preview.BaseURL = baseURL
		preview.APIURL = apiURL
		preview.AppID = appID
		preview.InstallationID = instID
		preview.Username = username
		if _, err := router.BuildProvider(preview, cred); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		enc, err = s.Secrets.Encrypt([]byte(cred))
		if err != nil {
			http.Error(w, "encrypt credential failed", http.StatusInternalServerError)
			return
		}
		hint = secrets.Hint(string(cur.AuthType), cred, appID, instID)
	}

	updated, err := s.Store.UpdateGitConnection(r.Context(), store.UpdateGitConnectionParams{
		ID:                  id,
		Name:                req.Name,
		BaseURL:             baseURL,
		APIURL:              apiURL,
		AppID:               appID,
		InstallationID:      instID,
		Username:            username,
		EncryptedCredential: enc,
		CredentialHint:      hint,
	})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a connection with that name already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordChange(r, "connection.updated", updated.Name, map[string]any{"previous_name": cur.Name, "provider": updated.Provider})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.connectionView(updated))
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid connection id", http.StatusBadRequest)
		return
	}
	cur, err := s.Store.GetGitConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	err = s.Store.DeleteGitConnection(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "connection not found", http.StatusNotFound)
	case errors.Is(err, store.ErrConnectionInUse):
		http.Error(w, "remove all repositories using this connection before deleting it", http.StatusConflict)
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
	default:
		s.recordChange(r, "connection.deleted", cur.Name, map[string]any{"provider": cur.Provider})
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) testConnection(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid connection id", http.StatusBadRequest)
		return
	}
	if s.Router == nil {
		http.Error(w, "git connector router is not configured", http.StatusServiceUnavailable)
		return
	}
	rec, err := s.Store.GetGitConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	prov, err := s.Router.ProviderForRecord(rec)
	if err != nil {
		writeTestResult(w, false, "", err.Error(), domain.CapabilitiesFor(rec.Provider))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	summary, err := prov.TestConnection(ctx)
	if err != nil {
		writeTestResult(w, false, "", err.Error(), domain.CapabilitiesFor(rec.Provider))
		return
	}
	writeTestResult(w, true, summary, "", domain.CapabilitiesFor(rec.Provider))
}

func writeTestResult(w http.ResponseWriter, ok bool, summary, errMsg string, caps domain.ProviderCapabilities) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":           ok,
		"summary":      summary,
		"error":        errMsg,
		"capabilities": caps,
	})
}

func (s *Server) listConnectionRepositories(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid connection id", http.StatusBadRequest)
		return
	}
	if s.Router == nil {
		http.Error(w, "git connector router is not configured", http.StatusServiceUnavailable)
		return
	}
	prov, err := s.Router.ProviderForConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	repos, err := prov.ListRepositories(ctx)
	if err != nil {
		http.Error(w, "failed to list remote repositories: "+err.Error(), http.StatusBadGateway)
		return
	}
	if repos == nil {
		repos = []domain.RemoteRepository{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(repos)
}

func (s *Server) listRepositories(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListRepositories(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	hooks, err := s.Store.ListRepositoryWebhooks(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	_, lastRepo, err := s.Store.LastWebhookDeliveries(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]repositoryJSON, len(rows))
	for i, row := range rows {
		out[i] = toRepositoryJSON(row, nil)
		if t, ok := lastRepo[row.ID]; ok {
			out[i].WebhookLastDeliveryAt = &t
		}
		if h, ok := hooks[row.ID]; ok {
			out[i].Webhook = &webhookJSON{Status: h.Status, HookID: h.HookID, Message: h.Message, CheckedAt: h.CheckedAt}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) createRepository(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ConnectionID uuid.UUID `json:"connection_id"`
		FullName     string    `json:"full_name"`
		CloneURL     string    `json:"clone_url"`
		BaseBranch   string    `json:"base_branch"`
		ProjectName  string    `json:"project_name"`
		KeyPrefix    string    `json:"key_prefix"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if req.ConnectionID == uuid.Nil {
		http.Error(w, "connection_id is required", http.StatusBadRequest)
		return
	}
	fullName := strings.TrimSpace(req.FullName)
	if err := domain.ValidateRepoFullName(fullName); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	baseBranch := strings.TrimSpace(req.BaseBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}
	if err := domain.ValidateBaseBranch(baseBranch); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.CloneURL) != "" {
		if _, err := domain.NormalizeConnectionURL(req.CloneURL); err != nil {
			http.Error(w, "invalid clone_url: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	keyPrefix := strings.ToLower(strings.TrimSpace(req.KeyPrefix))
	if keyPrefix != "" && !domain.ValidKeyPrefix(keyPrefix) {
		http.Error(w, "key_prefix must be 2-10 lowercase letters or digits starting with a letter", http.StatusBadRequest)
		return
	}

	conn, err := s.Store.GetGitConnection(r.Context(), req.ConnectionID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}

	// Save-time validation against the provider's capabilities using the repo's
	// .factory/config.yaml when reachable.
	warnings, err := s.validateRepoCapabilities(r.Context(), conn, fullName, baseBranch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	detail, err := s.Store.CreateRepositoryWithProject(r.Context(), store.NewRepository{
		ConnectionID:     req.ConnectionID,
		FullName:         fullName,
		CloneURL:         strings.TrimSpace(req.CloneURL),
		BaseBranch:       baseBranch,
		ProjectName:      strings.TrimSpace(req.ProjectName),
		ProjectKeyPrefix: keyPrefix,
		By:               actorName(r),
	})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "repository or project key prefix already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordChange(r, "repository.created", detail.FullName, repositoryChangeDetail(detail))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(toRepositoryJSON(detail, warnings))
}

func (s *Server) updateRepository(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid repository id", http.StatusBadRequest)
		return
	}
	var req struct {
		ConnectionID uuid.UUID `json:"connection_id"`
		CloneURL     string    `json:"clone_url"`
		BaseBranch   string    `json:"base_branch"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	cur, err := s.Store.GetRepository(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "repository not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	connID := req.ConnectionID
	if connID == uuid.Nil {
		connID = cur.ConnectionID
	}
	conn, err := s.Store.GetGitConnection(r.Context(), connID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	baseBranch := strings.TrimSpace(req.BaseBranch)
	if baseBranch == "" {
		baseBranch = cur.BaseBranch
	}
	if err := domain.ValidateBaseBranch(baseBranch); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.CloneURL) != "" {
		if _, err := domain.NormalizeConnectionURL(req.CloneURL); err != nil {
			http.Error(w, "invalid clone_url: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	warnings, err := s.validateRepoCapabilities(r.Context(), conn, cur.FullName, baseBranch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	detail, err := s.Store.UpdateRepository(r.Context(), store.UpdateRepositoryParams{
		ID:           id,
		ConnectionID: connID,
		CloneURL:     strings.TrimSpace(req.CloneURL),
		BaseBranch:   baseBranch,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.recordChange(r, "repository.updated", detail.FullName, repositoryChangeDetail(detail))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(toRepositoryJSON(detail, warnings))
}

func (s *Server) deleteRepository(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid repository id", http.StatusBadRequest)
		return
	}
	var before store.RepositoryDetail
	if all, err := s.Store.ListRepositories(r.Context()); err == nil {
		for _, d := range all {
			if d.ID == id {
				before = d
				break
			}
		}
	}
	err = s.Store.DeleteRepository(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "repository not found", http.StatusNotFound)
	case errors.Is(err, store.ErrPrimaryRepository):
		http.Error(w, "the repository is the primary of a project that has others: unlink them first", http.StatusConflict)
	case errors.Is(err, store.ErrRepositoryHasIssues):
		http.Error(w, "issues name the repository with a `Repo:` line: change them first", http.StatusConflict)
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
	default:
		s.recordChange(r, "repository.deleted", before.FullName, repositoryChangeDetail(before))
		w.WriteHeader(http.StatusNoContent)
	}
}

// repositoryChangeDetail is what a change record keeps of a repository, so it
// reads after the repository and its project are gone.
func repositoryChangeDetail(d store.RepositoryDetail) map[string]any {
	projects := make([]map[string]any, len(d.Projects))
	for i, p := range d.Projects {
		projects[i] = map[string]any{"key": p.KeyPrefix, "name": p.Name, "primary": p.Primary, "issues": p.IssueCount, "releases": p.ReleaseCount}
	}
	return map[string]any{"repository_id": d.ID, "connection": d.ConnectionName, "projects": projects}
}

// recordChange writes an admin change to the settings_changes table and the
// log, with the signed-in person (D144-D147, D181). A failed write is logged
// and does not fail the change that already happened.
func (s *Server) recordChange(r *http.Request, kind, subject string, detail map[string]any) {
	by := actorName(r)
	s.Log.Info(strings.ReplaceAll(kind, ".", " "), "subject", subject, "by", by)
	if err := s.Store.RecordSettingsChange(r.Context(), kind, subject, by, detail); err != nil {
		s.Log.Error("record settings change", "kind", kind, "subject", subject, "by", by, "error", err)
	}
}

type settingsChangeJSON struct {
	ID        uuid.UUID      `json:"id"`
	Kind      string         `json:"kind"`
	Subject   string         `json:"subject"`
	Actor     string         `json:"actor"`
	Detail    map[string]any `json:"detail"`
	CreatedAt time.Time      `json:"created_at"`
}

// GET /api/settings/changes lists the latest admin changes to connections and
// repositories, newest first.
func (s *Server) listSettingsChanges(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListSettingsChanges(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]settingsChangeJSON, len(rows))
	for i, c := range rows {
		out[i] = settingsChangeJSON{ID: c.ID, Kind: c.Kind, Subject: c.Subject, Actor: c.Actor, Detail: c.Detail, CreatedAt: c.CreatedAt}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// repoUsage is what a repository's .factory/config.yaml uses of its provider.
type repoUsage struct {
	mergeMethod   domain.MergeMethod
	workflowTypes []string
	releaseAgent  bool
	previewChecks bool
}

// readRepoUsage reads the repository's config when it is reachable; a repository
// without one, or one that cannot be read or parsed here, uses nothing.
func (s *Server) readRepoUsage(ctx context.Context, conn store.GitConnectionRecord, fullName, baseBranch string) repoUsage {
	var u repoUsage
	if s.Router == nil {
		return u
	}
	prov, err := s.Router.ProviderForRecord(conn)
	if err != nil {
		return u
	}
	checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, found, err := prov.FileAt(checkCtx, fullName, config.ProjectConfigPath, baseBranch)
	if err != nil || !found {
		return u
	}
	pc, err := config.ParseProject(raw, math.MaxInt)
	if err != nil {
		return u
	}
	u.mergeMethod = pc.Merge.Method
	u.releaseAgent = pc.Release.Agent
	u.previewChecks = len(pc.Stages) > 0 && pc.PreviewChecksMode() != config.PreviewChecksOff
	for issueType := range pc.Workflows {
		u.workflowTypes = append(u.workflowTypes, issueType)
	}
	return u
}

// trackerRelations is what the tracker a project names with a tracker
// connection keeps of issue relations (D213 (1)); nil for a project that takes
// its issues from its primary repository's git host, or whose tracker cannot be
// built here (no connector, a connection to authorize again).
func (s *Server) trackerRelations(ctx context.Context, projectID uuid.UUID) *domain.TrackerRelations {
	tr, err := s.trackerOf(ctx, projectID)
	if err != nil || tracker.IsGitHost(tr.Kind()) {
		return nil
	}
	return &domain.TrackerRelations{Name: string(tr.Kind()), SubIssues: tr.Capabilities().SubIssues}
}

// validateRepoCapabilities checks what the repository's config uses against its
// provider's capabilities and, for each project that links it and takes its
// issues from a tracker connection, against that tracker's issue relations
// (D213 (1)).
func (s *Server) validateRepoCapabilities(ctx context.Context, conn store.GitConnectionRecord, fullName, baseBranch string) ([]string, error) {
	u := s.readRepoUsage(ctx, conn, fullName, baseBranch)
	var trackers []*domain.TrackerRelations // one entry per way the repository's issues are kept
	if projects, err := s.Store.ProjectsForRepo(ctx, fullName); err == nil {
		for _, p := range projects {
			rel := s.trackerRelations(ctx, p.ID)
			if !slices.ContainsFunc(trackers, func(o *domain.TrackerRelations) bool { return (o == nil) == (rel == nil) && (o == nil || *o == *rel) }) {
				trackers = append(trackers, rel)
			}
		}
	}
	if len(trackers) == 0 {
		trackers = []*domain.TrackerRelations{nil}
	}
	var warnings []string
	var errs []error
	for _, rel := range trackers {
		w, err := domain.CheckProjectUsage(conn.Provider, rel, u.mergeMethod, u.workflowTypes, u.releaseAgent)
		for _, m := range w {
			if !slices.Contains(warnings, m) {
				warnings = append(warnings, m)
			}
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if u.previewChecks && !domain.CapabilitiesFor(conn.Provider).PreviewChecks {
		warnings = append(warnings, fmt.Sprintf("%s cannot list open change requests or set commit statuses, so previewChecks has no effect (set it to off to say so)", conn.Provider))
	}
	return warnings, err
}
