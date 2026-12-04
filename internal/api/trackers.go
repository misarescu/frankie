package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
	"github.com/misarescu/frankie/internal/webhookreg"
)

// Issue tracker connections, their OAuth apps and a project's tracker (M19,
// D213, D232, D237). Everything here is for deployment administrators, as git
// connections are (D187): a connection's tokens reach issues of every project
// that names it, and naming one exposes that tracker to the project's members.

// trackerOAuthCallbackPath is where a tracker's consent page returns (D232).
const trackerOAuthCallbackPath = "/api/trackers/oauth/callback"

// trackerKinds are the kinds a tracker connection can be.
var trackerKinds = []tracker.Kind{tracker.KindJira, tracker.KindLinear}

const (
	maxTrackerNameLen   = 100
	maxTrackerFilterLen = 4000
	trackerCallTimeout  = 20 * time.Second
)

type trackerJSON struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Kind           string    `json:"kind"`
	Auth           string    `json:"auth"`
	BaseURL        string    `json:"base_url,omitempty"`
	Username       string    `json:"username,omitempty"`
	CredentialHint string    `json:"credential_hint"`
	// Authorized is whether a credential is stored: false for an OAuth
	// connection nobody has connected yet.
	Authorized bool `json:"authorized"`
	// ActsAs is who the credential acts as, as the last test or connect said.
	ActsAs       string `json:"acts_as,omitempty"`
	NeedsReauth  bool   `json:"needs_reauth"`
	ProjectCount int    `json:"project_count"`
	// OAuthApp is whether the kind has an OAuth app registered, so Connect works.
	OAuthApp bool `json:"oauth_app"`
	// Connector is whether the control plane has a connector for the kind.
	Connector        bool       `json:"connector"`
	WebhookSecretSet bool       `json:"webhook_secret_set"`
	// WebhookAppManaged: the webhook is set on the tracker's OAuth app by an
	// administrator (Linear with OAuth), not registered by Frankie (D241).
	WebhookAppManaged bool `json:"webhook_app_managed"`
	WebhookExpiresAt *time.Time `json:"webhook_expires_at,omitempty"`
	WebhookError     string     `json:"webhook_error,omitempty"`
	// WebhookURL is where the tracker delivers; empty until webhooks.publicURL
	// is set, and then registering is not possible (D238).
	WebhookURL string `json:"webhook_url,omitempty"`
	// WebhookLastDeliveryAt is when a delivery that reported something Frankie
	// uses was last accepted, within the last 7 days.
	WebhookLastDeliveryAt *time.Time `json:"webhook_last_delivery_at,omitempty"`
	CreatedBy             string     `json:"created_by,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

func (s *Server) trackerView(r store.TrackerConnectionRecord, apps map[string]bool) trackerJSON {
	_, hasConnector := s.TrackerConns.Connectors[tracker.Kind(r.Kind)]
	return trackerJSON{ID: r.ID, Name: r.Name, Kind: r.Kind, Auth: r.AuthType, BaseURL: r.BaseURL, Username: r.Username,
		CredentialHint: r.CredentialHint, Authorized: r.Authorized(), ActsAs: r.ActsAs, NeedsReauth: r.NeedsReauth,
		ProjectCount: r.ProjectCount, OAuthApp: apps[r.Kind], Connector: hasConnector,
		WebhookSecretSet: len(r.SealedWebhookSecret) > 0, WebhookAppManaged: webhookreg.AppManaged(r), WebhookExpiresAt: r.WebhookExpiresAt, WebhookError: r.WebhookError,
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// trackersReady answers 503 when the control plane has no tracker service,
// which needs the credentials key.
func (s *Server) trackersReady(w http.ResponseWriter) bool {
	if s.TrackerConns == nil || s.Secrets == nil {
		http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *Server) oauthAppKinds(ctx context.Context) (map[string]bool, error) {
	apps, err := s.Store.ListTrackerOAuthApps(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(apps))
	for _, a := range apps {
		out[a.Kind] = true
	}
	return out, nil
}

// GET /api/trackers
func (s *Server) listTrackers(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	rows, err := s.Store.ListTrackerConnections(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	apps, err := s.oauthAppKinds(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	last, err := s.Store.LastTrackerWebhookDeliveries(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]trackerJSON, len(rows))
	for i, c := range rows {
		out[i] = s.trackerView(c, apps)
		if s.TrackerWebhooks != nil {
			out[i].WebhookURL = s.TrackerWebhooks.DeliveryURL(c.ID)
		}
		if t, ok := last[c.ID]; ok {
			out[i].WebhookLastDeliveryAt = &t
		}
	}
	writeJSON(w, out)
}

func validTrackerKind(k string) bool {
	for _, v := range trackerKinds {
		if string(v) == k {
			return true
		}
	}
	return false
}

// trackerFields validates what a person enters for a connection of kind and
// auth, and returns the Jira site normalized. credential is the token or key.
func trackerFields(kind, auth, baseURL, username, credential string, creating bool) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	switch kind {
	case string(tracker.KindLinear):
		if baseURL != "" || username != "" {
			return "", errors.New("a Linear connection takes no site URL or email")
		}
	case string(tracker.KindJira):
		if baseURL == "" {
			if auth == "token" {
				return "", errors.New("base_url is required: the Jira site, https://<site>.atlassian.net")
			}
		} else {
			u, err := domain.NormalizeConnectionURL(baseURL)
			if err != nil {
				return "", errors.New("invalid base_url: " + err.Error())
			}
			baseURL = u
		}
		if auth == "token" && username == "" {
			return "", errors.New("username is required: the email of the Jira account the API token belongs to")
		}
		if auth == "oauth" && username != "" {
			return "", errors.New("an OAuth connection takes no email")
		}
	}
	if auth == "oauth" && credential != "" {
		return "", errors.New("an OAuth connection takes no token: connect it from its page")
	}
	if auth == "token" && creating && credential == "" {
		return "", errors.New("credential is required")
	}
	return baseURL, nil
}

// POST /api/trackers
func (s *Server) createTracker(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	var req struct {
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		Auth       string `json:"auth"`
		BaseURL    string `json:"base_url"`
		Username   string `json:"username"`
		Credential string `json:"credential"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	switch {
	case !validTrackerKind(req.Kind):
		http.Error(w, "kind must be jira or linear", http.StatusBadRequest)
		return
	case req.Auth != "token" && req.Auth != "oauth":
		http.Error(w, "auth must be token or oauth", http.StatusBadRequest)
		return
	case name == "" || len(name) > maxTrackerNameLen:
		http.Error(w, "name is required and at most 100 characters", http.StatusBadRequest)
		return
	}
	cred := strings.TrimSpace(req.Credential)
	username := strings.TrimSpace(req.Username)
	baseURL, err := trackerFields(req.Kind, req.Auth, req.BaseURL, username, cred, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var sealed []byte
	var hint string
	if cred != "" {
		if sealed, hint, err = s.TrackerConns.Seal(cred); err != nil {
			http.Error(w, "encrypt credential failed", http.StatusInternalServerError)
			return
		}
	}
	rec, err := s.Store.CreateTrackerConnection(r.Context(), store.NewTrackerConnection{Name: name, Kind: req.Kind, BaseURL: baseURL,
		AuthType: req.Auth, Username: username, SealedCredential: sealed, CredentialHint: hint, CreatedBy: actorName(r)})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a tracker connection with that name already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "tracker.created", rec.Name, map[string]any{"kind": rec.Kind, "auth": rec.AuthType})
	apps, _ := s.oauthAppKinds(r.Context())
	writeJSONStatus(w, http.StatusCreated, s.trackerView(rec, apps))
}

