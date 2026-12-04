package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
	"github.com/misarescu/frankie/internal/webhookreg"
)

// fakeTrackerConnector answers for a tracker kind without a network.
type fakeTrackerConnector struct {
	kind   tracker.Kind
	oauth  tracker.OAuth
	scopes []tracker.Scope
	reg    tracker.Registrar
}

func (f *fakeTrackerConnector) Kind() tracker.Kind { return f.kind }
func (f *fakeTrackerConnector) Tracker(tracker.Connection, string) (tracker.Tracker, error) {
	return nil, nil
}
func (f *fakeTrackerConnector) Test(_ context.Context, c tracker.Connection) (string, error) {
	return "bot via " + c.Token[:3], nil
}
func (f *fakeTrackerConnector) Scopes(context.Context, tracker.Connection) ([]tracker.Scope, error) {
	return f.scopes, nil
}
func (f *fakeTrackerConnector) OAuth() tracker.OAuth { return f.oauth }
func (f *fakeTrackerConnector) Authorized(_ context.Context, c tracker.Connection) (tracker.Connection, error) {
	if f.kind == tracker.KindJira {
		c.BaseURL, c.CloudID = "https://fs.atlassian.net", "cloud-1"
	}
	return c, nil
}
func (f *fakeTrackerConnector) Decoder() tracker.Decoder                       { return nil }
func (f *fakeTrackerConnector) Registrar(tracker.Connection) tracker.Registrar { return f.reg }

// hookRecorder is a tracker's webhook API: it records what it was asked to
// register and fails for the scope in fail.
type hookRecorder struct {
	calls []string // "scope url"
	fail  string
}

func (h *hookRecorder) EnsureWebhook(_ context.Context, scope, url, _ string) (time.Time, error) {
	h.calls = append(h.calls, scope+" "+url)
	if scope == h.fail {
		return time.Time{}, errors.New("403 forbidden")
	}
	return time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), nil
}

type trackerEnv struct {
	st     *store.Store
	srv    *httptest.Server
	tokens *httptest.Server
	member string
	hooks  *hookRecorder
}

func newTrackerEnv(t *testing.T) *trackerEnv {
	t.Helper()
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("code") != "good-code" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acc-token", "refresh_token": "ref-token", "expires_in": 3600})
	}))
	t.Cleanup(tokens.Close)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	env := &trackerEnv{tokens: tokens, hooks: &hookRecorder{}}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		s.Secrets = box
		s.TrackerConns = &trackerconn.Service{Store: s.Store, Box: box, Connectors: map[tracker.Kind]tracker.Connector{
			tracker.KindLinear: &fakeTrackerConnector{kind: tracker.KindLinear, reg: env.hooks, scopes: []tracker.Scope{{Key: "FL", Name: "Frankie"}, {Key: "OPS", Name: "Ops"}},
				oauth: tracker.OAuth{AuthorizeURL: "https://linear.example/oauth/authorize", TokenURL: tokens.URL, Scopes: []string{"read", "write"}, ScopeSeparator: ",",
					Params: url.Values{"actor": {"app"}}}},
		}}
		s.TrackerWebhooks = &webhookreg.TrackerRegistrar{Store: s.Store, Conns: s.TrackerConns, Secrets: box, PublicURL: "https://frankie.example",
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	})
	env.st, env.srv = st, srv
	_, env.member = createUserWithToken(t, st, "member", "secret-pass-2", domain.PresetMember)
	return env
}

