// Package previewproxy is the public reach of preview environments (M20.1,
// D219, D263): a person opens a preview at https://<key>.<domain> and is let in
// only when signed in to Frankie with access to the preview's project. The
// Proxy serves the hosts; the Gate decides who passes and is shared with the
// API's handshake and forward-auth routes.
package previewproxy

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/auth"
)

const (
	// CookieName is the preview cookie: host-only, so a browser sends it to
	// one preview host and never to another, nor to Frankie. The __Host- prefix
	// makes a browser refuse one set with a Domain attribute, over plain HTTP or
	// by a sibling host, so another preview cannot plant its own value here
	// (cookie tossing, M20.1, D263).
	CookieName = "__Host-frankie_preview"
	// StateCookieName holds the state of a handshake in progress.
	StateCookieName = "__Host-frankie_preview_state"
	// CallbackPath is where the handshake returns to a preview host.
	CallbackPath = "/_frankie/callback"
	// AuthorizePath is Frankie's handshake route.
	AuthorizePath = "/api/previews/authorize"

	// DefaultAccessTTL is how long an access answer is reused.
	DefaultAccessTTL = 30 * time.Second

	stateCookieTTL = 10 * time.Minute
	maxAccessCache = 10000
)

var (
	// ErrNotFound means no preview has the host.
	ErrNotFound = errors.New("previewproxy: no such preview")
	// ErrNoPerson means the person is unknown or disabled.
	ErrNoPerson = errors.New("previewproxy: no such person")

	stateRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

// Target is the preview a host names.
type Target struct {
	Host          string
	Key           string
	ProjectID     uuid.UUID
	ProjectPrefix string // the project's key prefix, passed upstream
	Status        string // for the page shown while it is not ready
	// Upstream is the entry's address; Ready says the preview serves it.
	Upstream string
	Ready    bool
}

// Lookup finds the preview that serves a host. It returns ErrNotFound for none.
type Lookup interface {
	PreviewByHost(ctx context.Context, host string) (Target, error)
}

// Person is someone a credential names.
type Person struct {
	ID       uuid.UUID
	Username string
	Email    string
}

// Name is what upstreams see in X-Frankie-User.
func (p Person) Name() string {
	if p.Email != "" {
		return p.Email
	}
	return p.Username
}

// Access answers who a credential names and what they may see, from Postgres.
type Access interface {
	// PersonByID returns an active person, or ErrNoPerson.
	PersonByID(ctx context.Context, id uuid.UUID) (Person, error)
	// PersonByAPIToken returns the active owner of a personal API token
	// (frk_...) given its SHA-256, or ErrNoPerson.
	PersonByAPIToken(ctx context.Context, tokenHash []byte) (Person, error)
	// CanView reports whether the person holds project.view in the project
	// (an administrator does in every one).
	CanView(ctx context.Context, person, project uuid.UUID) (bool, error)
	// SessionActive reports whether the Frankie browser session with this hash
	// still exists and has not expired.
	SessionActive(ctx context.Context, tokenHash []byte) (bool, error)
}

// Kind is what a Decision tells the caller to do.
type Kind int

const (
	// Allow lets the request through as Person.
	Allow Kind = iota
	// Redirect answers 302 to Location, setting Cookies: to Frankie's
	// handshake for a browser with no credential, or back into the preview
	// after the callback.
	Redirect
	// Unauthorized answers 401: the credential was missing on a request that
	// is not a page load, or the token was refused.
	Unauthorized
	// Forbidden answers 403: the person has no access to the project.
	Forbidden
	// NotFound answers 404: the host is no preview.
	NotFound
	// NotReady answers 503: the preview is not serving yet.
	NotReady
	// Failed answers 502: access could not be checked; the answer is closed.
	Failed
	// CrossSite answers 403: the cookie was sent by a page of another origin
	// (another preview, the same site), not by this preview's own pages or by
	// the person navigating to it.
	CrossSite
)

// Decision is the Gate's verdict on one request.
type Decision struct {
	Kind     Kind
	Target   Target
	Person   Person
	Location string         // for Redirect
	Cookies  []*http.Cookie // to set on the response
}

// Gate decides who passes to a preview.
type Gate struct {
	// Domain is the suffix of every preview host (xmischu.org); a host is one
	// label under it.
	Domain string
	// FrankieURL is Frankie's public origin, where the handshake runs.
	FrankieURL string
	Lookup     Lookup
	Access     Access
	Signer     *Signer
	// AccessTTL bounds how stale an access answer may be; default 30 seconds.
	AccessTTL time.Duration
	Now       func() time.Time

	mu       sync.Mutex
	access   map[accessKey]accessAnswer
	sessions map[string]accessAnswer
	used     map[string]time.Time // ticket nonces seen, until their expiry
}

type accessKey struct{ person, project uuid.UUID }

type accessAnswer struct {
	ok  bool
	exp time.Time
}

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// NormalizeHost lowercases a Host header, drops the port and a trailing dot,
// and returns it only when it is exactly one label under the domain. The label
// is letters, digits and hyphens, so a host is never a path trick.
func (g *Gate) NormalizeHost(raw string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.LastIndex(h, ":"); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.TrimSuffix(h, ".")
	label, ok := strings.CutSuffix(h, "."+strings.ToLower(g.Domain))
	if !ok || label == "" || strings.Contains(label, ".") {
		return "", false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return "", false
		}
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return "", false
	}
	return h, true
}

