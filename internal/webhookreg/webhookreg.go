// Package webhookreg keeps each connection's webhook secret and registers the
// webhook on the provider, for every repository of the connection, with the
// connection's own credential (D155). It creates or updates, so running it
// again changes nothing. The control plane runs it on start and hourly when
// webhooks.publicURL is set, so a deployment needs no manual step, and the
// admin API runs it to rotate a secret or register now.
package webhookreg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// Errors the admin API turns into answers.
var (
	// ErrUnsupported: the provider has no webhook support (Bitbucket stays deferred).
	ErrUnsupported = errors.New("webhooks: this provider is not supported")
	// ErrNoPublicURL: webhooks.publicURL is not set, so there is no URL to register.
	ErrNoPublicURL = errors.New("webhooks: webhooks.publicURL is not configured")
)

// Providers returns the client for a connection; connectors/router does.
type Providers interface {
	ProviderForRecord(store.GitConnectionRecord) (connectors.Provider, error)
}

// Registrar registers webhooks and keeps their secrets.
type Registrar struct {
	Store     *store.Store
	Providers Providers
	Secrets   *secrets.Box
	// PublicURL is where the receiver is reached from the internet, without a
	// trailing slash; empty disables registration.
	PublicURL string
	Log       *slog.Logger

	mu sync.Mutex // one secret change or registration at a time
}

// RepoResult is what registering one repository's webhook did.
type RepoResult struct {
	RepositoryID uuid.UUID `json:"repository_id"`
	FullName     string    `json:"full_name"`
	// Status is store.WebhookRegistered or store.WebhookError.
	Status  string `json:"status"`
	HookID  string `json:"hook_id,omitempty"`
	Created bool   `json:"created,omitempty"`
	Message string `json:"message,omitempty"`
}

// DeliveryURL is where the provider delivers for a connection; empty without a public URL.
func (r *Registrar) DeliveryURL(connectionID uuid.UUID) string {
	if r.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(r.PublicURL, "/") + "/hooks/" + connectionID.String()
}

// Supported reports whether the receiver takes deliveries for the connection.
func Supported(c store.GitConnectionRecord) bool {
	return c.Provider == domain.GitProviderGitHub || c.Provider == domain.GitProviderGitLab
}

