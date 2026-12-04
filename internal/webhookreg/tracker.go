package webhookreg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// Tracker webhooks (M19, D213 (3), D238). Each tracker connection a project
// uses gets a webhook for each scope its projects take issues from, pointing
// at the receiver's /hooks/<connection id>. Polling continues whatever the
// outcome: a failed or expired webhook costs latency, never data (D152).

const (
	// trackerRefreshWindow is how close to its expiry a webhook is refreshed;
	// Jira's OAuth webhooks last 30 days (D213 (3)).
	trackerRefreshWindow = 7 * 24 * time.Hour
	// trackerRefreshEvery is how often a webhook inside the window is refreshed.
	trackerRefreshEvery = 24 * time.Hour
	trackerCallTimeout  = 30 * time.Second
)

// StatusAppManaged is the result of a scope whose webhook Frankie does not
// register: a Linear OAuth connection's is set on the OAuth app in Linear's
// settings (D241).
const StatusAppManaged = "app_managed"

// AppManaged reports whether the webhook of a tracker connection is configured
// on the tracker's OAuth app by an administrator, not registered by Frankie
// (D241): Linear's webhookCreate needs the admin scope, which an OAuth
// connection authorizing as the app (actor=app, D232) cannot hold, so the URL
// and the signing secret are set in Linear's app settings and the secret is
// pasted into Frankie.
func AppManaged(c store.TrackerConnectionRecord) bool {
	return tracker.Kind(c.Kind) == tracker.KindLinear && c.AuthType == "oauth"
}

// AppManagedMessage is what an app-managed scope's result says.
const AppManagedMessage = "Set in the OAuth app's settings in Linear, not registered by Frankie: set its webhook URL to the delivery URL and save the signing secret in Frankie."

// ErrTrackerNoConnector means the control plane has no connector for the
// tracker connection's kind, so there is no way to register its webhooks.
var ErrTrackerNoConnector = errors.New("webhooks: no connector is registered for the tracker kind")

// TrackerConnections is what the tracker registrar needs of trackerconn.Service.
type TrackerConnections interface {
	// Connector returns the connector of a kind.
	Connector(kind tracker.Kind) (tracker.Connector, error)
	// Connection loads a connection with its secrets decrypted and, for OAuth,
	// its access token fresh.
	Connection(ctx context.Context, id uuid.UUID) (tracker.Connection, error)
}

// TrackerRegistrar registers the webhooks of tracker connections and keeps
// their secrets.
type TrackerRegistrar struct {
	Store   *store.Store
	Conns   TrackerConnections
	Secrets *secrets.Box
	// PublicURL is where the receiver is reached from the internet, without a
	// trailing slash; empty disables registration.
	PublicURL string
	Log       *slog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time

	mu   sync.Mutex // one registration at a time
	done map[uuid.UUID]trackerPass
}

// trackerPass remembers the last registration this process made of a
// connection, so a pass registers only what needs it.
type trackerPass struct {
	at     time.Time
	scopes string
}

// TrackerScopeResult is what registering one scope's webhook did.
type TrackerScopeResult struct {
	Scope string `json:"scope"`
	// Status is store.WebhookRegistered, store.WebhookError or StatusAppManaged.
	Status  string     `json:"status"`
	Expires *time.Time `json:"expires_at,omitempty"`
	Message string     `json:"message,omitempty"`
}

func (r *TrackerRegistrar) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// DeliveryURL is where the tracker delivers for a connection; empty without a public URL.
func (r *TrackerRegistrar) DeliveryURL(connectionID uuid.UUID) string {
	if r.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(r.PublicURL, "/") + "/hooks/" + connectionID.String()
}

// usesAppSecret reports whether the connection's deliveries are signed with
// its OAuth app's client secret: Atlassian does so for OAuth app webhooks.
func usesAppSecret(c store.TrackerConnectionRecord) bool {
	return tracker.Kind(c.Kind) == tracker.KindJira && c.AuthType == "oauth"
}

// secret returns the secret the connection's deliveries are signed with,
// generating and storing the connection's own when it has none.
func (r *TrackerRegistrar) secret(ctx context.Context, c store.TrackerConnectionRecord) (string, error) {
	if r.Secrets == nil {
		return "", errors.New("webhooks: credentials encryption key is not configured")
	}
	if usesAppSecret(c) {
		app, err := r.Store.GetTrackerOAuthApp(ctx, c.Kind)
		if errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("no %s OAuth app is registered, whose client secret signs the webhooks", c.Kind)
		}
		if err != nil {
			return "", err
		}
		plain, err := r.Secrets.Decrypt(app.SealedClientSecret)
		if err != nil {
			return "", fmt.Errorf("webhooks: decrypt the %s OAuth app secret: %w", c.Kind, err)
		}
		return string(plain), nil
	}
	if len(c.SealedWebhookSecret) > 0 {
		plain, err := r.Secrets.Decrypt(c.SealedWebhookSecret)
		if err != nil {
			return "", fmt.Errorf("webhooks: decrypt secret of %q: %w", c.Name, err)
		}
		return string(plain), nil
	}
	secret, err := newSecret()
	if err != nil {
		return "", err
	}
	enc, err := r.Secrets.Encrypt([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("webhooks: encrypt secret: %w", err)
	}
	if err := r.Store.SetTrackerWebhookSecret(ctx, c.ID, enc); err != nil {
		return "", err
	}
	return secret, nil
}