func (e *trackerEnv) do(t *testing.T, tok, method, path, body string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewBufferString(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestTrackersAPI(t *testing.T) { // M19, D213, D237
	e := newTrackerEnv(t)

	// Administrators only, on every route.
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/trackers"}, {"POST", "/api/trackers"}, {"PATCH", "/api/trackers/" + uuid.NewString()},
		{"DELETE", "/api/trackers/" + uuid.NewString()}, {"POST", "/api/trackers/" + uuid.NewString() + "/test"},
		{"GET", "/api/trackers/" + uuid.NewString() + "/scopes"}, {"GET", "/api/tracker-oauth-apps"},
		{"PUT", "/api/tracker-oauth-apps/linear"}, {"DELETE", "/api/tracker-oauth-apps/linear"},
	} {
		if code, _ := e.do(t, e.member, c.method, c.path, "{}"); code != http.StatusForbidden {
			t.Errorf("%s %s as a member = %d, want 403", c.method, c.path, code)
		}
	}

	for name, body := range map[string]string{
		"no kind":              `{"name":"a","auth":"token","credential":"x"}`,
		"unknown kind":         `{"name":"a","kind":"github","auth":"token","credential":"x"}`,
		"no auth":              `{"name":"a","kind":"linear","credential":"x"}`,
		"no name":              `{"name":" ","kind":"linear","auth":"token","credential":"x"}`,
		"no credential":        `{"name":"a","kind":"linear","auth":"token"}`,
		"oauth with a token":   `{"name":"a","kind":"linear","auth":"oauth","credential":"x"}`,
		"linear with a site":   `{"name":"a","kind":"linear","auth":"token","credential":"x","base_url":"https://x.atlassian.net"}`,
		"jira without a site":  `{"name":"a","kind":"jira","auth":"token","credential":"x","username":"a@b.c"}`,
		"jira without a email": `{"name":"a","kind":"jira","auth":"token","credential":"x","base_url":"https://x.atlassian.net"}`,
		"jira bad site":        `{"name":"a","kind":"jira","auth":"token","credential":"x","base_url":"ftp://x","username":"a@b.c"}`,
		"jira oauth with mail": `{"name":"a","kind":"jira","auth":"oauth","username":"a@b.c"}`,
	} {
		if code, out := e.do(t, testToken, "POST", "/api/trackers", body); code != http.StatusBadRequest {
			t.Errorf("%s: POST = %d %s, want 400", name, code, out)
		}
	}

	code, out := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear main","kind":"linear","auth":"token","credential":"lin_api_key_9876"}`)
	var lin trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &lin) != nil || lin.Kind != "linear" || lin.CredentialHint != "••••9876" || !lin.Authorized || !lin.Connector {
		t.Fatalf("create = %d %s", code, out)
	}
	if strings.Contains(string(out), "lin_api_key") {
		t.Error("the response carries the credential")
	}
	if code, _ := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear main","kind":"linear","auth":"token","credential":"x"}`); code != http.StatusConflict {
		t.Errorf("duplicate name = %d, want 409", code)
	}
	code, out = e.do(t, testToken, "POST", "/api/trackers", `{"name":"Jira FS","kind":"jira","auth":"oauth","base_url":"https://fs.atlassian.net/"}`)
	var jira trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &jira) != nil || jira.Authorized || jira.BaseURL != "https://fs.atlassian.net" || jira.Connector {
		t.Fatalf("create oauth = %d %s", code, out)
	}

	code, out = e.do(t, testToken, "GET", "/api/trackers", "")
	var list []trackerJSON
	if code != http.StatusOK || json.Unmarshal(out, &list) != nil || len(list) != 2 {
		t.Fatalf("list = %d %s", code, out)
	}

	// Rotate the token, rename, and keep the secret out of the answer.
	code, out = e.do(t, testToken, "PATCH", "/api/trackers/"+lin.ID.String(), `{"name":"Linear primary","credential":"lin_api_key_1111"}`)
	var upd trackerJSON
	if code != http.StatusOK || json.Unmarshal(out, &upd) != nil || upd.Name != "Linear primary" || upd.CredentialHint != "••••1111" {
		t.Fatalf("update = %d %s", code, out)
	}
	if code, _ := e.do(t, testToken, "PATCH", "/api/trackers/"+jira.ID.String(), `{"credential":"x"}`); code != http.StatusBadRequest {
		t.Errorf("a token for an OAuth connection = %d, want 400", code)
	}
	if code, _ := e.do(t, testToken, "PATCH", "/api/trackers/"+jira.ID.String(), `{"name":"Linear primary"}`); code != http.StatusConflict {
		t.Errorf("rename onto another's name = %d, want 409", code)
	}
	if code, _ := e.do(t, testToken, "PATCH", "/api/trackers/"+uuid.NewString(), `{"name":"x"}`); code != http.StatusNotFound {
		t.Errorf("update of an unknown connection = %d, want 404", code)
	}

	// Test and scopes go through the connector with the decrypted credential.
	code, out = e.do(t, testToken, "POST", "/api/trackers/"+lin.ID.String()+"/test", "")
	var tr struct {
		OK      bool   `json:"ok"`
		Summary string `json:"summary"`
		Error   string `json:"error"`
	}
	if code != http.StatusOK || json.Unmarshal(out, &tr) != nil || !tr.OK || tr.Summary != "bot via lin" {
		t.Fatalf("test = %d %s", code, out)
	}
	code, out = e.do(t, testToken, "GET", "/api/trackers/"+lin.ID.String()+"/scopes", "")
	var scopes []scopeJSON
	if code != http.StatusOK || json.Unmarshal(out, &scopes) != nil || len(scopes) != 2 || scopes[0].Key != "FL" {
		t.Fatalf("scopes = %d %s", code, out)
	}
	// Unauthorized OAuth connection: the test says so, scopes are 409; no connector is 503.
	code, out = e.do(t, testToken, "POST", "/api/trackers/"+jira.ID.String()+"/test", "")
	if code != http.StatusOK || json.Unmarshal(out, &tr) != nil || tr.OK || !strings.Contains(tr.Error, "authorized") {
		t.Fatalf("test of an unauthorized connection = %d %s", code, out)
	}
	if code, _ := e.do(t, testToken, "GET", "/api/trackers/"+jira.ID.String()+"/scopes", ""); code != http.StatusConflict {
		t.Errorf("scopes of an unauthorized connection = %d, want 409", code)
	}

	// A project that names a connection holds it.
	p, _ := e.st.CreateProject(t.Context(), "tracker-proj", "tp")
	if code, out := e.do(t, testToken, "PUT", "/api/projects/tp/tracker", `{"connection_id":"`+lin.ID.String()+`","scope":"FL"}`); code != http.StatusOK {
		t.Fatalf("put project tracker = %d %s", code, out)
	}
	code, out = e.do(t, testToken, "DELETE", "/api/trackers/"+lin.ID.String(), "")
	if code != http.StatusConflict || !strings.Contains(string(out), p.Name) {
		t.Fatalf("delete of a used connection = %d %s, want 409 naming the project", code, out)
	}
	e.do(t, testToken, "PUT", "/api/projects/tp/tracker", `{"connection_id":null}`)
	if code, _ := e.do(t, testToken, "DELETE", "/api/trackers/"+lin.ID.String(), ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", code)
	}
	if code, _ := e.do(t, testToken, "DELETE", "/api/trackers/"+lin.ID.String(), ""); code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", code)
	}

	// Who did what is recorded.
	changes, _ := e.st.ListSettingsChanges(t.Context())
	kinds := map[string]bool{}
	for _, c := range changes {
		kinds[c.Kind] = true
		if c.Actor != testActorName {
			t.Errorf("change %s by %q, want %q", c.Kind, c.Actor, testActorName)
		}
	}
	for _, k := range []string{"tracker.created", "tracker.updated", "tracker.deleted", "project.tracker_changed"} {
		if !kinds[k] {
			t.Errorf("no %s recorded (have %v)", k, kinds)
		}
	}
}