func trackerID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid tracker connection id", http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

// PATCH /api/trackers/{id}
func (s *Server) updateTracker(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	cur, err := s.Store.GetTrackerConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	var req struct {
		Name       *string `json:"name"`
		BaseURL    *string `json:"base_url"`
		Username   *string `json:"username"`
		Credential string  `json:"credential"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name, baseURL, username := cur.Name, cur.BaseURL, cur.Username
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if name == "" || len(name) > maxTrackerNameLen {
			http.Error(w, "name is required and at most 100 characters", http.StatusBadRequest)
			return
		}
	}
	if req.BaseURL != nil {
		baseURL = *req.BaseURL
	}
	if req.Username != nil {
		username = strings.TrimSpace(*req.Username)
	}
	cred := strings.TrimSpace(req.Credential)
	if baseURL, err = trackerFields(cur.Kind, cur.AuthType, baseURL, username, cred, false); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A site changed under a connection that is authorized would leave the
	// grant's cloud id pointing at the old one.
	if cur.AuthType == "oauth" && baseURL != cur.BaseURL && cur.Authorized() {
		http.Error(w, "the site of an authorized OAuth connection is set by the grant: connect it again instead", http.StatusBadRequest)
		return
	}
	rec, err := s.Store.UpdateTrackerConnection(r.Context(), id, name, baseURL, username)
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "a tracker connection with that name already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	rotated := false
	if cred != "" {
		sealed, hint, err := s.TrackerConns.Seal(cred)
		if err != nil {
			http.Error(w, "encrypt credential failed", http.StatusInternalServerError)
			return
		}
		if rec, err = s.Store.SetTrackerCredential(r.Context(), id, sealed, hint); err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		rotated = true
	}
	s.recordChange(r, "tracker.updated", rec.Name, map[string]any{"previous_name": cur.Name, "kind": rec.Kind, "credential_rotated": rotated})
	apps, _ := s.oauthAppKinds(r.Context())
	writeJSON(w, s.trackerView(rec, apps))
}

// DELETE /api/trackers/{id}
func (s *Server) deleteTracker(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	cur, err := s.Store.GetTrackerConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	err = s.Store.DeleteTrackerConnection(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "tracker connection not found", http.StatusNotFound)
	case errors.Is(err, store.ErrTrackerConnectionInUse):
		names := []string{}
		if ps, perr := s.Store.ListProjectsOfTrackerConnection(r.Context(), id); perr == nil {
			for _, p := range ps {
				names = append(names, p.Name)
			}
		}
		http.Error(w, "projects still use this tracker connection ("+strings.Join(names, ", ")+"): move them to another tracker first", http.StatusConflict)
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
	default:
		s.recordChange(r, "tracker.deleted", cur.Name, map[string]any{"kind": cur.Kind, "auth": cur.AuthType})
		w.WriteHeader(http.StatusNoContent)
	}
}

// POST /api/trackers/{id}/test
func (s *Server) testTracker(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), trackerCallTimeout)
	defer cancel()
	who, err := s.TrackerConns.Test(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "tracker connection not found", http.StatusNotFound)
	case err != nil:
		writeJSON(w, map[string]any{"ok": false, "summary": "", "error": trackerErrorText(err)})
	default:
		writeJSON(w, map[string]any{"ok": true, "summary": who, "error": ""})
	}
}

// trackerWebhookResponse is what registering a tracker connection's webhooks
// answers (D238): where the tracker delivers and what each scope did.
type trackerWebhookResponse struct {
	DeliveryURL string                          `json:"delivery_url"`
	Scopes      []webhookreg.TrackerScopeResult `json:"scopes"`
}

// POST /api/trackers/{id}/webhooks/register creates or updates the webhook of
// each scope the connection's projects take issues from, with the connection's
// own credential. A scope the tracker refuses is that scope's result; the
// connection's webhook state (expiry, error) is updated either way.
func (s *Server) registerTrackerWebhooks(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	if s.TrackerWebhooks == nil {
		http.Error(w, "webhook registration is not configured on this control plane", http.StatusServiceUnavailable)
		return
	}
	rec, err := s.Store.GetTrackerConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := s.TrackerWebhooks.Register(ctx, rec)
	switch {
	case errors.Is(err, webhookreg.ErrNoPublicURL):
		http.Error(w, "webhooks.publicURL is not configured, so there is no URL to register", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, trackerErrorText(err), http.StatusBadGateway)
		return
	}
	s.recordChange(r, "tracker_webhooks.registered", rec.Name, nil)
	if res == nil {
		res = []webhookreg.TrackerScopeResult{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, trackerWebhookResponse{DeliveryURL: s.TrackerWebhooks.DeliveryURL(rec.ID), Scopes: res})
}

// maxWebhookSecretLen bounds a pasted signing secret.
const maxWebhookSecretLen = 500

// PUT /api/trackers/{id}/webhook-secret {secret} keeps the signing secret an
// administrator copied from the tracker's OAuth app, which signs the deliveries
// of an app-managed connection (D241). The secret is sealed and never returned;
// a connection whose webhook Frankie registers has a secret of its own.
func (s *Server) setTrackerWebhookSecret(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	rec, err := s.Store.GetTrackerConnection(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	var req struct {
		Secret string `json:"secret"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	secret := strings.TrimSpace(req.Secret)
	switch {
	case !webhookreg.AppManaged(rec):
		http.Error(w, "this connection's webhook secret is generated by Frankie when it registers the webhook", http.StatusConflict)
		return
	case secret == "":
		http.Error(w, "secret is required: the signing secret Linear shows for the OAuth app's webhook", http.StatusBadRequest)
		return
	case len(secret) > maxWebhookSecretLen || strings.ContainsAny(secret, " \t\r\n"):
		http.Error(w, "that is not a signing secret", http.StatusBadRequest)
		return
	}
	sealed, err := s.Secrets.Encrypt([]byte(secret))
	if err != nil {
		http.Error(w, "could not seal the secret", http.StatusInternalServerError)
		return
	}
	if err := s.Store.SetTrackerWebhookSecret(r.Context(), id, sealed); errors.Is(err, store.ErrNotFound) {
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	} else if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "tracker_webhook_secret.set", rec.Name, map[string]any{"kind": rec.Kind})
	w.WriteHeader(http.StatusNoContent)
}