// ValidState reports whether s is acceptable as the state of a handshake.
func ValidState(s string) bool { return stateRE.MatchString(s) }

// SafeRD returns rd when it is a path on the preview host (never another host,
// never a scheme-relative URL), else "/".
func SafeRD(rd string) string { return auth.SafeNext(rd, "/") }

// AuthorizeURL is where a browser without a preview cookie goes to sign in.
func (g *Gate) AuthorizeURL(host, rd, state string) string {
	q := url.Values{"host": {host}, "rd": {SafeRD(rd)}, "state": {state}}
	return strings.TrimRight(g.FrankieURL, "/") + AuthorizePath + "?" + q.Encode()
}

// NewState returns a random handshake state.
func NewState() (string, error) {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("previewproxy: state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CanView reports whether person may see project, answered from Postgres and
// reused for AccessTTL (30 seconds by default).
func (g *Gate) CanView(ctx context.Context, person, project uuid.UUID) (bool, error) {
	k := accessKey{person, project}
	now := g.now()
	g.mu.Lock()
	if a, ok := g.access[k]; ok && now.Before(a.exp) {
		g.mu.Unlock()
		return a.ok, nil
	}
	g.mu.Unlock()
	ok, err := g.Access.CanView(ctx, person, project)
	if err != nil {
		return false, err
	}
	ttl := g.AccessTTL
	if ttl <= 0 {
		ttl = DefaultAccessTTL
	}
	g.mu.Lock()
	if g.access == nil || len(g.access) >= maxAccessCache {
		g.access = make(map[accessKey]accessAnswer)
	}
	g.access[k] = accessAnswer{ok: ok, exp: now.Add(ttl)}
	g.mu.Unlock()
	return ok, nil
}

// SessionActive reports whether a Frankie session is still in force, answered
// from Postgres and reused for AccessTTL like CanView.
func (g *Gate) SessionActive(ctx context.Context, hash []byte) (bool, error) {
	k := string(hash)
	now := g.now()
	g.mu.Lock()
	if a, ok := g.sessions[k]; ok && now.Before(a.exp) {
		g.mu.Unlock()
		return a.ok, nil
	}
	g.mu.Unlock()
	ok, err := g.Access.SessionActive(ctx, hash)
	if err != nil {
		return false, err
	}
	ttl := g.AccessTTL
	if ttl <= 0 {
		ttl = DefaultAccessTTL
	}
	g.mu.Lock()
	if g.sessions == nil || len(g.sessions) >= maxAccessCache {
		g.sessions = make(map[string]accessAnswer)
	}
	g.sessions[k] = accessAnswer{ok: ok, exp: now.Add(ttl)}
	g.mu.Unlock()
	return ok, nil
}

// Decide judges a request to a preview host. host is NormalizeHost's result and
// uri the request's path and query (what a person returns to after signing in).
// Credentials are read from the request: a personal API token in
// Authorization, else the preview cookie.
func (g *Gate) Decide(ctx context.Context, r *http.Request, host, uri string) Decision {
	person, status, byCookie := g.identify(ctx, r, host)
	switch status {
	case identFailed:
		return Decision{Kind: Failed}
	case identRefused:
		return Decision{Kind: Unauthorized}
	case identNone:
		return g.login(r, host, uri)
	}
	// A cookie goes along with whatever page asks the browser; a token does
	// not. A preview is the same site as every other preview, so a page there
	// (unreviewed code) could drive this one with the person's cookie.
	if byCookie && !sameOriginRequest(r, host) {
		return Decision{Kind: CrossSite, Person: person}
	}
	t, err := g.Lookup.PreviewByHost(ctx, host)
	switch {
	case errors.Is(err, ErrNotFound):
		return Decision{Kind: NotFound}
	case err != nil:
		return Decision{Kind: Failed}
	}
	ok, err := g.CanView(ctx, person.ID, t.ProjectID)
	if err != nil {
		return Decision{Kind: Failed}
	}
	if !ok {
		return Decision{Kind: Forbidden, Target: t, Person: person}
	}
	if !t.Ready || t.Upstream == "" {
		return Decision{Kind: NotReady, Target: t, Person: person}
	}
	return Decision{Kind: Allow, Target: t, Person: person}
}

type identity int

const (
	identOK identity = iota
	identNone
	identRefused
	identFailed
)

func (g *Gate) identify(ctx context.Context, r *http.Request, host string) (p Person, status identity, byCookie bool) {
	if raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		tok := strings.TrimSpace(raw)
		if !strings.HasPrefix(tok, auth.APITokenPrefix) {
			return Person{}, identRefused, false
		}
		p, err := g.Access.PersonByAPIToken(ctx, auth.HashToken(tok))
		switch {
		case errors.Is(err, ErrNoPerson):
			return Person{}, identRefused, false
		case err != nil:
			return Person{}, identFailed, false
		}
		return p, identOK, false
	}
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return Person{}, identNone, false
	}
	claims, err := g.Signer.VerifyCookie(c.Value, host)
	if err != nil {
		return Person{}, identNone, false
	}
	id, err := uuid.Parse(claims.User)
	if err != nil {
		return Person{}, identNone, false
	}
	sess, err := claims.SessionHash()
	if err != nil {
		return Person{}, identNone, false
	}
	active, err := g.SessionActive(ctx, sess)
	switch {
	case err != nil:
		return Person{}, identFailed, false
	case !active:
		return Person{}, identNone, false
	}
	p, err = g.Access.PersonByID(ctx, id)
	switch {
	case errors.Is(err, ErrNoPerson):
		return Person{}, identNone, false
	case err != nil:
		return Person{}, identFailed, false
	}
	return p, identOK, true
}