func TestTrackerOAuthAppsAPI(t *testing.T) { // M19, D232
	e := newTrackerEnv(t)
	code, out := e.do(t, testToken, "GET", "/api/tracker-oauth-apps", "")
	var apps []trackerOAuthAppJSON
	if code != http.StatusOK || json.Unmarshal(out, &apps) != nil || len(apps) != 2 || apps[0].Kind != "jira" || apps[0].Registered {
		t.Fatalf("list = %d %s", code, out)
	}
	if !strings.HasSuffix(apps[0].CallbackURL, "/api/trackers/oauth/callback") || !strings.HasPrefix(apps[0].CallbackURL, "http") {
		t.Errorf("callback url = %q", apps[0].CallbackURL)
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/github", `{"client_id":"a","client_secret":"b"}`); code != http.StatusNotFound {
		t.Errorf("unknown kind = %d, want 404", code)
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/linear", `{"client_id":"a"}`); code != http.StatusBadRequest {
		t.Errorf("first save without a secret = %d, want 400", code)
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/linear", `{"client_secret":"b"}`); code != http.StatusBadRequest {
		t.Errorf("save without a client id = %d, want 400", code)
	}
	code, out = e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/linear", `{"client_id":"cid-1","client_secret":"super-secret"}`)
	var app trackerOAuthAppJSON
	if code != http.StatusOK || json.Unmarshal(out, &app) != nil || !app.Registered || app.ClientID != "cid-1" || strings.Contains(string(out), "super-secret") {
		t.Fatalf("put = %d %s", code, out)
	}
	// A client id change keeps the sealed secret.
	if code, _ := e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/linear", `{"client_id":"cid-2"}`); code != http.StatusOK {
		t.Fatalf("put without a secret = %d", code)
	}
	rec, _ := e.st.GetTrackerOAuthApp(t.Context(), "linear")
	if rec.ClientID != "cid-2" || len(rec.SealedClientSecret) == 0 {
		t.Fatalf("stored = %+v", rec)
	}
	code, out = e.do(t, testToken, "GET", "/api/tracker-oauth-apps/linear", "")
	if code != http.StatusOK || json.Unmarshal(out, &app) != nil || app.ClientID != "cid-2" {
		t.Fatalf("get = %d %s", code, out)
	}
	if code, _ := e.do(t, testToken, "DELETE", "/api/tracker-oauth-apps/linear", ""); code != http.StatusNoContent {
		t.Errorf("delete = %d, want 204", code)
	}
	if code, _ := e.do(t, testToken, "DELETE", "/api/tracker-oauth-apps/linear", ""); code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", code)
	}
}

