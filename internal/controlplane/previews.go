package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/previewproxy"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// DefaultPreviewsListen is where the preview proxy serves when previews.domain
// is set and previews.listen is not (M20.1, D263).
const DefaultPreviewsListen = ":8083"

var previewDomainRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// previewsDomain validates previews.domain: a bare DNS name of at least two
// labels, so every preview host is one label below it.
func previewsDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	if d == "" {
		return "", nil
	}
	if !previewDomainRE.MatchString(d) {
		return "", fmt.Errorf("controlplane: config: previews.domain %q must be a DNS name such as example.org, with no scheme, port or wildcard", raw)
	}
	return d, nil
}

// previewsListen validates previews.listen as a TCP listen address.
func previewsListen(raw string) (string, error) {
	l := strings.TrimSpace(raw)
	if l == "" {
		return "", nil
	}
	if _, _, err := net.SplitHostPort(l); err != nil {
		return "", fmt.Errorf("controlplane: config: previews.listen %q: %w", raw, err)
	}
	return l, nil
}

// validatePreviews checks what the preview proxy needs: Frankie's public URL to
// send browsers to, and the credentials key its tickets and cookies are signed
// with (a key derived from it, so they stay valid across restarts).
func validatePreviews(cfg Config) error {
	if cfg.PreviewsDomain == "" {
		return nil
	}
	if cfg.Auth.PublicURL == "" {
		return errors.New("controlplane: previews.domain needs auth.publicURL: a browser is sent to Frankie to sign in")
	}
	if len(cfg.CredentialsKey) < secrets.MinKeyLen {
		return fmt.Errorf("controlplane: previews.domain needs FRANKIE_CREDENTIALS_KEY of at least %d bytes: preview tickets and cookies are signed with a key derived from it", secrets.MinKeyLen)
	}
	if cfg.Auth.PreviewMode {
		return errors.New("controlplane: previews.domain cannot be combined with auth.previewMode: previews admit only signed-in people")
	}
	return nil
}

// newPreviewGate builds the gate the proxy and the API's handshake routes share.
func newPreviewGate(cfg Config, st *store.Store) (*previewproxy.Gate, error) {
	signer, err := previewproxy.NewSigner(previewproxy.DeriveKey(cfg.CredentialsKey))
	if err != nil {
		return nil, err
	}
	return &previewproxy.Gate{
		Domain: cfg.PreviewsDomain, FrankieURL: cfg.Auth.PublicURL,
		Lookup: previewLookup{st: st}, Access: storeAccess{st: st}, Signer: signer,
	}, nil
}

// newPreviewProxy serves the preview hosts.
func newPreviewProxy(g *previewproxy.Gate, upstreams []string, log *slog.Logger) *http.Server {
	// No write timeout: a preview may hold a websocket or a stream open.
	return &http.Server{
		Handler:           &previewproxy.Proxy{Gate: g, Upstreams: upstreams, Log: log.With("component", "previewproxy")},
		ReadHeaderTimeout: 10 * time.Second,
	}
}

// storeAccess answers the preview gate's questions from Postgres on every
// call, so a disabled person or a removed role applies at once (D187); the
// gate's short cache is the only delay.
type storeAccess struct{ st *store.Store }

func (a storeAccess) PersonByID(ctx context.Context, id uuid.UUID) (previewproxy.Person, error) {
	u, err := a.st.GetUser(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return previewproxy.Person{}, previewproxy.ErrNoPerson
	}
	if err != nil {
		return previewproxy.Person{}, err
	}
	return personOf(u)
}

func (a storeAccess) SessionActive(ctx context.Context, tokenHash []byte) (bool, error) {
	_, u, err := a.st.GetSessionByHash(ctx, tokenHash)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u.Active(), nil
}

func (a storeAccess) PersonByAPIToken(ctx context.Context, tokenHash []byte) (previewproxy.Person, error) {
	_, u, err := a.st.GetAPITokenByHash(ctx, tokenHash)
	if errors.Is(err, store.ErrNotFound) {
		return previewproxy.Person{}, previewproxy.ErrNoPerson
	}
	if err != nil {
		return previewproxy.Person{}, err
	}
	return personOf(u)
}

func personOf(u domain.User) (previewproxy.Person, error) {
	if !u.Active() {
		return previewproxy.Person{}, previewproxy.ErrNoPerson
	}
	return previewproxy.Person{ID: u.ID, Username: u.Username, Email: u.Email}, nil
}

func (a storeAccess) CanView(ctx context.Context, person, project uuid.UUID) (bool, error) {
	u, err := a.st.GetUser(ctx, person)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !u.Active() {
		return false, nil
	}
	if u.Admin {
		return true, nil
	}
	acc, ok, err := a.st.UserProjectAccess(ctx, person, project)
	if err != nil || !ok {
		return false, err
	}
	return acc.Permissions.Has(domain.PermViewProject), nil
}

// previewLookup finds the preview a host names (D260): a preview serves once a
// deployment of it is up, also while a newer head deploys or after a newer one
// failed; until then the proxy shows its status.
type previewLookup struct{ st *store.Store }

func (l previewLookup) PreviewByHost(ctx context.Context, host string) (previewproxy.Target, error) {
	p, e, err := l.st.GetPreviewByHost(ctx, host)
	if errors.Is(err, store.ErrNotFound) {
		return previewproxy.Target{}, previewproxy.ErrNotFound
	}
	if err != nil {
		return previewproxy.Target{}, fmt.Errorf("controlplane: preview %s: %w", host, err)
	}
	proj, err := l.st.GetProject(ctx, p.ProjectID)
	if err != nil {
		return previewproxy.Target{}, fmt.Errorf("controlplane: preview %s: project: %w", host, err)
	}
	serving := len(p.Deployed) > 0 && (p.Status == domain.PreviewReady || p.Status == domain.PreviewDeploying || p.Status == domain.PreviewFailed)
	return previewproxy.Target{
		Host: e.Host, Key: p.Key, ProjectID: p.ProjectID, ProjectPrefix: proj.KeyPrefix,
		Status: string(p.Status), Upstream: e.Upstream, Ready: serving,
	}, nil
}