// trackerErrorText is what a person reads of a failed call to a tracker.
func trackerErrorText(err error) string {
	switch {
	case errors.Is(err, trackerconn.ErrNeedsReauth):
		return "the connection must be authorized again: use Connect"
	case errors.Is(err, trackerconn.ErrNotAuthorized):
		return "the connection has not been authorized yet: use Connect"
	case errors.Is(err, trackerconn.ErrNoConnector):
		return "this control plane has no connector for the tracker kind"
	}
	return err.Error()
}

type scopeJSON struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// GET /api/trackers/{id}/scopes
func (s *Server) listTrackerScopes(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	id, ok := trackerID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), trackerCallTimeout)
	defer cancel()
	scopes, err := s.TrackerConns.Scopes(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "tracker connection not found", http.StatusNotFound)
		return
	case errors.Is(err, trackerconn.ErrNeedsReauth), errors.Is(err, trackerconn.ErrNotAuthorized):
		http.Error(w, trackerErrorText(err), http.StatusConflict)
		return
	case errors.Is(err, trackerconn.ErrNoConnector):
		http.Error(w, trackerErrorText(err), http.StatusServiceUnavailable)
		return
	case err != nil:
		http.Error(w, "could not list the tracker's scopes: "+err.Error(), http.StatusBadGateway)
		return
	}
	out := make([]scopeJSON, len(scopes))
	for i, sc := range scopes {
		out[i] = scopeJSON{Key: sc.Key, Name: sc.Name}
	}
	writeJSON(w, out)
}