// sessionClient signs in as the default test admin and does not follow
// redirects, so a test reads where the API sends the browser.
func (e *trackerEnv) sessionClient(t *testing.T) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+"/api/auth/login",
		strings.NewReader(`{"username":"test-admin","password":"correct horse battery staple"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	return c
}

// hop is what a request answered, its body already closed.
type hop struct {
	StatusCode int
	Header     http.Header
}

func (e *trackerEnv) get(t *testing.T, c *http.Client, path string) hop {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+path, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return hop{StatusCode: resp.StatusCode, Header: resp.Header}
}

func TestTrackerOAuthFlow(t *testing.T) { // M19, D232
	e := newTrackerEnv(t)
	code, out := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear app","kind":"linear","auth":"oauth"}`)
	var conn trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &conn) != nil || conn.OAuthApp {
		t.Fatalf("create = %d %s", code, out)
	}
	browser := e.sessionClient(t)
	start := "/api/trackers/" + conn.ID.String() + "/oauth/start"

	// An API token has no browser to send.
	if code, _ := e.do(t, testToken, "GET", start, ""); code != http.StatusForbidden {
		t.Errorf("start with an API token = %d, want 403", code)
	}
	// Without an app the person lands back on the page with the reason.
	if resp := e.get(t, browser, start); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/settings/trackers?error=no_oauth_app" {
		t.Fatalf("start without an app = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	e.do(t, testToken, "PUT", "/api/tracker-oauth-apps/linear", `{"client_id":"cid","client_secret":"sec"}`)

	resp := e.get(t, browser, start)
	loc, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || loc.Host != "linear.example" {
		t.Fatalf("start = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	q := loc.Query()
	if q.Get("client_id") != "cid" || q.Get("scope") != "read,write" || q.Get("actor") != "app" || q.Get("response_type") != "code" ||
		q.Get("redirect_uri") != e.srv.URL+"/api/trackers/oauth/callback" {
		t.Fatalf("authorize query = %v", q)
	}
	state := q.Get("state")

	callback := "/api/trackers/oauth/callback"
	// No session: sent to sign in. A wrong state, a missing code and a refusal
	// each end on the page with their reason.
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp := e.get(t, anon, callback+"?code=good-code&state="+state); resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Errorf("callback without a session = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := e.get(t, browser, callback+"?code=good-code&state=forged"); resp.Header.Get("Location") != "/settings/trackers?error=invalid_state" {
		t.Errorf("forged state -> %q", resp.Header.Get("Location"))
	}
	if resp := e.get(t, browser, callback+"?state="+state); resp.Header.Get("Location") != "/settings/trackers?error=missing_code" {
		t.Errorf("missing code -> %q", resp.Header.Get("Location"))
	}
	if resp := e.get(t, browser, callback+"?error=access_denied&state="+state); resp.Header.Get("Location") != "/settings/trackers?error=denied" {
		t.Errorf("denied -> %q", resp.Header.Get("Location"))
	}
	// The denial spent the state; start again and use a bad code, then a good one.
	state = stateOf(t, e.get(t, browser, start))
	if resp := e.get(t, browser, callback+"?code=bad&state="+state); resp.Header.Get("Location") != "/settings/trackers?error=exchange_failed" {
		t.Errorf("bad code -> %q", resp.Header.Get("Location"))
	}
	state = stateOf(t, e.get(t, browser, start))
	resp = e.get(t, browser, callback+"?code=good-code&state="+state)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/settings/trackers?connected="+conn.ID.String() {
		t.Fatalf("callback = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := e.get(t, browser, callback+"?code=good-code&state="+state); resp.Header.Get("Location") != "/settings/trackers?error=invalid_state" {
		t.Errorf("replayed state -> %q", resp.Header.Get("Location"))
	}

	rec, err := e.st.GetTrackerConnection(t.Context(), conn.ID)
	if err != nil || !rec.Authorized() || rec.NeedsReauth || rec.TokenExpiresAt == nil || strings.Contains(string(rec.SealedCredential), "acc-token") {
		t.Fatalf("stored = %+v, %v", rec, err)
	}
	code, out = e.do(t, testToken, "POST", "/api/trackers/"+conn.ID.String()+"/test", "")
	if code != http.StatusOK || !strings.Contains(string(out), `"ok":true`) || !strings.Contains(string(out), "bot via acc") {
		t.Fatalf("test after connect = %d %s", code, out)
	}
}

func stateOf(t *testing.T, resp hop) string {
	t.Helper()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || loc.Query().Get("state") == "" {
		t.Fatalf("no state in %q", resp.Header.Get("Location"))
	}
	return loc.Query().Get("state")
}

func TestProjectTrackerAPI(t *testing.T) { // M19, D213 (1), D231 (4)
	e := newTrackerEnv(t)
	_, _ = e.st.CreateProject(t.Context(), "alpha", "alp")
	_, _ = e.st.CreateProject(t.Context(), "beta", "bet")
	code, out := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear","kind":"linear","auth":"token","credential":"lin_key"}`)
	var lin trackerJSON
	_ = json.Unmarshal(out, &lin)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	code, out = e.do(t, testToken, "POST", "/api/trackers", `{"name":"Jira","kind":"jira","auth":"token","credential":"jt","base_url":"https://fs.atlassian.net","username":"a@b.c"}`)
	var jira trackerJSON
	_ = json.Unmarshal(out, &jira)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	put := func(prefix, body string) (int, string) {
		code, out := e.do(t, testToken, "PUT", "/api/projects/"+prefix+"/tracker", body)
		return code, string(out)
	}
	conn := func(id uuid.UUID) string { return `"connection_id":"` + id.String() + `"` }

	code, out = e.do(t, testToken, "GET", "/api/projects/alp/tracker", "")
	var got projectTrackerJSON
	if code != http.StatusOK || json.Unmarshal(out, &got) != nil || got.ConnectionID != nil || got.Scope != "" || got.IssueCount != 0 {
		t.Fatalf("default = %d %s", code, out)
	}
	if code, _ := e.do(t, testToken, "GET", "/api/projects/nope/tracker", ""); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}

	for name, c := range map[string]struct {
		body string
		want int
	}{
		"scope without a connection": {`{"scope":"FL"}`, 400},
		"no scope":                   {`{` + conn(lin.ID) + `}`, 400},
		"unknown connection":         {`{"connection_id":"` + uuid.NewString() + `","scope":"FL"}`, 400},
		"scope the tracker lacks":    {`{` + conn(lin.ID) + `,"scope":"NOPE"}`, 400},
		"filter that is not JSON":    {`{` + conn(lin.ID) + `,"scope":"FL","filter":"team = FL"}`, 400},
	} {
		if code, out := put("alp", c.body); code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, out, c.want)
		}
	}

	// The scope is saved as the tracker spells it, and read back.
	if code, out := put("alp", `{`+conn(lin.ID)+`,"scope":"fl","filter":"{\"labels\":{}}"}`); code != http.StatusOK {
		t.Fatalf("put = %d %s", code, out)
	}
	code, out = e.do(t, testToken, "GET", "/api/projects/alp/tracker", "")
	if code != http.StatusOK || json.Unmarshal(out, &got) != nil || got.Scope != "FL" || got.ConnectionName != "Linear" || got.Kind != "linear" || got.Filter != `{"labels":{}}` {
		t.Fatalf("get = %d %s", code, out)
	}

	// One project per connection and scope.
	if code, out := put("bet", `{`+conn(lin.ID)+`,"scope":"FL"}`); code != http.StatusConflict || !strings.Contains(out, "alpha") {
		t.Errorf("shared scope = %d %s, want 409 naming alpha", code, out)
	}
	if code, out := put("bet", `{`+conn(lin.ID)+`,"scope":"OPS"}`); code != http.StatusOK {
		t.Errorf("another scope = %d %s", code, out)
	}
	// Jira has no connector registered here, so its scope is not checked.
	e.do(t, testToken, "PUT", "/api/projects/bet/tracker", `{"connection_id":null}`)
	if code, out := put("bet", `{`+conn(jira.ID)+`,"scope":"ABC","filter":"labels = x"}`); code != http.StatusOK {
		t.Errorf("jira scope without a connector = %d %s", code, out)
	}

	// With issues, the project may change its filter and nothing more.
	st := e.st
	p, _ := st.GetProjectByName(t.Context(), "alpha")
	if _, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "x"}); err != nil {
		t.Fatal(err)
	}
	if code, out := put("alp", `{`+conn(lin.ID)+`,"scope":"FL","filter":"{}"}`); code != http.StatusOK {
		t.Errorf("filter change with issues = %d %s", code, out)
	}
	if code, out := put("alp", `{"connection_id":null}`); code != http.StatusConflict || !strings.Contains(out, "issues") {
		t.Errorf("to the git host with issues = %d %s, want 409", code, out)
	}
	if code, out := put("alp", `{`+conn(lin.ID)+`,"scope":"OPS"}`); code != http.StatusConflict {
		t.Errorf("another scope with issues = %d %s, want 409", code, out)
	}
	code, out = e.do(t, testToken, "GET", "/api/projects/alp/tracker", "")
	if json.Unmarshal(out, &got) != nil || got.IssueCount != 1 || got.Scope != "FL" {
		t.Errorf("get = %d %s", code, out)
	}

	// Reading is for the project's members; writing is the administrator's.
	if code, _ := e.do(t, e.member, "PUT", "/api/projects/bet/tracker", `{"connection_id":null}`); code != http.StatusForbidden {
		t.Errorf("member put = %d, want 403", code)
	}
}

