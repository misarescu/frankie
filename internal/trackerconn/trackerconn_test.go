package trackerconn

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
)

// fakeConnector is a connector with canned answers.
type fakeConnector struct {
	kind   tracker.Kind
	oauth  tracker.OAuth
	who    string
	scopes []tracker.Scope
	// site is what Authorized fills in.
	site, cloud string

	mu    sync.Mutex
	tests []tracker.Connection
}

func (f *fakeConnector) Kind() tracker.Kind { return f.kind }
func (f *fakeConnector) Tracker(tracker.Connection, string) (tracker.Tracker, error) {
	return nil, errors.New("not used")
}
func (f *fakeConnector) Test(_ context.Context, c tracker.Connection) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tests = append(f.tests, c)
	return f.who, nil
}
func (f *fakeConnector) Scopes(context.Context, tracker.Connection) ([]tracker.Scope, error) {
	return f.scopes, nil
}
func (f *fakeConnector) OAuth() tracker.OAuth { return f.oauth }
func (f *fakeConnector) Authorized(_ context.Context, c tracker.Connection) (tracker.Connection, error) {
	if f.site != "" {
		c.BaseURL, c.CloudID = f.site, f.cloud
	}
	return c, nil
}
func (f *fakeConnector) Decoder() tracker.Decoder                       { return nil }
func (f *fakeConnector) Registrar(tracker.Connection) tracker.Registrar { return nil }

// tokenServer answers token requests with handler and counts them.
type tokenServer struct {
	*httptest.Server
	hits atomic.Int32
	last atomic.Value // url.Values or map[string]string
}

func newTokenServer(t *testing.T, handler func(form url.Values, w http.ResponseWriter)) *tokenServer {
	t.Helper()
	ts := &tokenServer{}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.hits.Add(1)
		form := url.Values{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			m := map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&m)
			for k, v := range m {
				form.Set(k, v)
			}
			form.Set("_json", "1")
		} else {
			_ = r.ParseForm()
			form = r.PostForm
		}
		ts.last.Store(form)
		handler(form, w)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func writeToken(w http.ResponseWriter, access, refresh string, expiresIn int) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": refresh, "expires_in": expiresIn, "token_type": "Bearer"})
}

type rig struct {
	svc  *Service
	st   *store.Store
	conn *fakeConnector
	ts   *tokenServer
	now  *time.Time
}

func newRig(t *testing.T, kind tracker.Kind, jsonTokens bool, handler func(form url.Values, w http.ResponseWriter)) *rig {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	ts := newTokenServer(t, handler)
	fc := &fakeConnector{kind: kind, who: "Frankie (app)", oauth: tracker.OAuth{AuthorizeURL: "https://idp.example/authorize?existing=1", TokenURL: ts.URL,
		Scopes: []string{"read", "write"}, ScopeSeparator: ",", Params: url.Values{"actor": {"app"}}, TokenJSON: jsonTokens}}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	r := &rig{st: st, conn: fc, ts: ts, now: &now}
	r.svc = &Service{Store: st, Box: box, Connectors: map[tracker.Kind]tracker.Connector{kind: fc}, Now: func() time.Time { return now }}
	return r
}