// sameOriginRequest reports whether a request that carries the preview cookie
// came from this preview's own pages or from the person navigating to it. A
// browser's fetch metadata says so (Sec-Fetch-Site: same-origin or none); a
// same-site or cross-site request passes only as a top-level navigation by GET
// or HEAD, which a page cannot read. A browser without fetch metadata gets the
// Origin check: for a write or a websocket upgrade, Origin is absent or this
// host.
func sameOriginRequest(r *http.Request, host string) bool {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if site := strings.ToLower(r.Header.Get("Sec-Fetch-Site")); site != "" {
		switch site {
		case "same-origin", "none":
			return true
		}
		dest := strings.ToLower(r.Header.Get("Sec-Fetch-Dest"))
		return read && strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") && (dest == "" || dest == "document")
	}
	if read && !isUpgrade(r) {
		return true
	}
	origin := strings.ToLower(strings.TrimSpace(r.Header.Get("Origin")))
	return origin == "" || origin == "https://"+host
}

func isUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		(r.Header.Get("Upgrade") != "" && strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade"))
}

// login answers a request with no usable credential: a page load goes to the
// handshake, anything else (a script's request, a fetch) is refused with 401
// because it could not follow a sign-in.
func (g *Gate) login(r *http.Request, host, uri string) Decision {
	if !isPageLoad(r) {
		return Decision{Kind: Unauthorized}
	}
	state, err := NewState()
	if err != nil {
		return Decision{Kind: Failed}
	}
	return Decision{
		Kind:     Redirect,
		Location: g.AuthorizeURL(host, uri, state),
		Cookies:  []*http.Cookie{g.stateCookie(state, stateCookieTTL)},
	}
}