// canRegister reports whether Frankie can create the connection's hooks: a
// GitHub App's webhook belongs to the App.
func canRegister(c store.GitConnectionRecord) bool {
	return Supported(c) && c.AuthType == domain.AuthTypeToken
}

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("webhooks: generate secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Rotation is the outcome of rotating a connection's secret.
type Rotation struct {
	// Secret is the new secret in plain text; it is shown once.
	Secret string `json:"secret"`
	// Repositories are the results of registering with the new secret.
	Repositories []RepoResult `json:"repositories"`
	// RegisterError says why the hooks were not registered (no public URL, a
	// GitHub App, a provider error); the secret is stored regardless, to be
	// set by hand.
	RegisterError string `json:"register_error,omitempty"`
}

// Rotate stores a new secret for the connection and, when Frankie can
// register the connection's hooks, registers them with it.
func (r *Registrar) Rotate(ctx context.Context, c store.GitConnectionRecord) (Rotation, error) {
	if !Supported(c) {
		return Rotation{}, ErrUnsupported
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	secret, err := newSecret()
	if err != nil {
		return Rotation{}, err
	}
	if err := r.storeSecret(ctx, c.ID, secret); err != nil {
		return Rotation{}, err
	}
	out := Rotation{Secret: secret, Repositories: []RepoResult{}}
	if !canRegister(c) {
		out.RegisterError = "a GitHub App's webhook is set in the App's settings; use the delivery URL and this secret there"
		return out, nil
	}
	if res, err := r.register(ctx, c, secret); err != nil {
		out.RegisterError = err.Error()
	} else {
		out.Repositories = res
	}
	return out, nil
}

// Register creates or updates the webhook of each repository of the
// connection, generating the connection's secret first if it has none. A
// failure of one repository (a credential lacking permission, say) is in its
// result, not an error of the call.
func (r *Registrar) Register(ctx context.Context, c store.GitConnectionRecord) ([]RepoResult, error) {
	if !Supported(c) {
		return nil, ErrUnsupported
	}
	if !canRegister(c) {
		return nil, errors.New("a GitHub App's webhook is set in the App's settings, not per repository")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	secret, err := r.ensureSecret(ctx, c)
	if err != nil {
		return nil, err
	}
	return r.register(ctx, c, secret)
}

func (r *Registrar) storeSecret(ctx context.Context, id uuid.UUID, secret string) error {
	if r.Secrets == nil {
		return errors.New("webhooks: credentials encryption key is not configured")
	}
	enc, err := r.Secrets.Encrypt([]byte(secret))
	if err != nil {
		return fmt.Errorf("webhooks: encrypt secret: %w", err)
	}
	return r.Store.SetWebhookSecret(ctx, id, enc)
}

// ensureSecret returns the connection's secret, generating and storing one if it has none.
func (r *Registrar) ensureSecret(ctx context.Context, c store.GitConnectionRecord) (string, error) {
	if r.Secrets == nil {
		return "", errors.New("webhooks: credentials encryption key is not configured")
	}
	cur, err := r.Store.GetWebhookSecret(ctx, c.ID)
	if err != nil {
		return "", err
	}
	if len(cur.Encrypted) > 0 {
		plain, err := r.Secrets.Decrypt(cur.Encrypted)
		if err != nil {
			return "", fmt.Errorf("webhooks: decrypt secret of %q: %w", c.Name, err)
		}
		return string(plain), nil
	}
	secret, err := newSecret()
	if err != nil {
		return "", err
	}
	if err := r.storeSecret(ctx, c.ID, secret); err != nil {
		return "", err
	}
	return secret, nil
}

func (r *Registrar) register(ctx context.Context, c store.GitConnectionRecord, secret string) ([]RepoResult, error) {
	if r.PublicURL == "" {
		return nil, ErrNoPublicURL
	}
	prov, err := r.Providers.ProviderForRecord(c)
	if err != nil {
		return nil, err
	}
	reg, ok := prov.(connectors.WebhookRegistrar)
	if !ok {
		return nil, ErrUnsupported
	}
	repos, err := r.Store.ListConnectionRepositories(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	spec := connectors.HookSpec{URL: r.DeliveryURL(c.ID), Secret: secret}
	results := make([]RepoResult, 0, len(repos))
	for _, repo := range repos {
		res := RepoResult{RepositoryID: repo.ID, FullName: repo.FullName}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		hook, err := reg.EnsureWebhook(callCtx, repo.FullName, spec)
		cancel()
		if err != nil {
			res.Status, res.Message = store.WebhookError, truncate(err.Error(), 400)
			r.Log.Warn("webhooks: register", "connection", c.Name, "repo", repo.FullName, "error", err)
		} else {
			res.Status, res.HookID, res.Created = store.WebhookRegistered, hook.ID, hook.Created
		}
		if err := r.Store.SetRepositoryWebhook(ctx, repo.ID, res.Status, res.HookID, res.Message); err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// Reconcile makes every GitHub and GitLab connection that Frankie can register
// hooks for have a secret and a webhook on each of its repositories. Failures
// are logged and recorded per repository; the next pass tries again.
func (r *Registrar) Reconcile(ctx context.Context) error {
	if r.PublicURL == "" {
		return ErrNoPublicURL
	}
	conns, err := r.Store.ListGitConnections(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range conns {
		if !canRegister(c) || c.RepositoryCount == 0 {
			continue
		}
		if _, err := r.Register(ctx, c); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Run reconciles on start and then every interval until ctx ends.
func (r *Registrar) Run(ctx context.Context, interval time.Duration) {
	for {
		if err := r.Reconcile(ctx); err != nil && ctx.Err() == nil {
			r.Log.Warn("webhooks: reconcile", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