type trackerOAuthAppJSON struct {
	Kind string `json:"kind"`
	// Registered is whether an app is stored; its secret is never returned.
	Registered bool   `json:"registered"`
	ClientID   string `json:"client_id,omitempty"`
	// CallbackURL is what the app's redirect URL must be set to at the tracker.
	CallbackURL string     `json:"callback_url"`
	UpdatedBy   string     `json:"updated_by,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

func (s *Server) oauthAppView(r *http.Request, kind string, app *store.TrackerOAuthApp) trackerOAuthAppJSON {
	out := trackerOAuthAppJSON{Kind: kind, CallbackURL: s.publicBaseURL(r) + trackerOAuthCallbackPath}
	if app != nil {
		out.Registered, out.ClientID, out.UpdatedBy, out.UpdatedAt = true, app.ClientID, app.CreatedBy, &app.UpdatedAt
	}
	return out
}

// GET /api/tracker-oauth-apps lists both kinds, registered or not.
func (s *Server) listTrackerOAuthApps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.Store.ListTrackerOAuthApps(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	byKind := map[string]*store.TrackerOAuthApp{}
	for i := range apps {
		byKind[apps[i].Kind] = &apps[i]
	}
	out := make([]trackerOAuthAppJSON, 0, len(trackerKinds))
	for _, k := range trackerKinds {
		out = append(out, s.oauthAppView(r, string(k), byKind[string(k)]))
	}
	writeJSON(w, out)
}

func oauthAppKind(w http.ResponseWriter, r *http.Request) (string, bool) {
	kind := r.PathValue("kind")
	if !validTrackerKind(kind) {
		http.Error(w, "kind must be jira or linear", http.StatusNotFound)
		return "", false
	}
	return kind, true
}

// GET /api/tracker-oauth-apps/{kind}
func (s *Server) getTrackerOAuthApp(w http.ResponseWriter, r *http.Request) {
	kind, ok := oauthAppKind(w, r)
	if !ok {
		return
	}
	app, err := s.Store.GetTrackerOAuthApp(r.Context(), kind)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, s.oauthAppView(r, kind, nil))
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, s.oauthAppView(r, kind, &app))
}

// PUT /api/tracker-oauth-apps/{kind}: the secret is optional once an app
// exists, to change only the client id.
func (s *Server) putTrackerOAuthApp(w http.ResponseWriter, r *http.Request) {
	if !s.trackersReady(w) {
		return
	}
	kind, ok := oauthAppKind(w, r)
	if !ok {
		return
	}
	var req struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	clientID, secret := strings.TrimSpace(req.ClientID), strings.TrimSpace(req.ClientSecret)
	if clientID == "" {
		http.Error(w, "client_id is required", http.StatusBadRequest)
		return
	}
	var sealed []byte
	if secret != "" {
		var err error
		if sealed, _, err = s.TrackerConns.Seal(secret); err != nil {
			http.Error(w, "encrypt client secret failed", http.StatusInternalServerError)
			return
		}
	} else {
		cur, err := s.Store.GetTrackerOAuthApp(r.Context(), kind)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "client_secret is required", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		sealed = cur.SealedClientSecret
	}
	app, err := s.Store.UpsertTrackerOAuthApp(r.Context(), kind, clientID, sealed, actorName(r))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "tracker_oauth_app.saved", kind, map[string]any{"secret_replaced": secret != ""})
	writeJSON(w, s.oauthAppView(r, kind, &app))
}

// DELETE /api/tracker-oauth-apps/{kind}
func (s *Server) deleteTrackerOAuthApp(w http.ResponseWriter, r *http.Request) {
	kind, ok := oauthAppKind(w, r)
	if !ok {
		return
	}
	err := s.Store.DeleteTrackerOAuthApp(r.Context(), kind)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "no OAuth app is registered for "+kind, http.StatusNotFound)
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
	default:
		s.recordChange(r, "tracker_oauth_app.deleted", kind, nil)
		w.WriteHeader(http.StatusNoContent)
	}
}

// trackersPage is where the OAuth flow ends, with ?connected=<id> or ?error=<code>.
const trackersPage = "/settings/trackers"

func redirectTrackers(w http.ResponseWriter, r *http.Request, key, value string) {
	http.Redirect(w, r, trackersPage+"?"+url.Values{key: {value}}.Encode(), http.StatusFound)
}

// GET /api/trackers/{id}/oauth/start sends the browser to the tracker's
// consent page (D232). It is a navigation, so it ends in a redirect to the
// Trackers page, with ?error=<code> when it cannot start.
func (s *Server) startTrackerOAuth(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	actor, ok := actorFromContext(r.Context())
	switch {
	case err != nil:
		http.Error(w, "invalid tracker connection id", http.StatusBadRequest)
		return
	case !ok || !actor.ViaSession:
		http.Error(w, "connecting a tracker requires a browser session", http.StatusForbidden)
		return
	case !s.trackersReadyRedirect(w, r):
		return
	}
	target, err := s.TrackerConns.AuthorizeURL(r.Context(), id, actor.User.ID, s.publicBaseURL(r)+trackerOAuthCallbackPath)
	switch {
	case errors.Is(err, store.ErrNotFound):
		redirectTrackers(w, r, "error", "not_found")
	case errors.Is(err, trackerconn.ErrNoOAuthApp):
		redirectTrackers(w, r, "error", "no_oauth_app")
	case errors.Is(err, trackerconn.ErrNotOAuth):
		redirectTrackers(w, r, "error", "not_oauth")
	case errors.Is(err, trackerconn.ErrNoConnector):
		redirectTrackers(w, r, "error", "no_connector")
	case err != nil:
		s.Log.Warn("tracker oauth start failed", "connection", id, "error", err)
		redirectTrackers(w, r, "error", "start_failed")
	default:
		http.Redirect(w, r, target, http.StatusFound)
	}
}

func (s *Server) trackersReadyRedirect(w http.ResponseWriter, r *http.Request) bool {
	if s.TrackerConns == nil || s.Secrets == nil {
		redirectTrackers(w, r, "error", "not_configured")
		return false
	}
	return true
}

// GET /api/trackers/oauth/callback?code&state completes the authorization and
// returns to the Trackers page (D232). It is an ordinary route behind the
// session: the cookie rides the top-level redirect from the tracker, and the
// state must be the one this person started.
func (s *Server) trackerOAuthCallback(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.authenticate(r)
	if !ok || !actor.ViaSession {
		http.Redirect(w, r, "/login?error=session_required", http.StatusFound)
		return
	}
	if !actor.User.Admin {
		redirectTrackers(w, r, "error", "forbidden")
		return
	}
	if !s.trackersReadyRedirect(w, r) {
		return
	}
	q := r.URL.Query()
	state, code := q.Get("state"), strings.TrimSpace(q.Get("code"))
	if e := q.Get("error"); e != "" {
		// The person declined, or the tracker refused the app. Spend the state.
		_, _ = s.Store.ConsumeTrackerOAuthState(r.Context(), state, time.Now())
		redirectTrackers(w, r, "error", "denied")
		return
	}
	if code == "" || state == "" {
		redirectTrackers(w, r, "error", "missing_code")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id, err := s.TrackerConns.Complete(ctx, state, actor.User.ID, code, s.publicBaseURL(r)+trackerOAuthCallbackPath)
	switch {
	case errors.Is(err, trackerconn.ErrBadState):
		redirectTrackers(w, r, "error", "invalid_state")
	case err != nil:
		s.Log.Warn("tracker oauth callback failed", "error", err)
		redirectTrackers(w, r, "error", "exchange_failed")
	default:
		if rec, gerr := s.Store.GetTrackerConnection(r.Context(), id); gerr == nil {
			s.recordChange(r, "tracker.connected", rec.Name, map[string]any{"kind": rec.Kind, "acts_as": rec.ActsAs})
		}
		redirectTrackers(w, r, "connected", id.String())
	}
}

type projectTrackerJSON struct {
	// ConnectionID is null when the project takes its issues from its primary
	// repository's git host.
	ConnectionID   *uuid.UUID `json:"connection_id"`
	ConnectionName string     `json:"connection_name,omitempty"`
	Kind           string     `json:"kind,omitempty"`
	Scope          string     `json:"scope"`
	Filter         string     `json:"filter"`
	// HostProvider is the git host of the primary repository, the tracker when
	// ConnectionID is null.
	HostProvider domain.GitProviderKind `json:"host_provider,omitempty"`
	// IssueCount says how many issues the project has: with any, it cannot move
	// to another tracker or scope (D231).
	IssueCount int64 `json:"issue_count"`
}

func (s *Server) projectTrackerView(ctx context.Context, p domain.Project) (projectTrackerJSON, error) {
	pt, err := s.Store.GetProjectTracker(ctx, p.ID)
	if err != nil {
		return projectTrackerJSON{}, err
	}
	out := projectTrackerJSON{ConnectionID: pt.ConnectionID, Scope: pt.Scope, Filter: pt.Filter}
	if pt.ConnectionID != nil {
		c, err := s.Store.GetTrackerConnection(ctx, *pt.ConnectionID)
		if err != nil {
			return projectTrackerJSON{}, err
		}
		out.ConnectionName, out.Kind = c.Name, c.Kind
	}
	if repos, err := s.Store.ListProjectRepos(ctx, p.ID); err == nil {
		for _, repo := range repos {
			if repo.Primary {
				out.HostProvider = repo.Provider
				break
			}
		}
	}
	if out.IssueCount, err = s.Store.CountProjectIssues(ctx, p.ID); err != nil {
		return projectTrackerJSON{}, err
	}
	return out, nil
}

// GET /api/projects/{project}/tracker
func (s *Server) getProjectTracker(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	out, err := s.projectTrackerView(r.Context(), p)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}

// validateTrackerFilter checks a filter's shape where it can be checked
// without the tracker: a Linear IssueFilter is a JSON object.
func validateTrackerFilter(kind, filter string) error {
	if len(filter) > maxTrackerFilterLen {
		return errors.New("filter is too long")
	}
	if filter != "" && kind == string(tracker.KindLinear) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(filter), &m); err != nil {
			return errors.New("a Linear filter is a JSON object (an IssueFilter)")
		}
	}
	return nil
}

// PUT /api/projects/{project}/tracker
func (s *Server) putProjectTracker(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ConnectionID *uuid.UUID `json:"connection_id"`
		Scope        string     `json:"scope"`
		Filter       string     `json:"filter"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	scope, filter := strings.TrimSpace(req.Scope), strings.TrimSpace(req.Filter)
	in := store.ProjectTracker{ConnectionID: req.ConnectionID, Scope: scope, Filter: filter}
	if req.ConnectionID == nil {
		if scope != "" || filter != "" {
			http.Error(w, "a scope or filter needs a tracker connection", http.StatusBadRequest)
			return
		}
	} else {
		if s.TrackerConns == nil {
			http.Error(w, "credentials encryption key is not configured on this control plane", http.StatusServiceUnavailable)
			return
		}
		conn, err := s.Store.GetTrackerConnection(r.Context(), *req.ConnectionID)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "tracker connection not found", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if scope == "" {
			http.Error(w, "scope is required: the Jira project or Linear team to take issues from", http.StatusBadRequest)
			return
		}
		if err := validateTrackerFilter(conn.Kind, filter); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if code, msg := s.checkTrackerScope(r.Context(), conn, &in); code != 0 {
			http.Error(w, msg, code)
			return
		}
		if err := s.checkConfigAgainstTracker(r.Context(), p, conn, in.Scope); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	before, err := s.Store.GetProjectTracker(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	_, err = s.Store.SetProjectTracker(r.Context(), p.ID, in, actorName(r))
	switch {
	case errors.Is(err, store.ErrTrackerScopeTaken):
		http.Error(w, "another project already takes issues from that scope of the connection ("+reasonAfter(err)+"): a connection and scope belong to one project", http.StatusConflict)
		return
	case errors.Is(err, store.ErrTrackerSwitchWithIssues):
		http.Error(w, "the project already has issues, and its keys would clash with the other tracker's numbering: only the filter can change", http.StatusConflict)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "tracker connection not found", http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "project.tracker_changed", p.Name, map[string]any{"project": p.KeyPrefix, "from_connection": before.ConnectionID,
		"from_scope": before.Scope, "to_connection": in.ConnectionID, "to_scope": in.Scope})
	out, err := s.projectTrackerView(r.Context(), p)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}

// checkConfigAgainstTracker checks what the project's primary repository's
// config uses of issue relations against the tracker the project would take its
// issues from, as linking the repository checks it against the git host (D213
// (1), D234 (7)). A config or tracker that cannot be read here checks nothing.
func (s *Server) checkConfigAgainstTracker(ctx context.Context, p domain.Project, conn store.TrackerConnectionRecord, scope string) error {
	connection, err := s.TrackerConns.Connection(ctx, conn.ID)
	if err != nil {
		return nil
	}
	c, err := s.TrackerConns.Connector(connection.Kind)
	if err != nil {
		return nil
	}
	tr, err := c.Tracker(connection, scope)
	if err != nil || tr == nil {
		return nil
	}
	repos, err := s.Store.ListProjectRepos(ctx, p.ID)
	if err != nil {
		return nil
	}
	for _, repo := range repos {
		if !repo.Primary {
			continue
		}
		gc, err := s.Store.GetGitConnection(ctx, repo.ConnectionID)
		if err != nil {
			return nil
		}
		u := s.readRepoUsage(ctx, gc, repo.FullName, repo.BaseBranch)
		_, err = domain.CheckProjectUsage(repo.Provider, &domain.TrackerRelations{Name: string(tr.Kind()), SubIssues: tr.Capabilities().SubIssues},
			u.mergeMethod, u.workflowTypes, u.releaseAgent)
		return err
	}
	return nil
}

// reasonAfter is the text a store error adds after its sentinel ("... by Name").
func reasonAfter(err error) string {
	msg := err.Error()
	if _, after, ok := strings.Cut(msg, "by "); ok {
		return "project " + after
	}
	return "another project"
}

// checkTrackerScope validates in.Scope against the scopes the connection can
// read, where the kind's connector is registered, and sets it to the key as the
// tracker spells it. It returns an HTTP status and message, or 0.
func (s *Server) checkTrackerScope(ctx context.Context, conn store.TrackerConnectionRecord, in *store.ProjectTracker) (int, string) {
	if _, err := s.TrackerConns.Connector(tracker.Kind(conn.Kind)); err != nil {
		return 0, "" // no connector here to ask: nothing to check against
	}
	cctx, cancel := context.WithTimeout(ctx, trackerCallTimeout)
	defer cancel()
	scopes, err := s.TrackerConns.Scopes(cctx, conn.ID)
	switch {
	case errors.Is(err, trackerconn.ErrNeedsReauth), errors.Is(err, trackerconn.ErrNotAuthorized):
		return http.StatusConflict, trackerErrorText(err)
	case err != nil:
		return http.StatusBadGateway, "could not list the tracker's scopes: " + err.Error()
	}
	for _, sc := range scopes {
		if strings.EqualFold(sc.Key, in.Scope) {
			in.Scope = sc.Key
			return 0, ""
		}
	}
	return http.StatusBadRequest, "the connection cannot read a scope " + in.Scope
}
