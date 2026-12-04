// Package trackerconn keeps a deployment's tracker connections usable (M19,
// D213, D232): it holds one tracker.Connector per kind, turns a stored
// connection into a tracker.Connection with its secrets decrypted, runs the
// OAuth 2.0 authorization code flow (the authorize URL, the code exchange and
// the refresh of access tokens before they expire) and finds a project's
// tracker connection for the resolver.
package trackerconn

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// StateTTL is how long an authorization may take between Connect and the
// callback.
const StateTTL = 10 * time.Minute

// refreshSkew is how long before its expiry an access token is replaced.
const refreshSkew = 2 * time.Minute

var (
	// ErrNoKey means the credentials encryption key is not configured.
	ErrNoKey = errors.New("trackerconn: credentials encryption key is not configured")
	// ErrNoConnector means no connector is registered for the connection's kind.
	ErrNoConnector = errors.New("trackerconn: no connector is registered for the tracker kind")
	// ErrNoOAuthApp means no OAuth app is registered for the kind (Settings > Trackers).
	ErrNoOAuthApp = errors.New("trackerconn: no OAuth app is registered for the tracker kind")
	// ErrNotOAuth means the connection authenticates with a token.
	ErrNotOAuth = errors.New("trackerconn: the connection does not use OAuth")
	// ErrNotAuthorized means an OAuth connection nobody has authorized yet.
	ErrNotAuthorized = errors.New("trackerconn: the connection has not been authorized")
	// ErrNeedsReauth means the grant was refused or revoked: a person must
	// authorize the connection again.
	ErrNeedsReauth = errors.New("trackerconn: the connection needs to be authorized again")
	// ErrBadState means the callback's state is unknown, used, expired or was
	// started by someone else.
	ErrBadState = errors.New("trackerconn: the authorization state is not valid")
)

// Service resolves tracker connections and runs their OAuth flow.
type Service struct {
	Store *store.Store
	Box   *secrets.Box
	// Connectors holds one connector per tracker kind; a kind with none cannot
	// be tested, listed or authorized.
	Connectors map[tracker.Kind]tracker.Connector
	// HTTP sends token requests; http.DefaultClient-like with a timeout when nil.
	HTTP HTTPDoer
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Connector returns the connector registered for kind.
func (s *Service) Connector(kind tracker.Kind) (tracker.Connector, error) {
	c, ok := s.Connectors[kind]
	if !ok || c == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoConnector, kind)
	}
	return c, nil
}

func (s *Service) open(blob []byte) (string, error) {
	if len(blob) == 0 {
		return "", nil
	}
	if s.Box == nil {
		return "", ErrNoKey
	}
	pt, err := s.Box.Decrypt(blob)
	if err != nil {
		return "", fmt.Errorf("trackerconn: %w", err)
	}
	return string(pt), nil
}

func (s *Service) seal(plain string) ([]byte, error) {
	if plain == "" {
		return nil, nil
	}
	if s.Box == nil {
		return nil, ErrNoKey
	}
	blob, err := s.Box.Encrypt([]byte(plain))
	if err != nil {
		return nil, fmt.Errorf("trackerconn: %w", err)
	}
	return blob, nil
}

// Seal encrypts a credential a person typed, with its display hint.
func (s *Service) Seal(credential string) (sealed []byte, hint string, err error) {
	sealed, err = s.seal(credential)
	return sealed, secrets.Hint("token", credential, nil, nil), err
}

// Connection loads a tracker connection as a connector needs it, refreshing an
// OAuth access token that is about to expire first. An OAuth connection that
// nobody authorized is ErrNotAuthorized, one whose grant failed ErrNeedsReauth.
func (s *Service) Connection(ctx context.Context, id uuid.UUID) (tracker.Connection, error) {
	rec, err := s.Store.GetTrackerConnection(ctx, id)
	if err != nil {
		return tracker.Connection{}, fmt.Errorf("trackerconn: load connection: %w", err)
	}
	if rec.AuthType == "oauth" {
		switch {
		case rec.NeedsReauth:
			return tracker.Connection{}, ErrNeedsReauth
		case !rec.Authorized():
			return tracker.Connection{}, ErrNotAuthorized
		case s.due(rec):
			if rec, err = s.refresh(ctx, rec); err != nil {
				return tracker.Connection{}, err
			}
		}
	}
	return s.decrypt(rec)
}

// due reports whether rec's access token has expired or is about to.
func (s *Service) due(rec store.TrackerConnectionRecord) bool {
	return rec.TokenExpiresAt != nil && !s.now().Add(refreshSkew).Before(*rec.TokenExpiresAt)
}

func (s *Service) decrypt(rec store.TrackerConnectionRecord) (tracker.Connection, error) {
	token, err := s.open(rec.SealedCredential)
	if err != nil {
		return tracker.Connection{}, err
	}
	return tracker.Connection{ID: rec.ID, Kind: tracker.Kind(rec.Kind), BaseURL: rec.BaseURL, Auth: rec.AuthType,
		Username: rec.Username, Token: token, CloudID: rec.CloudID}, nil
}

