package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/webhookreg"
)

// webhookResponse is what rotating a secret or registering webhooks answers (D155).
type webhookResponse struct {
	// DeliveryURL is where the provider delivers; empty until webhooks.publicURL is set.
	DeliveryURL string `json:"delivery_url,omitempty"`
	// Secret is the new secret, shown once; absent when registering.
	Secret       string                  `json:"secret,omitempty"`
	Repositories []webhookreg.RepoResult `json:"repositories"`
	// RegisterError says why the hooks were not registered.
	RegisterError string `json:"register_error,omitempty"`
}

// webhookConnection loads the connection of the request's path, answering the error itself.
func (s *Server) webhookConnection(w http.ResponseWriter, r *http.Request) (store.GitConnectionRecord, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid connection id", http.StatusBadRequest)
		return store.GitConnectionRecord{}, false
	}
	if s.Webhooks == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return store.GitConnectionRecord{}, false
	}
	rec, err := s.Store.GetGitConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "connection not found", http.StatusNotFound)
		return store.GitConnectionRecord{}, false
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return store.GitConnectionRecord{}, false
	}
	if !webhookreg.Supported(rec) {
		http.Error(w, "webhooks are supported for GitHub and GitLab connections only", http.StatusUnprocessableEntity)
		return store.GitConnectionRecord{}, false
	}
	return rec, true
}

// rotateWebhookSecret generates a new secret for the connection, stores it
// encrypted and returns it once. When Frankie can register the connection's
// hooks (webhooks.publicURL set, not a GitHub App) it registers them with
// the new secret too, and the response lists the result per repository.
func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.webhookConnection(w, r)
	if !ok {
		return
	}
	rot, err := s.Webhooks.Rotate(r.Context(), rec)
	if err != nil {
		s.Log.Error("rotate webhook secret", "connection", rec.Name, "error", err)
		http.Error(w, "rotate webhook secret failed", http.StatusInternalServerError)
		return
	}
	s.Log.Info("webhook secret rotated", "connection", rec.Name, "by", actorName(r))
	writeWebhookResponse(w, webhookResponse{DeliveryURL: s.Webhooks.DeliveryURL(rec.ID), Secret: rot.Secret,
		Repositories: rot.Repositories, RegisterError: rot.RegisterError})
}

// registerWebhooks creates or updates the webhook of each repository of the
// connection with the connection's own credential. A repository the
// credential cannot register is that repository's error in the answer.
func (s *Server) registerWebhooks(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.webhookConnection(w, r)
	if !ok {
		return
	}
	res, err := s.Webhooks.Register(r.Context(), rec)
	switch {
	case errors.Is(err, webhookreg.ErrNoPublicURL):
		http.Error(w, "webhooks.publicURL is not configured, so there is no URL to register", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.Log.Info("webhooks registered", "connection", rec.Name, "by", actorName(r))
	writeWebhookResponse(w, webhookResponse{DeliveryURL: s.Webhooks.DeliveryURL(rec.ID), Repositories: res})
}

func writeWebhookResponse(w http.ResponseWriter, resp webhookResponse) {
	if resp.Repositories == nil {
		resp.Repositories = []webhookreg.RepoResult{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}
