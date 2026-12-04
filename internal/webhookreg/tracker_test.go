package webhookreg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
)

// hookCall is one EnsureWebhook a fake tracker received.
type hookCall struct {
	conn          uuid.UUID
	scope, url, s string
}

// trackerFake stands in for the connectors: it answers EnsureWebhook per scope
// and, for a connection, can refuse to load it.
type trackerFake struct {
	mu      sync.Mutex
	calls   []hookCall
	expires map[string]time.Time // by scope; absent means a webhook that does not expire
	fail    map[string]error     // by scope
	noConn  map[uuid.UUID]error  // Connection fails
	kinds   map[tracker.Kind]bool
	kindOf  map[uuid.UUID]tracker.Kind // a connection's kind
}

func (f *trackerFake) Connector(kind tracker.Kind) (tracker.Connector, error) {
	if !f.kinds[kind] {
		return nil, errors.New("no connector")
	}
	return fakeConnector{f: f, kind: kind}, nil
}

func (f *trackerFake) Connection(_ context.Context, id uuid.UUID) (tracker.Connection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.noConn[id]; err != nil {
		return tracker.Connection{}, err
	}
	return tracker.Connection{ID: id, Kind: f.kindOf[id]}, nil
}

func (f *trackerFake) callList() []hookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hookCall(nil), f.calls...)
}

// fakeConnector implements the part of tracker.Connector the registrar uses.
type fakeConnector struct {
	tracker.Connector
	f    *trackerFake
	kind tracker.Kind
}

func (c fakeConnector) Kind() tracker.Kind { return c.kind }

func (c fakeConnector) Registrar(conn tracker.Connection) tracker.Registrar {
	return fakeRegistrar{f: c.f, conn: conn.ID}
}

type fakeRegistrar struct {
	f    *trackerFake
	conn uuid.UUID
}

func (r fakeRegistrar) EnsureWebhook(_ context.Context, scope, url, secret string) (time.Time, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	r.f.calls = append(r.f.calls, hookCall{conn: r.conn, scope: scope, url: url, s: secret})
	if err := r.f.fail[scope]; err != nil {
		return time.Time{}, err
	}
	return r.f.expires[scope], nil
}

type trackerRig struct {
	reg   *TrackerRegistrar
	st    *store.Store
	box   *secrets.Box
	fake  *trackerFake
	clock time.Time
	// linear and jira are token connections (Linear with scope ENG; Jira with
	// FS and OPS); oauth is a Jira OAuth connection with scope APP.
	linear, jira, oauth store.TrackerConnectionRecord
}

