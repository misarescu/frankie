package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// Driver credentials (D207): what a release driver that reaches a system other
// than the git provider logs in with. Anyone signed in lists them (the
// secret is write-only, only a hint is shown), an administrator writes.

var (
	driverCredentialNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	registryHostRE         = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
)

// driverCredentialJSON never carries the secret, only a hint of its end.
type driverCredentialJSON struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Endpoint   string    `json:"endpoint"`
	Username   string    `json:"username,omitempty"`
	SecretHint string    `json:"secret_hint"`
	CreatedBy  string    `json:"created_by,omitempty"`
	UpdatedBy  string    `json:"updated_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func driverCredentialView(c store.DriverCredential) driverCredentialJSON {
	return driverCredentialJSON{ID: c.ID, Name: c.Name, Kind: c.Kind, Endpoint: c.Endpoint, Username: c.Username,
		SecretHint: c.SecretHint, CreatedBy: c.CreatedBy, UpdatedBy: c.UpdatedBy, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// cleanDriverEndpoint checks the endpoint for the kind: an Argo CD server is
// an http(s) URL with no path beyond "/", a registry a bare host[:port].
func cleanDriverEndpoint(kind drivers.CredentialKind, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	switch kind {
	case drivers.CredentialArgoCD:
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", errors.New("endpoint must be an http(s) URL such as https://argocd.example.com")
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return "", errors.New("endpoint must be the server's address only: no credentials, path, query or fragment")
		}
		return u.Scheme + "://" + u.Host, nil
	default:
		host := strings.ToLower(raw)
		if !registryHostRE.MatchString(host) {
			return "", errors.New("endpoint must be a registry host with an optional port, such as ghcr.io or registry.example.com:5000, with no scheme or path")
		}
		return host, nil
	}
}

func cleanDriverSecret(raw string) (string, error) {
	secret := strings.TrimSpace(raw)
	switch {
	case secret == "":
		return "", errors.New("secret is required")
	case strings.ContainsAny(secret, " \t\r\n"):
		return "", errors.New("secret must not contain whitespace")
	}
	return secret, nil
}

func cleanDriverUsername(kind drivers.CredentialKind, raw string) (string, error) {
	user := strings.TrimSpace(raw)
	switch {
	case kind == drivers.CredentialArgoCD:
		return "", nil // an Argo CD API token needs no user
	case user == "":
		return "", errors.New("username is required for a registry")
	case strings.ContainsAny(user, " \t\r\n:"):
		return "", errors.New("username must not contain whitespace or a colon")
	}
	return user, nil
}

func (s *Server) listDriverCredentials(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.ListDriverCredentials(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]driverCredentialJSON, len(rows))
	for i, c := range rows {
		out[i] = driverCredentialView(c)
	}
	writeJSONStatus(w, http.StatusOK, out)
}

func (s *Server) createDriverCredential(w http.ResponseWriter, r *http.Request) {
	if s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Endpoint string `json:"endpoint"`
		Username string `json:"username"`
		Secret   string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	kind := drivers.CredentialKind(req.Kind)
	if !kind.Valid() {
		http.Error(w, fmt.Sprintf("kind %q is unknown (known: %s, %s)", req.Kind, drivers.CredentialArgoCD, drivers.CredentialRegistry), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	if !driverCredentialNameRE.MatchString(name) {
		http.Error(w, "name must be 1 to 63 lowercase letters, digits or dashes, starting and ending with a letter or digit", http.StatusBadRequest)
		return
	}
	endpoint, err := cleanDriverEndpoint(kind, req.Endpoint)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	username, err := cleanDriverUsername(kind, req.Username)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	secret, err := cleanDriverSecret(req.Secret)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sealed, err := s.Secrets.Encrypt([]byte(secret))
	if err != nil {
		http.Error(w, "encrypt secret failed", http.StatusInternalServerError)
		return
	}
	rec, err := s.Store.CreateDriverCredential(r.Context(), store.NewDriverCredential{Name: name, Kind: req.Kind, Endpoint: endpoint,
		Username: username, SealedSecret: sealed, SecretHint: secrets.Hint("token", secret, nil, nil), By: actorName(r)})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a driver credential with that name already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("driver credential created", "credential", rec.Name, "kind", rec.Kind, "by", actorName(r))
	writeJSONStatus(w, http.StatusCreated, driverCredentialView(rec))
}

func (s *Server) updateDriverCredential(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid credential id", http.StatusBadRequest)
		return
	}
	cur, err := s.Store.GetDriverCredential(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "driver credential not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	// Absent fields keep what is stored; the secret in particular is never required again.
	var req struct {
		Name     *string `json:"name"`
		Kind     *string `json:"kind"`
		Endpoint *string `json:"endpoint"`
		Username *string `json:"username"`
		Secret   *string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if req.Kind != nil && *req.Kind != cur.Kind {
		http.Error(w, "a credential's kind cannot change; add a new credential", http.StatusBadRequest)
		return
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != cur.Name {
		http.Error(w, "a credential's name cannot change, because stages name it; add a new credential", http.StatusBadRequest)
		return
	}
	kind := drivers.CredentialKind(cur.Kind)
	endpoint := cur.Endpoint
	if req.Endpoint != nil {
		if endpoint, err = cleanDriverEndpoint(kind, *req.Endpoint); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	username := cur.Username
	if req.Username != nil {
		username = *req.Username
	}
	if username, err = cleanDriverUsername(kind, username); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in := store.UpdateDriverCredential{ID: id, Endpoint: endpoint, Username: username, By: actorName(r)}
	if req.Secret != nil {
		secret, err := cleanDriverSecret(*req.Secret)
		if err != nil {
			http.Error(w, strings.Replace(err.Error(), "is required", "when given, must not be empty; leave it out to keep the stored one", 1), http.StatusBadRequest)
			return
		}
		if s.Secrets == nil {
			http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
			return
		}
		if in.SealedSecret, err = s.Secrets.Encrypt([]byte(secret)); err != nil {
			http.Error(w, "encrypt secret failed", http.StatusInternalServerError)
			return
		}
		in.SecretHint = secrets.Hint("token", secret, nil, nil)
	}
	rec, err := s.Store.UpdateDriverCredential(r.Context(), in)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "driver credential not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("driver credential updated", "credential", rec.Name, "kind", rec.Kind, "secretReplaced", in.SealedSecret != nil, "by", actorName(r))
	writeJSONStatus(w, http.StatusOK, driverCredentialView(rec))
}

func (s *Server) deleteDriverCredential(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid credential id", http.StatusBadRequest)
		return
	}
	cur, err := s.Store.GetDriverCredential(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "driver credential not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if err := s.Store.DeleteDriverCredential(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "driver credential not found", http.StatusNotFound)
			return
		}
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("driver credential deleted", "credential", cur.Name, "kind", cur.Kind, "by", actorName(r))
	writeJSONStatus(w, http.StatusOK, map[string]any{"deleted": cur.ID})
}