// ProjectTracker returns the tracker connection a project takes its issues
// from, with the scope and filter it names. A nil connection means the
// project's primary repository's git host (D213 (1)).
func (s *Service) ProjectTracker(ctx context.Context, projectID uuid.UUID) (conn *tracker.Connection, scope, filter string, err error) {
	pt, err := s.Store.GetProjectTracker(ctx, projectID)
	if err != nil {
		return nil, "", "", fmt.Errorf("trackerconn: project tracker: %w", err)
	}
	if pt.ConnectionID == nil {
		return nil, "", "", nil
	}
	c, err := s.Connection(ctx, *pt.ConnectionID)
	if err != nil {
		return nil, "", "", err
	}
	return &c, pt.Scope, pt.Filter, nil
}

// Test checks a connection's credentials with its connector and keeps who it
// acts as.
func (s *Service) Test(ctx context.Context, id uuid.UUID) (string, error) {
	conn, err := s.Connection(ctx, id)
	if err != nil {
		return "", err
	}
	c, err := s.Connector(conn.Kind)
	if err != nil {
		return "", err
	}
	who, err := c.Test(ctx, conn)
	if err != nil {
		return "", err
	}
	if who != "" {
		if err := s.Store.SetTrackerActsAs(ctx, id, who); err != nil {
			return who, fmt.Errorf("trackerconn: keep who the connection acts as: %w", err)
		}
	}
	return who, nil
}