func TestTrackerWebhooksAPI(t *testing.T) { // M19, D238
	e := newTrackerEnv(t)
	code, out := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear main","kind":"linear","auth":"token","credential":"lin_api_key_9876"}`)
	var lin trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &lin) != nil {
		t.Fatalf("create = %d %s", code, out)
	}
	path := "/api/trackers/" + lin.ID.String() + "/webhooks/register"
	if code, _ := e.do(t, e.member, "POST", path, ""); code != http.StatusForbidden {
		t.Errorf("a member registering = %d, want 403", code)
	}
	if code, _ := e.do(t, testToken, "POST", "/api/trackers/"+uuid.NewString()+"/webhooks/register", ""); code != http.StatusNotFound {
		t.Errorf("an unknown connection = %d, want 404", code)
	}
	if code, _ := e.do(t, testToken, "POST", "/api/trackers/nope/webhooks/register", ""); code != http.StatusBadRequest {
		t.Errorf("a bad id = %d, want 400", code)
	}

	// Two projects take issues from the connection's scopes ENG and OPS.
	for i, scope := range []string{"ENG", "OPS"} {
		p, err := e.st.CreateProject(t.Context(), "proj "+scope, "pj"+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &lin.ID, Scope: scope}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	e.hooks.fail = "OPS"
	code, out = e.do(t, testToken, "POST", path, "")
	var res trackerWebhookResponse
	if code != http.StatusOK || json.Unmarshal(out, &res) != nil || len(res.Scopes) != 2 {
		t.Fatalf("register = %d %s", code, out)
	}
	wantURL := "https://frankie.example/hooks/" + lin.ID.String()
	if res.DeliveryURL != wantURL || res.Scopes[0].Scope != "ENG" || res.Scopes[0].Status != store.WebhookRegistered || res.Scopes[1].Status != store.WebhookError || res.Scopes[1].Message != "403 forbidden" {
		t.Errorf("response = %+v", res)
	}
	if len(e.hooks.calls) != 2 || e.hooks.calls[0] != "ENG "+wantURL {
		t.Errorf("tracker calls = %v", e.hooks.calls)
	}

	// The list shows the error, the expiry and the URL, so a person can act on them.
	code, out = e.do(t, testToken, "GET", "/api/trackers", "")
	var list []trackerJSON
	if code != http.StatusOK || json.Unmarshal(out, &list) != nil || len(list) != 1 {
		t.Fatalf("list = %d %s", code, out)
	}
	if got := list[0]; got.WebhookError != "OPS: 403 forbidden" || got.WebhookExpiresAt == nil || !got.WebhookSecretSet || got.WebhookURL != wantURL {
		t.Errorf("listed webhook state = %+v", got)
	}
	if strings.Contains(string(out), "secret\":\"") {
		t.Error("the list carries a webhook secret")
	}
}