func newTrackerRig(t *testing.T, publicURL string) *trackerRig {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &trackerRig{st: st, box: box, clock: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC),
		fake: &trackerFake{expires: map[string]time.Time{}, fail: map[string]error{}, noConn: map[uuid.UUID]error{}, kindOf: map[uuid.UUID]tracker.Kind{},
			kinds: map[tracker.Kind]bool{tracker.KindJira: true, tracker.KindLinear: true}}}
	prefixes := 0
	mk := func(name, kind, auth string, authorized bool, scopes ...string) store.TrackerConnectionRecord {
		in := store.NewTrackerConnection{Name: name, Kind: kind, AuthType: auth}
		if authorized {
			in.SealedCredential = []byte("sealed")
		}
		c, err := st.CreateTrackerConnection(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range scopes {
			prefixes++
			p, err := st.CreateProject(t.Context(), name+scope, "p"+string(rune('a'+prefixes)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: scope}, "test"); err != nil {
				t.Fatal(err)
			}
		}
		c, err = st.GetTrackerConnection(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		r.fake.kindOf[c.ID] = tracker.Kind(kind)
		return c
	}
	r.linear = mk("linear", "linear", "token", true, "ENG")
	r.jira = mk("jira", "jira", "token", true, "FS", "OPS")
	r.oauth = mk("jira-oauth", "jira", "oauth", true, "APP")
	mk("jira-unused", "jira", "token", true)                // no project uses it
	mk("jira-unauthorized", "jira", "oauth", false, "NOPE") // nobody connected it
	sealed, err := box.Encrypt([]byte("app-client-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertTrackerOAuthApp(t.Context(), "jira", "cid", sealed, "test"); err != nil {
		t.Fatal(err)
	}
	r.reg = &TrackerRegistrar{Store: st, Conns: r.fake, Secrets: box, PublicURL: publicURL,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return r.clock }}
	return r
}

func (r *trackerRig) record(t *testing.T, id uuid.UUID) store.TrackerConnectionRecord {
	t.Helper()
	c, err := r.st.GetTrackerConnection(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *trackerRig) secretOf(t *testing.T, c store.TrackerConnectionRecord) string {
	t.Helper()
	plain, err := r.box.Decrypt(r.record(t, c.ID).SealedWebhookSecret)
	if err != nil {
		t.Fatal(err)
	}
	return string(plain)
}

func TestTrackerRegisterEnsuresEachScopeWithTheStoredSecret(t *testing.T) { // M19, D238
	r := newTrackerRig(t, "https://hooks.example.com/")
	soon, later := r.clock.Add(10*24*time.Hour), r.clock.Add(30*24*time.Hour)
	r.fake.expires["FS"], r.fake.expires["OPS"] = later, soon

	res, err := r.reg.Register(t.Context(), r.jira)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Scope != "FS" || res[1].Scope != "OPS" || res[0].Status != store.WebhookRegistered || res[1].Status != store.WebhookRegistered {
		t.Fatalf("results = %+v", res)
	}
	secret := r.secretOf(t, r.jira)
	want := "https://hooks.example.com/hooks/" + r.jira.ID.String()
	calls := r.fake.callList()
	if len(calls) != 2 || calls[0] != (hookCall{r.jira.ID, "FS", want, secret}) || calls[1] != (hookCall{r.jira.ID, "OPS", want, secret}) {
		t.Errorf("calls = %+v, want FS and OPS with %s and the stored secret", calls, want)
	}
	rec := r.record(t, r.jira.ID)
	if rec.WebhookExpiresAt == nil || !rec.WebhookExpiresAt.Equal(soon) || rec.WebhookError != "" {
		t.Errorf("stored expiry %v, error %q; want the earliest expiry %v and no error", rec.WebhookExpiresAt, rec.WebhookError, soon)
	}

	// The secret is kept: registering again signs with the same one.
	if _, err := r.reg.Register(t.Context(), r.record(t, r.jira.ID)); err != nil {
		t.Fatal(err)
	}
	if calls = r.fake.callList(); calls[2].s != secret || r.secretOf(t, r.jira) != secret {
		t.Error("a second registration changed the webhook secret")
	}
}

func TestTrackerRegisterRecordsNoExpiryForWebhooksThatLastForever(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	if _, err := r.reg.Register(t.Context(), r.linear); err != nil {
		t.Fatal(err)
	}
	if rec := r.record(t, r.linear.ID); rec.WebhookExpiresAt != nil || rec.WebhookError != "" || len(rec.SealedWebhookSecret) == 0 {
		t.Errorf("record = expiry %v, error %q, secret set %v", rec.WebhookExpiresAt, rec.WebhookError, len(rec.SealedWebhookSecret) > 0)
	}
}

// Atlassian signs an OAuth app's webhooks with the app's client secret.
func TestTrackerRegisterJiraOAuthSignsWithTheAppSecret(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	if _, err := r.reg.Register(t.Context(), r.oauth); err != nil {
		t.Fatal(err)
	}
	calls := r.fake.callList()
	if len(calls) != 1 || calls[0].s != "app-client-secret" {
		t.Errorf("calls = %+v, want one signed with the OAuth app's client secret", calls)
	}
	if rec := r.record(t, r.oauth.ID); len(rec.SealedWebhookSecret) != 0 {
		t.Error("a connection of its own secret was generated beside the app's")
	}
	if err := r.st.DeleteTrackerOAuthApp(t.Context(), "jira"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.Register(t.Context(), r.oauth); err == nil {
		t.Error("registered without an OAuth app to sign with")
	}
	if rec := r.record(t, r.oauth.ID); rec.WebhookError == "" {
		t.Error("the missing app was not recorded as the connection's webhook error")
	}
}

func TestTrackerRegisterRecordsAndClearsErrors(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	exp := r.clock.Add(30 * 24 * time.Hour)
	r.fake.expires["FS"] = exp
	r.fake.fail["OPS"] = errors.New("403 site admin required")

	res, err := r.reg.Register(t.Context(), r.jira)
	if err != nil {
		t.Fatalf("a scope the tracker refuses is its result, not an error of the call: %v", err)
	}
	if res[0].Status != store.WebhookRegistered || res[1].Status != store.WebhookError || res[1].Message != "403 site admin required" {
		t.Errorf("results = %+v", res)
	}
	rec := r.record(t, r.jira.ID)
	if rec.WebhookError != "OPS: 403 site admin required" || rec.WebhookExpiresAt == nil || !rec.WebhookExpiresAt.Equal(exp) {
		t.Errorf("record = error %q, expiry %v; want OPS's error and FS's expiry", rec.WebhookError, rec.WebhookExpiresAt)
	}

	delete(r.fake.fail, "OPS")
	if _, err := r.reg.Register(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if rec = r.record(t, r.jira.ID); rec.WebhookError != "" {
		t.Errorf("error after a clean registration = %q, want it cleared", rec.WebhookError)
	}
}

func TestTrackerRegisterFailuresBeforeAnyScope(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	r.fake.noConn[r.jira.ID] = errors.New("the connection needs to be authorized again")
	if _, err := r.reg.Register(t.Context(), r.jira); err == nil {
		t.Fatal("registered a connection that cannot be loaded")
	}
	if rec := r.record(t, r.jira.ID); rec.WebhookError != "the connection needs to be authorized again" {
		t.Errorf("error = %q, want the reason recorded", rec.WebhookError)
	}
	if len(r.fake.callList()) != 0 {
		t.Error("the tracker was called without a connection")
	}

	r.fake.kinds[tracker.KindLinear] = false
	if _, err := r.reg.Register(t.Context(), r.linear); !errors.Is(err, ErrTrackerNoConnector) {
		t.Errorf("err = %v, want ErrTrackerNoConnector", err)
	}

	none := newTrackerRig(t, "")
	if _, err := none.reg.Register(t.Context(), none.jira); !errors.Is(err, ErrNoPublicURL) {
		t.Errorf("without a public URL err = %v, want ErrNoPublicURL", err)
	}
}

func TestTrackerReconcileRegistersUsedAuthorizedConnectionsOnce(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	// linear (1 scope), jira (2) and the OAuth connection (1); not the one no
	// project uses nor the one nobody authorized.
	if got := len(r.fake.callList()); got != 4 {
		t.Fatalf("calls = %+v, want 4", r.fake.callList())
	}
	// Nothing changed, so the next pass registers nothing.
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := len(r.fake.callList()); got != 4 {
		t.Errorf("a second pass made %d calls, want none more", got-4)
	}

	// A project that takes a new scope gets its webhook at the next pass.
	p, err := r.st.CreateProject(t.Context(), "third", "thr")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &r.linear.ID, Scope: "OPS2"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := r.fake.callList()
	if len(calls) != 6 || calls[4].conn != r.linear.ID || calls[5].conn != r.linear.ID {
		t.Errorf("calls after a new scope = %+v, want the linear connection's two scopes registered again", calls[4:])
	}
}

func TestTrackerReconcileRetriesFailuresAndSkipsWhatCannotRegister(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	r.fake.kinds[tracker.KindLinear] = false // no connector: skipped, not an error
	r.fake.fail["FS"] = errors.New("boom")
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatalf("a scope's failure is recorded, not returned: %v", err)
	}
	if rec := r.record(t, r.jira.ID); rec.WebhookError == "" {
		t.Fatal("the failure of FS was not recorded")
	}
	if rec := r.record(t, r.linear.ID); rec.WebhookError != "" || len(rec.SealedWebhookSecret) != 0 {
		t.Error("a connection without a connector was touched")
	}
	before := len(r.fake.callList())
	delete(r.fake.fail, "FS")
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls := r.fake.callList(); len(calls) != before+2 {
		t.Errorf("a failed connection was not tried again: %d calls after %d", len(calls), before)
	}
	if rec := r.record(t, r.jira.ID); rec.WebhookError != "" {
		t.Errorf("error after the retry = %q", rec.WebhookError)
	}

}

// Jira's OAuth webhooks expire after 30 days; one inside a week of its expiry
// is registered again, at most daily (D213 (3)).
func TestTrackerReconcileRefreshesExpiringWebhooksDaily(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	r.fake.expires["APP"] = r.clock.Add(30 * 24 * time.Hour)
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		n := 0
		for _, c := range r.fake.callList() {
			if c.conn == r.oauth.ID {
				n++
			}
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("calls for the OAuth connection = %d, want 1", count())
	}
	// The tracker keeps answering the same expiry, so the webhook stays near it.
	for _, step := range []struct {
		advance time.Duration
		want    int
	}{
		{time.Hour, 1},           // far from the expiry
		{24 * 24 * time.Hour, 2}, // day 24: inside the last week and last registered 24 days ago
		{time.Hour, 2},           // registered an hour ago: wait
		{24 * time.Hour, 3},      // a day since: again
	} {
		r.clock = r.clock.Add(step.advance)
		if err := r.reg.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := count(); got != step.want {
			t.Fatalf("after %v: calls = %d, want %d", step.advance, got, step.want)
		}
	}
}

func TestTrackerReconcileNeedsAPublicURL(t *testing.T) {
	r := newTrackerRig(t, "")
	if err := r.reg.Reconcile(t.Context()); !errors.Is(err, ErrNoPublicURL) {
		t.Errorf("err = %v, want ErrNoPublicURL", err)
	}
}

func TestTrackerRunReconcilesOnStart(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.reg.Run(ctx, time.Hour)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if len(r.fake.callList()) == 4 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("Run did not register the webhooks on start: %+v", r.fake.callList())
}

// A Linear OAuth connection authorizes as the app and cannot create webhooks:
// the administrator sets the URL in Linear's app settings and pastes the
// signing secret into Frankie (D241).
func TestTrackerRegisterLinearOAuthIsSetInTheAppSettings(t *testing.T) {
	r := newTrackerRig(t, "https://hooks.example.com")
	c, err := r.st.CreateTrackerConnection(t.Context(), store.NewTrackerConnection{Name: "linear-oauth", Kind: "linear", AuthType: "oauth", SealedCredential: []byte("sealed")})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.kindOf[c.ID] = tracker.KindLinear
	p, err := r.st.CreateProject(t.Context(), "app project", "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: "FL"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetTrackerWebhookResult(t.Context(), c.ID, nil, "FL: left over from an earlier attempt"); err != nil {
		t.Fatal(err)
	}
	rec := r.record(t, c.ID)
	if !AppManaged(rec) || AppManaged(r.linear) || AppManaged(r.oauth) {
		t.Fatalf("AppManaged: linear oauth %v, linear token %v, jira oauth %v; want only the first", AppManaged(rec), AppManaged(r.linear), AppManaged(r.oauth))
	}

	res, err := r.reg.Register(t.Context(), rec)
	if err != nil {
		t.Fatalf("register: %v, want none", err)
	}
	if len(res) != 1 || res[0].Scope != "FL" || res[0].Status != StatusAppManaged || res[0].Message != AppManagedMessage {
		t.Errorf("results = %+v", res)
	}
	for _, call := range r.fake.callList() {
		if call.conn == c.ID {
			t.Errorf("EnsureWebhook called for an app-managed connection: %+v", call)
		}
	}
	got := r.record(t, c.ID)
	if got.WebhookError != "" || len(got.SealedWebhookSecret) != 0 {
		t.Errorf("after registering: error %q, secret set %v; want a cleared error and no generated secret", got.WebhookError, len(got.SealedWebhookSecret) > 0)
	}

	// A pass leaves it alone too, with the other connections registered as before.
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, call := range r.fake.callList() {
		if call.conn == c.ID {
			t.Errorf("a reconcile pass registered an app-managed connection: %+v", call)
		}
	}
}