func isPageLoad(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if m := r.Header.Get("Sec-Fetch-Mode"); m != "" {
		return m == "navigate"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (g *Gate) stateCookie(value string, ttl time.Duration) *http.Cookie {
	return &http.Cookie{
		Name: StateCookieName, Value: value, Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
}

// Callback redeems a ticket on a preview host: it checks the ticket against the
// host and the browser's state cookie, accepts it once, checks the person still
// has access, and answers with the preview cookie and the path to return to.
// ticket and rd come from the callback's query; r supplies the state cookie.
func (g *Gate) Callback(ctx context.Context, r *http.Request, host, ticket, rd string) Decision {
	claims, err := g.Signer.VerifyTicket(ticket, host)
	if err != nil {
		return Decision{Kind: Unauthorized}
	}
	sc, err := r.Cookie(StateCookieName)
	if err != nil || sc.Value == "" || !tokenEqual(StateHash(sc.Value), claims.State) {
		return Decision{Kind: Unauthorized}
	}
	sess, err := claims.SessionHash()
	if err != nil {
		return Decision{Kind: Unauthorized}
	}
	if !g.redeem(claims) {
		return Decision{Kind: Unauthorized}
	}
	id, err := uuid.Parse(claims.User)
	if err != nil {
		return Decision{Kind: Unauthorized}
	}
	person, err := g.Access.PersonByID(ctx, id)
	switch {
	case errors.Is(err, ErrNoPerson):
		return Decision{Kind: Unauthorized}
	case err != nil:
		return Decision{Kind: Failed}
	}
	t, err := g.Lookup.PreviewByHost(ctx, host)
	switch {
	case errors.Is(err, ErrNotFound):
		return Decision{Kind: NotFound}
	case err != nil:
		return Decision{Kind: Failed}
	}
	ok, err := g.CanView(ctx, person.ID, t.ProjectID)
	if err != nil {
		return Decision{Kind: Failed}
	}
	if !ok {
		return Decision{Kind: Forbidden, Target: t, Person: person}
	}
	// The session that asked for the ticket must still exist: signing out
	// between the redirect and the callback leaves no preview access behind.
	active, err := g.SessionActive(ctx, sess)
	switch {
	case err != nil:
		return Decision{Kind: Failed}
	case !active:
		return Decision{Kind: Unauthorized}
	}
	value, err := g.Signer.IssueCookie(host, claims.User, sess)
	if err != nil {
		return Decision{Kind: Failed}
	}
	return Decision{
		Kind: Redirect, Target: t, Person: person, Location: SafeRD(rd),
		Cookies: []*http.Cookie{
			{Name: CookieName, Value: value, Path: "/", MaxAge: int(CookieTTL.Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode},
			g.stateCookie("", -1*time.Second),
		},
	}
}

// redeem records a ticket's nonce and reports whether it was new.
func (g *Gate) redeem(c Claims) bool {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.used == nil {
		g.used = make(map[string]time.Time)
	}
	for n, exp := range g.used {
		if !now.Before(exp) {
			delete(g.used, n)
		}
	}
	if _, seen := g.used[c.Nonce]; seen {
		return false
	}
	g.used[c.Nonce] = time.Unix(c.Exp, 0)
	return true
}

func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