// Scopes lists the scopes a connection can read.
func (s *Service) Scopes(ctx context.Context, id uuid.UUID) ([]tracker.Scope, error) {
	conn, err := s.Connection(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := s.Connector(conn.Kind)
	if err != nil {
		return nil, err
	}
	return c.Scopes(ctx, conn)
}

// randomState is an unguessable URL-safe token.
func randomState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("trackerconn: random state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// AuthorizeURL starts an OAuth authorization of connection id by userID: it
// keeps a state bound to both for StateTTL and returns the tracker's consent
// page, which returns to redirectURI with the state and a code (D232).
func (s *Service) AuthorizeURL(ctx context.Context, id, userID uuid.UUID, redirectURI string) (string, error) {
	rec, err := s.Store.GetTrackerConnection(ctx, id)
	if err != nil {
		return "", fmt.Errorf("trackerconn: load connection: %w", err)
	}
	if rec.AuthType != "oauth" {
		return "", ErrNotOAuth
	}
	c, err := s.Connector(tracker.Kind(rec.Kind))
	if err != nil {
		return "", err
	}
	app, err := s.Store.GetTrackerOAuthApp(ctx, rec.Kind)
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("%w: %s", ErrNoOAuthApp, rec.Kind)
	}
	if err != nil {
		return "", fmt.Errorf("trackerconn: load oauth app: %w", err)
	}
	state, err := randomState()
	if err != nil {
		return "", err
	}
	if err := s.Store.CreateTrackerOAuthState(ctx, store.TrackerOAuthState{State: state, UserID: userID, ConnectionID: id,
		ExpiresAt: s.now().Add(StateTTL)}, s.now()); err != nil {
		return "", fmt.Errorf("trackerconn: keep state: %w", err)
	}
	o := c.OAuth()
	u, err := url.Parse(o.AuthorizeURL)
	if err != nil {
		return "", fmt.Errorf("trackerconn: authorize url: %w", err)
	}
	q := u.Query()
	for k, vs := range o.Params {
		q[k] = append([]string(nil), vs...)
	}
	q.Set("client_id", app.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("state", state)
	if len(o.Scopes) > 0 {
		q.Set("scope", strings.Join(o.Scopes, o.ScopeSeparator))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Complete finishes an authorization: it checks that state was started by
// userID, exchanges code for tokens, lets the connector fill what the grant
// reaches (Jira's site) and stores the result. It returns the connection id. A
// state is used once, whatever the outcome.
func (s *Service) Complete(ctx context.Context, state string, userID uuid.UUID, code, redirectURI string) (uuid.UUID, error) {
	st, err := s.Store.ConsumeTrackerOAuthState(ctx, state, s.now())
	if errors.Is(err, store.ErrNotFound) {
		return uuid.Nil, ErrBadState
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("trackerconn: read state: %w", err)
	}
	if st.UserID != userID {
		return uuid.Nil, ErrBadState
	}
	rec, err := s.Store.GetTrackerConnection(ctx, st.ConnectionID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("trackerconn: load connection: %w", err)
	}
	c, err := s.Connector(tracker.Kind(rec.Kind))
	if err != nil {
		return uuid.Nil, err
	}
	app, clientSecret, err := s.app(ctx, rec.Kind)
	if err != nil {
		return uuid.Nil, err
	}
	tok, err := s.exchange(ctx, c.OAuth(), url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"client_id": {app.ClientID}, "client_secret": {clientSecret}})
	if err != nil {
		return uuid.Nil, err
	}
	conn := tracker.Connection{ID: rec.ID, Kind: tracker.Kind(rec.Kind), BaseURL: rec.BaseURL, Auth: "oauth", Username: rec.Username, Token: tok.Access, CloudID: rec.CloudID}
	if conn, err = c.Authorized(ctx, conn); err != nil {
		return uuid.Nil, fmt.Errorf("trackerconn: read what the grant reaches: %w", err)
	}
	// Who it acts as is best effort: a failed test does not undo a grant.
	who, _ := c.Test(ctx, conn)
	toks, err := s.tokens(rec.ID, tok)
	if err != nil {
		return uuid.Nil, err
	}
	toks.BaseURL, toks.CloudID, toks.ActsAs = conn.BaseURL, conn.CloudID, who
	if _, err := s.Store.SetTrackerTokens(ctx, toks); err != nil {
		return uuid.Nil, fmt.Errorf("trackerconn: keep tokens: %w", err)
	}
	return rec.ID, nil
}

// app loads a kind's OAuth app with its secret decrypted.
func (s *Service) app(ctx context.Context, kind string) (store.TrackerOAuthApp, string, error) {
	app, err := s.Store.GetTrackerOAuthApp(ctx, kind)
	if errors.Is(err, store.ErrNotFound) {
		return store.TrackerOAuthApp{}, "", fmt.Errorf("%w: %s", ErrNoOAuthApp, kind)
	}
	if err != nil {
		return store.TrackerOAuthApp{}, "", fmt.Errorf("trackerconn: load oauth app: %w", err)
	}
	secret, err := s.open(app.SealedClientSecret)
	return app, secret, err
}

// tokens seals an exchanged token pair for storage.
func (s *Service) tokens(id uuid.UUID, tok tracker.Token) (store.TrackerTokens, error) {
	access, err := s.seal(tok.Access)
	if err != nil {
		return store.TrackerTokens{}, err
	}
	refresh, err := s.seal(tok.Refresh)
	if err != nil {
		return store.TrackerTokens{}, err
	}
	out := store.TrackerTokens{ID: id, SealedAccess: access, SealedRefreshToken: refresh, Hint: secrets.Hint("oauth", tok.Access, nil, nil)}
	if !tok.Expiry.IsZero() {
		exp := tok.Expiry.UTC()
		out.ExpiresAt = &exp
	}
	return out, nil
}

// Refresh replaces an OAuth connection's access token now. A grant the tracker
// refuses marks the connection as needing authorization and returns
// ErrNeedsReauth; a failure to reach the tracker changes nothing.
func (s *Service) Refresh(ctx context.Context, id uuid.UUID) error {
	rec, err := s.Store.GetTrackerConnection(ctx, id)
	if err != nil {
		return fmt.Errorf("trackerconn: load connection: %w", err)
	}
	_, err = s.refresh(ctx, rec)
	return err
}

// refresh replaces rec's access token under the connection's row lock, so a
// refresh token the tracker rotates is used once.
func (s *Service) refresh(ctx context.Context, rec store.TrackerConnectionRecord) (store.TrackerConnectionRecord, error) {
	if rec.AuthType != "oauth" {
		return rec, ErrNotOAuth
	}
	c, err := s.Connector(tracker.Kind(rec.Kind))
	if err != nil {
		return rec, err
	}
	var rejected bool
	out, err := s.Store.RefreshTrackerTokens(ctx, rec.ID, func(cur store.TrackerConnectionRecord) (*store.TrackerTokens, error) {
		if !s.due(cur) && cur.Authorized() && !cur.NeedsReauth {
			return nil, nil // another caller refreshed it first
		}
		refreshToken, err := s.open(cur.SealedRefreshToken)
		if err != nil {
			return nil, err
		}
		if refreshToken == "" {
			rejected = true
			return nil, fmt.Errorf("%w: no refresh token", ErrNeedsReauth)
		}
		app, clientSecret, err := s.app(ctx, cur.Kind)
		if err != nil {
			return nil, err
		}
		tok, err := s.exchange(ctx, c.OAuth(), url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken},
			"client_id": {app.ClientID}, "client_secret": {clientSecret}})
		if err != nil {
			var re *RejectedError
			rejected = errors.As(err, &re)
			return nil, err
		}
		if tok.Refresh == "" {
			tok.Refresh = refreshToken // the tracker keeps the refresh token it gave
		}
		toks, err := s.tokens(cur.ID, tok)
		return &toks, err
	})
	if rejected {
		if err := s.Store.SetTrackerNeedsReauth(ctx, rec.ID, true); err != nil {
			return rec, fmt.Errorf("trackerconn: flag the connection: %w", err)
		}
		return rec, fmt.Errorf("%w: %w", ErrNeedsReauth, err)
	}
	if err != nil {
		return rec, fmt.Errorf("trackerconn: refresh token: %w", err)
	}
	return out, nil
}
