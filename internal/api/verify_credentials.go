package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// Verify credentials (M20, D247): the secrets a Verify run's session gets as
// environment variables, per project and target. A person with project
// settings writes and lists them. The secret is write-only: sealed with the
// credentials key (D148) on the way in, only a hint of its end comes back, and
// the session activity opens it at run time (D249).

// verifyCredentialNameRE is the form of an environment variable name the map
// can mention.
var verifyCredentialNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// maxVerifySecret bounds a credential's value.
const maxVerifySecret = 4096

// verifyCredentialJSON never carries the secret, only a hint of its end.
type verifyCredentialJSON struct {
	ID         uuid.UUID `json:"id"`
	Target     string    `json:"target"`
	Name       string    `json:"name"`
	SecretHint string    `json:"secret_hint"`
	CreatedBy  string    `json:"created_by,omitempty"`
	UpdatedBy  string    `json:"updated_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func verifyCredentialView(c store.VerifyCredential) verifyCredentialJSON {
	return verifyCredentialJSON{ID: c.ID, Target: c.Target, Name: c.Name, SecretHint: c.SecretHint,
		CreatedBy: c.CreatedBy, UpdatedBy: c.UpdatedBy, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// cleanVerifySecret checks a credential's value. It keeps the value as given:
// a password may begin or end with a space, but a value of only whitespace, a
// NUL (which no environment can hold) or a very long one is refused.
func cleanVerifySecret(raw string) (string, error) {
	switch {
	case strings.TrimSpace(raw) == "":
		return "", errors.New("secret is required")
	case len(raw) > maxVerifySecret:
		return "", errors.New("secret is longer than 4096 bytes")
	case !utf8.ValidString(raw) || strings.ContainsRune(raw, 0):
		return "", errors.New("secret must be text without NUL characters")
	}
	return raw, nil
}

// verifyHint is the hint shown for a secret: its last four characters.
func verifyHint(secret string) string {
	return secrets.Hint("token", secret, nil, nil)
}

// projectCredential loads the credential the route's {id} names and checks it
// belongs to the route's project; a credential of another project is as good
// as absent.
func (s *Server) projectCredential(w http.ResponseWriter, r *http.Request) (store.VerifyCredential, bool) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return store.VerifyCredential{}, false
	}
	id, idErr := uuid.Parse(r.PathValue("id"))
	if idErr != nil {
		http.Error(w, "invalid credential id", http.StatusBadRequest)
		return store.VerifyCredential{}, false
	}
	var c store.VerifyCredential
	if ok {
		c, err = s.Store.GetVerifyCredential(r.Context(), id)
	}
	if !ok || errors.Is(err, store.ErrNotFound) || (err == nil && c.ProjectID != p.ID) {
		http.Error(w, "verify credential not found", http.StatusNotFound)
		return store.VerifyCredential{}, false
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return store.VerifyCredential{}, false
	}
	return c, true
}

func (s *Server) listVerifyCredentials(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	target := r.URL.Query().Get("target")
	if target != "" && !config.ValidVerifyTargetName(target) {
		http.Error(w, "target is not a target name", http.StatusBadRequest)
		return
	}
	rows, err := s.Store.ListVerifyCredentials(r.Context(), p.ID, target)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]verifyCredentialJSON, len(rows))
	for i, c := range rows {
		out[i] = verifyCredentialView(c)
	}
	writeJSONStatus(w, http.StatusOK, out)
}

func (s *Server) createVerifyCredential(w http.ResponseWriter, r *http.Request) {
	if s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	var req struct {
		Target string `json:"target"`
		Name   string `json:"name"`
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !config.ValidVerifyTargetName(req.Target) {
		http.Error(w, "target must be a target name: lowercase letters, digits and dashes, starting with a letter, at most 40 characters", http.StatusBadRequest)
		return
	}
	if !verifyCredentialNameRE.MatchString(req.Name) {
		http.Error(w, "name must be an environment variable name: capital letters, digits and underscores, starting with a letter, at most 64 characters", http.StatusBadRequest)
		return
	}
	secret, err := cleanVerifySecret(req.Secret)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sealed, err := s.Secrets.Encrypt([]byte(secret))
	if err != nil {
		http.Error(w, "encrypt secret failed", http.StatusInternalServerError)
		return
	}
	rec, err := s.Store.CreateVerifyCredential(r.Context(), store.NewVerifyCredential{ProjectID: p.ID, Target: req.Target, Name: req.Name,
		SealedSecret: sealed, SecretHint: verifyHint(secret), By: actorName(r)})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "the target already has a credential with that name; change its secret instead", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("verify credential created", "project", p.KeyPrefix, "target", rec.Target, "credential", rec.Name, "by", actorName(r))
	writeJSONStatus(w, http.StatusCreated, verifyCredentialView(rec))
}

// updateVerifyCredential replaces a credential's secret. Its target and name
// are what the feature map and the sessions know it by, so they do not change:
// add a new credential and delete the old one.
func (s *Server) updateVerifyCredential(w http.ResponseWriter, r *http.Request) {
	if s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	cur, ok := s.projectCredential(w, r)
	if !ok {
		return
	}
	var req struct {
		Target *string `json:"target"`
		Name   *string `json:"name"`
		Secret *string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if (req.Target != nil && *req.Target != cur.Target) || (req.Name != nil && *req.Name != cur.Name) {
		http.Error(w, "a credential's target and name cannot change; add a new credential and delete this one", http.StatusBadRequest)
		return
	}
	if req.Secret == nil {
		http.Error(w, "secret is required", http.StatusBadRequest)
		return
	}
	secret, err := cleanVerifySecret(*req.Secret)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sealed, err := s.Secrets.Encrypt([]byte(secret))
	if err != nil {
		http.Error(w, "encrypt secret failed", http.StatusInternalServerError)
		return
	}
	rec, err := s.Store.RotateVerifyCredential(r.Context(), cur.ID, sealed, verifyHint(secret), actorName(r))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "verify credential not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("verify credential rotated", "target", rec.Target, "credential", rec.Name, "by", actorName(r))
	writeJSONStatus(w, http.StatusOK, verifyCredentialView(rec))
}

func (s *Server) deleteVerifyCredential(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.projectCredential(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteVerifyCredential(r.Context(), cur.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "verify credential not found", http.StatusNotFound)
			return
		}
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("verify credential deleted", "target", cur.Target, "credential", cur.Name, "by", actorName(r))
	writeJSONStatus(w, http.StatusOK, map[string]any{"deleted": cur.ID})
}