// Register creates or updates the webhook of each scope the connection's
// projects take issues from, and records when they expire or why they failed
// on the connection. A scope the tracker refuses is that scope's result, not
// an error of the call; a failure before any scope is tried (no connector, a
// connection nobody authorized) is recorded as the connection's error and
// returned.
func (r *TrackerRegistrar) Register(ctx context.Context, c store.TrackerConnectionRecord) ([]TrackerScopeResult, error) {
	if r.PublicURL == "" {
		return nil, ErrNoPublicURL
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.register(ctx, c)
}

func (r *TrackerRegistrar) register(ctx context.Context, c store.TrackerConnectionRecord) ([]TrackerScopeResult, error) {
	scopes, err := r.Store.ListTrackerConnectionScopes(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if AppManaged(c) {
		// Nothing to register and nothing to fail: clear what an earlier
		// registration recorded, and say where the webhook is set (D241).
		if err := r.Store.SetTrackerWebhookResult(ctx, c.ID, nil, ""); err != nil {
			return nil, err
		}
		results := make([]TrackerScopeResult, 0, len(scopes))
		for _, scope := range scopes {
			results = append(results, TrackerScopeResult{Scope: scope, Status: StatusAppManaged, Message: AppManagedMessage})
		}
		return results, nil
	}
	fail := func(err error) ([]TrackerScopeResult, error) {
		r.Log.Warn("tracker webhooks: register", "connection", c.Name, "error", err)
		if serr := r.Store.SetTrackerWebhookResult(ctx, c.ID, nil, truncate(err.Error(), 400)); serr != nil {
			return nil, serr
		}
		return nil, err
	}
	conn, err := r.Conns.Connection(ctx, c.ID)
	if err != nil {
		return fail(err)
	}
	connector, err := r.Conns.Connector(conn.Kind)
	if err != nil {
		return fail(fmt.Errorf("%w: %s", ErrTrackerNoConnector, conn.Kind))
	}
	secret, err := r.secret(ctx, c)
	if err != nil {
		return fail(err)
	}
	reg := connector.Registrar(conn)
	url := r.DeliveryURL(c.ID)
	results := make([]TrackerScopeResult, 0, len(scopes))
	var failed []string
	var expires *time.Time
	for _, scope := range scopes {
		res := TrackerScopeResult{Scope: scope}
		callCtx, cancel := context.WithTimeout(ctx, trackerCallTimeout)
		exp, err := reg.EnsureWebhook(callCtx, scope, url, secret)
		cancel()
		if err != nil {
			res.Status, res.Message = store.WebhookError, truncate(err.Error(), 400)
			failed = append(failed, scope+": "+res.Message)
			r.Log.Warn("tracker webhooks: register", "connection", c.Name, "scope", scope, "error", err)
		} else {
			res.Status = store.WebhookRegistered
			if !exp.IsZero() {
				e := exp.UTC()
				res.Expires = &e
				if expires == nil || e.Before(*expires) {
					expires = &e
				}
			}
		}
		results = append(results, res)
	}
	if err := r.Store.SetTrackerWebhookResult(ctx, c.ID, expires, truncate(strings.Join(failed, "; "), 400)); err != nil {
		return results, err
	}
	if r.done == nil {
		r.done = map[uuid.UUID]trackerPass{}
	}
	r.done[c.ID] = trackerPass{at: r.now(), scopes: strings.Join(scopes, ",")}
	return results, nil
}

// due reports whether a pass should register the connection now: this process
// has not yet, its scopes changed, its last attempt failed, or its webhooks
// expire within a week and were last refreshed a day ago.
func (r *TrackerRegistrar) due(c store.TrackerConnectionRecord, scopes []string) bool {
	last, ok := r.done[c.ID]
	switch {
	case !ok, last.scopes != strings.Join(scopes, ","), c.WebhookError != "":
		return true
	}
	now := r.now()
	return c.WebhookExpiresAt != nil && c.WebhookExpiresAt.Sub(now) < trackerRefreshWindow && now.Sub(last.at) >= trackerRefreshEvery
}

// Reconcile registers the webhooks of each tracker connection that a project
// uses and that is due (see due). A connection nobody has authorized, or with
// no connector, is skipped: its page already says so. Failures are recorded on
// the connection; the next pass tries again.
func (r *TrackerRegistrar) Reconcile(ctx context.Context) error {
	if r.PublicURL == "" {
		return ErrNoPublicURL
	}
	conns, err := r.Store.ListTrackerConnections(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for _, c := range conns {
		if c.ProjectCount == 0 || !c.Authorized() || c.NeedsReauth || AppManaged(c) {
			continue
		}
		if _, err := r.Conns.Connector(tracker.Kind(c.Kind)); err != nil {
			continue
		}
		scopes, err := r.Store.ListTrackerConnectionScopes(ctx, c.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			continue
		}
		if len(scopes) == 0 || !r.due(c, scopes) {
			continue
		}
		if _, err := r.register(ctx, c); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Run reconciles on start and then every interval until ctx ends.
func (r *TrackerRegistrar) Run(ctx context.Context, interval time.Duration) {
	for {
		if err := r.Reconcile(ctx); err != nil && ctx.Err() == nil {
			r.Log.Warn("tracker webhooks: reconcile", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