// A Linear OAuth connection's webhook is set in Linear's app settings: Frankie
// shows the URL, keeps the pasted signing secret and does not register (D241).
func TestTrackerAppManagedWebhookAPI(t *testing.T) { // M19, D241
	e := newTrackerEnv(t)
	code, out := e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear app","kind":"linear","auth":"oauth"}`)
	var app trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &app) != nil {
		t.Fatalf("create = %d %s", code, out)
	}
	code, out = e.do(t, testToken, "POST", "/api/trackers", `{"name":"Linear key","kind":"linear","auth":"token","credential":"lin_api_key_9876"}`)
	var key trackerJSON
	if code != http.StatusCreated || json.Unmarshal(out, &key) != nil {
		t.Fatalf("create = %d %s", code, out)
	}

	path := "/api/trackers/" + app.ID.String() + "/webhook-secret"
	if code, _ := e.do(t, e.member, "PUT", path, `{"secret":"lin_wh_abc"}`); code != http.StatusForbidden {
		t.Errorf("a member setting the secret = %d, want 403", code)
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/trackers/"+uuid.NewString()+"/webhook-secret", `{"secret":"lin_wh_abc"}`); code != http.StatusNotFound {
		t.Errorf("an unknown connection = %d, want 404", code)
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/trackers/nope/webhook-secret", `{"secret":"x"}`); code != http.StatusBadRequest {
		t.Errorf("a bad id = %d, want 400", code)
	}
	for _, body := range []string{`{}`, `{"secret":"   "}`, `{"secret":"two words"}`, `{"secret":"` + strings.Repeat("a", 501) + `"}`} {
		if code, _ := e.do(t, testToken, "PUT", path, body); code != http.StatusBadRequest {
			t.Errorf("secret body %.30s = %d, want 400", body, code)
		}
	}
	if code, _ := e.do(t, testToken, "PUT", "/api/trackers/"+key.ID.String()+"/webhook-secret", `{"secret":"lin_wh_abc"}`); code != http.StatusConflict {
		t.Errorf("a connection Frankie registers = %d, want 409", code)
	}

	list := func() map[uuid.UUID]trackerJSON {
		code, out := e.do(t, testToken, "GET", "/api/trackers", "")
		var rows []trackerJSON
		if code != http.StatusOK || json.Unmarshal(out, &rows) != nil {
			t.Fatalf("list = %d %s", code, out)
		}
		if strings.Contains(string(out), "lin_wh_abc") {
			t.Error("the list carries the signing secret")
		}
		m := map[uuid.UUID]trackerJSON{}
		for _, r := range rows {
			m[r.ID] = r
		}
		return m
	}
	wantURL := "https://frankie.example/hooks/" + app.ID.String()
	if got := list()[app.ID]; !got.WebhookAppManaged || got.WebhookSecretSet || got.WebhookURL != wantURL {
		t.Errorf("before: app managed %v, secret set %v, url %q", got.WebhookAppManaged, got.WebhookSecretSet, got.WebhookURL)
	}
	if got := list()[key.ID]; got.WebhookAppManaged {
		t.Error("a Linear token connection is listed as app managed")
	}

	if code, out := e.do(t, testToken, "PUT", path, `{"secret":" lin_wh_abc "}`); code != http.StatusNoContent {
		t.Fatalf("set = %d %s", code, out)
	}
	if got := list()[app.ID]; !got.WebhookSecretSet {
		t.Error("the secret is not shown as set")
	}
	rec, err := e.st.GetTrackerConnection(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if plain, err := box.Decrypt(rec.SealedWebhookSecret); err != nil || string(plain) != "lin_wh_abc" {
		t.Errorf("stored secret = %q, %v; want it trimmed and sealed", plain, err)
	}

	// Registering does not call Linear and says where the webhook is set.
	p, err := e.st.CreateProject(t.Context(), "app project", "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &app.ID, Scope: "FL"}, "test"); err != nil {
		t.Fatal(err)
	}
	code, out = e.do(t, testToken, "POST", "/api/trackers/"+app.ID.String()+"/webhooks/register", "")
	var res trackerWebhookResponse
	if code != http.StatusOK || json.Unmarshal(out, &res) != nil || len(res.Scopes) != 1 || res.Scopes[0].Status != webhookreg.StatusAppManaged || res.DeliveryURL != wantURL {
		t.Fatalf("register = %d %s", code, out)
	}
	if len(e.hooks.calls) != 0 {
		t.Errorf("tracker calls = %v, want none", e.hooks.calls)
	}
}