func (r *rig) registerApp(t *testing.T, kind string) {
	t.Helper()
	sealed, err := r.svc.Box.Encrypt([]byte("the-client-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.UpsertTrackerOAuthApp(t.Context(), kind, "the-client-id", sealed, "ana"); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) oauthConnection(t *testing.T, kind string) store.TrackerConnectionRecord {
	t.Helper()
	c, err := r.st.CreateTrackerConnection(t.Context(), store.NewTrackerConnection{Name: "c-" + uuid.NewString()[:6], Kind: kind, AuthType: "oauth", CreatedBy: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAuthorizeURL(t *testing.T) { // M19, D232
	r := newRig(t, tracker.KindLinear, false, func(url.Values, http.ResponseWriter) {})
	ctx := t.Context()
	conn := r.oauthConnection(t, "linear")
	user := uuid.New()

	if _, err := r.svc.AuthorizeURL(ctx, conn.ID, user, "https://f.example/cb"); !errors.Is(err, ErrNoOAuthApp) {
		t.Fatalf("without an app err = %v, want ErrNoOAuthApp", err)
	}
	r.registerApp(t, "linear")
	raw, err := r.svc.AuthorizeURL(ctx, conn.ID, user, "https://f.example/api/trackers/oauth/callback")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host != "idp.example" || u.Path != "/authorize" {
		t.Fatalf("url = %q, %v", raw, err)
	}
	q := u.Query()
	for k, want := range map[string]string{"existing": "1", "client_id": "the-client-id", "redirect_uri": "https://f.example/api/trackers/oauth/callback",
		"response_type": "code", "scope": "read,write", "actor": "app"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if len(q.Get("state")) < 32 {
		t.Errorf("state = %q, want a long random token", q.Get("state"))
	}
	st, err := r.st.ConsumeTrackerOAuthState(ctx, q.Get("state"), *r.now)
	if err != nil || st.UserID != user || st.ConnectionID != conn.ID {
		t.Fatalf("stored state = %+v, %v", st, err)
	}
	if got := st.ExpiresAt.Sub(*r.now); got != StateTTL {
		t.Errorf("state expires in %v, want %v", got, StateTTL)
	}

	tok, _ := r.st.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "tok", Kind: "linear", AuthType: "token", SealedCredential: []byte("x")})
	if _, err := r.svc.AuthorizeURL(ctx, tok.ID, user, "https://f.example/cb"); !errors.Is(err, ErrNotOAuth) {
		t.Errorf("token connection err = %v, want ErrNotOAuth", err)
	}
}

func TestComplete(t *testing.T) { // M19, D232
	r := newRig(t, tracker.KindJira, true, func(form url.Values, w http.ResponseWriter) {
		if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" || form.Get("client_secret") != "the-client-secret" || form.Get("_json") != "1" {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
		writeToken(w, "access-1", "refresh-1", 3600)
	})
	r.conn.site, r.conn.cloud = "https://fs.atlassian.net", "cloud-9"
	ctx := t.Context()
	r.registerApp(t, "jira")
	conn := r.oauthConnection(t, "jira")
	user := uuid.New()
	start := func(who uuid.UUID) string {
		raw, err := r.svc.AuthorizeURL(ctx, conn.ID, who, "https://f.example/cb")
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(raw)
		return u.Query().Get("state")
	}

	// Another person's callback fails, and spends the state.
	state := start(user)
	if _, err := r.svc.Complete(ctx, state, uuid.New(), "the-code", "https://f.example/cb"); !errors.Is(err, ErrBadState) {
		t.Fatalf("other user err = %v, want ErrBadState", err)
	}
	if _, err := r.svc.Complete(ctx, state, user, "the-code", "https://f.example/cb"); !errors.Is(err, ErrBadState) {
		t.Fatalf("a spent state err = %v, want ErrBadState", err)
	}
	if _, err := r.svc.Complete(ctx, "nope", user, "the-code", "https://f.example/cb"); !errors.Is(err, ErrBadState) {
		t.Fatalf("unknown state err = %v, want ErrBadState", err)
	}
	if r.ts.hits.Load() != 0 {
		t.Fatalf("token endpoint was called %d times for invalid states", r.ts.hits.Load())
	}

	// An expired state fails.
	state = start(user)
	*r.now = r.now.Add(StateTTL + time.Second)
	if _, err := r.svc.Complete(ctx, state, user, "the-code", "https://f.example/cb"); !errors.Is(err, ErrBadState) {
		t.Fatalf("expired state err = %v, want ErrBadState", err)
	}

	// A refused code leaves the connection unauthorized.
	if _, err := r.svc.Complete(ctx, start(user), user, "wrong", "https://f.example/cb"); err == nil {
		t.Fatal("a refused code was accepted")
	} else {
		var rej *RejectedError
		if !errors.As(err, &rej) || rej.Code != "invalid_request" {
			t.Errorf("err = %v, want the token endpoint's rejection", err)
		}
	}
	if got, _ := r.st.GetTrackerConnection(ctx, conn.ID); got.Authorized() {
		t.Fatal("a refused code left credentials")
	}

	id, err := r.svc.Complete(ctx, start(user), user, "the-code", "https://f.example/cb")
	if err != nil || id != conn.ID {
		t.Fatalf("Complete = %v, %v", id, err)
	}
	got, _ := r.st.GetTrackerConnection(ctx, conn.ID)
	if !got.Authorized() || got.BaseURL != "https://fs.atlassian.net" || got.CloudID != "cloud-9" || got.ActsAs != "Frankie (app)" || got.NeedsReauth {
		t.Fatalf("stored = %+v", got)
	}
	if string(got.SealedCredential) == "access-1" || string(got.SealedRefreshToken) == "refresh-1" {
		t.Error("tokens are stored in the clear")
	}
	if got.TokenExpiresAt == nil || !got.TokenExpiresAt.Equal(r.now.Add(time.Hour)) {
		t.Errorf("expiry = %v, want an hour from now", got.TokenExpiresAt)
	}
	c, err := r.svc.Connection(ctx, conn.ID)
	if err != nil || c.Token != "access-1" || c.CloudID != "cloud-9" || c.Auth != "oauth" || c.Kind != tracker.KindJira {
		t.Fatalf("Connection = %+v, %v", c, err)
	}
}

func TestConnectionRefresh(t *testing.T) { // M19, D232
	var mode atomic.Value
	mode.Store("ok")
	r := newRig(t, tracker.KindJira, true, func(form url.Values, w http.ResponseWriter) {
		switch mode.Load() {
		case "revoked":
			http.Error(w, `{"error":"invalid_grant","error_description":"refresh token revoked"}`, http.StatusForbidden)
		case "down":
			http.Error(w, "bad gateway", http.StatusBadGateway)
		default:
			if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "refresh-1" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			writeToken(w, "access-2", "refresh-2", 3600)
		}
	})
	ctx := t.Context()
	r.registerApp(t, "jira")
	conn := r.oauthConnection(t, "jira")
	seal := func(s string) []byte { b, _ := r.svc.Box.Encrypt([]byte(s)); return b }
	grant := func(expires time.Time) {
		t.Helper()
		if _, err := r.st.SetTrackerTokens(ctx, store.TrackerTokens{ID: conn.ID, SealedAccess: seal("access-1"), SealedRefreshToken: seal("refresh-1"),
			ExpiresAt: &expires, CloudID: "cloud-9", BaseURL: "https://fs.atlassian.net"}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := r.svc.Connection(ctx, conn.ID); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("unauthorized err = %v, want ErrNotAuthorized", err)
	}

	// A token with time left is used as it is.
	grant(r.now.Add(time.Hour))
	if c, err := r.svc.Connection(ctx, conn.ID); err != nil || c.Token != "access-1" || r.ts.hits.Load() != 0 {
		t.Fatalf("fresh token: %+v, %v, hits %d", c, err, r.ts.hits.Load())
	}

	// A token about to expire is replaced once, however many callers ask, and
	// the rotated refresh token is kept.
	grant(r.now.Add(time.Minute))
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, err := r.svc.Connection(ctx, conn.ID); err != nil || c.Token != "access-2" {
				t.Errorf("Connection = %+v, %v", c, err)
			}
		}()
	}
	wg.Wait()
	if n := r.ts.hits.Load(); n != 1 {
		t.Errorf("token endpoint called %d times, want 1", n)
	}
	got, _ := r.st.GetTrackerConnection(ctx, conn.ID)
	if got.TokenExpiresAt == nil || !got.TokenExpiresAt.Equal(r.now.Add(time.Hour)) || got.CloudID != "cloud-9" {
		t.Errorf("after refresh: expiry %v, cloud %q", got.TokenExpiresAt, got.CloudID)
	}
	if plain, _ := r.svc.Box.Decrypt(got.SealedRefreshToken); string(plain) != "refresh-2" {
		t.Errorf("refresh token = %q, want the rotated one", plain)
	}

	// The tracker being down is no reason to ask a person again.
	mode.Store("down")
	grant(r.now.Add(time.Second))
	if _, err := r.svc.Connection(ctx, conn.ID); err == nil || errors.Is(err, ErrNeedsReauth) {
		t.Fatalf("outage err = %v, want a plain failure", err)
	}
	if got, _ := r.st.GetTrackerConnection(ctx, conn.ID); got.NeedsReauth {
		t.Fatal("an outage flagged the connection")
	}

	// A refused refresh does.
	mode.Store("revoked")
	if _, err := r.svc.Connection(ctx, conn.ID); !errors.Is(err, ErrNeedsReauth) {
		t.Fatalf("revoked err = %v, want ErrNeedsReauth", err)
	}
	if got, _ := r.st.GetTrackerConnection(ctx, conn.ID); !got.NeedsReauth {
		t.Fatal("a refused refresh did not flag the connection")
	}
	hits := r.ts.hits.Load()
	if _, err := r.svc.Connection(ctx, conn.ID); !errors.Is(err, ErrNeedsReauth) || r.ts.hits.Load() != hits {
		t.Fatalf("a flagged connection asked the tracker again: %v, hits %d -> %d", err, hits, r.ts.hits.Load())
	}
}

func TestConnectionToken(t *testing.T) { // M19: a token connection is used as it is
	r := newRig(t, tracker.KindLinear, false, func(url.Values, http.ResponseWriter) {})
	ctx := t.Context()
	sealed, hint, err := r.svc.Seal("lin_api_secret1234")
	if err != nil || hint != "••••1234" {
		t.Fatalf("Seal = %q, %v", hint, err)
	}
	rec, err := r.st.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "lin", Kind: "linear", AuthType: "token", SealedCredential: sealed, CredentialHint: hint})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.svc.Connection(ctx, rec.ID)
	if err != nil || c.Token != "lin_api_secret1234" || c.Auth != "token" || c.ID != rec.ID {
		t.Fatalf("Connection = %+v, %v", c, err)
	}
	who, err := r.svc.Test(ctx, rec.ID)
	if err != nil || who != "Frankie (app)" || len(r.conn.tests) != 1 || r.conn.tests[0].Token != "lin_api_secret1234" {
		t.Fatalf("Test = %q, %v", who, err)
	}
	if got, _ := r.st.GetTrackerConnection(ctx, rec.ID); got.ActsAs != "Frankie (app)" {
		t.Errorf("acts as = %q", got.ActsAs)
	}
	r.conn.scopes = []tracker.Scope{{Key: "FL", Name: "Frankie"}}
	if sc, err := r.svc.Scopes(ctx, rec.ID); err != nil || len(sc) != 1 || sc[0].Key != "FL" {
		t.Fatalf("Scopes = %+v, %v", sc, err)
	}
	other := &Service{Store: r.st, Box: r.svc.Box}
	if _, err := other.Test(ctx, rec.ID); !errors.Is(err, ErrNoConnector) {
		t.Errorf("without a connector err = %v, want ErrNoConnector", err)
	}
	noKey := &Service{Store: r.st, Connectors: r.svc.Connectors}
	if _, err := noKey.Connection(ctx, rec.ID); !errors.Is(err, ErrNoKey) {
		t.Errorf("without a key err = %v, want ErrNoKey", err)
	}
}

func TestProjectTracker(t *testing.T) { // M19, D213 (1): nil connection is the git host
	r := newRig(t, tracker.KindLinear, false, func(url.Values, http.ResponseWriter) {})
	ctx := t.Context()
	p, err := r.st.CreateProject(ctx, "p1", "pone")
	if err != nil {
		t.Fatal(err)
	}
	conn, scope, filter, err := r.svc.ProjectTracker(ctx, p.ID)
	if err != nil || conn != nil || scope != "" || filter != "" {
		t.Fatalf("default = %+v %q %q, %v", conn, scope, filter, err)
	}
	sealed, _, _ := r.svc.Seal("key-abcd")
	rec, _ := r.st.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "lin", Kind: "linear", AuthType: "token", SealedCredential: sealed})
	if _, err := r.st.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &rec.ID, Scope: "FL", Filter: "{}"}, "ana"); err != nil {
		t.Fatal(err)
	}
	conn, scope, filter, err = r.svc.ProjectTracker(ctx, p.ID)
	if err != nil || conn == nil || conn.Token != "key-abcd" || conn.Kind != tracker.KindLinear || scope != "FL" || filter != "{}" {
		t.Fatalf("ProjectTracker = %+v %q %q, %v", conn, scope, filter, err)
	}
	if _, _, _, err := r.svc.ProjectTracker(ctx, uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown project err = %v, want ErrNotFound", err)
	}
}
