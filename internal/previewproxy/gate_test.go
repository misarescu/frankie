package previewproxy

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/auth"
)

const (
	testDomain = "example.org"
	testHost   = "gc-1.example.org"
	testState  = "state-state-state-1"
)

var (
	projectGC    = uuid.MustParse("00000000-0000-7000-8000-000000000001")
	personMember = Person{ID: uuid.MustParse("00000000-0000-7000-8000-0000000000a1"), Username: "member", Email: "member@example.com"}
	personOut    = Person{ID: uuid.MustParse("00000000-0000-7000-8000-0000000000a2"), Username: "outsider", Email: "outsider@example.com"}
	personGone   = uuid.MustParse("00000000-0000-7000-8000-0000000000a3") // disabled or deleted

	// testSession is the hash of the Frankie session every test person signed in with.
	testSession = []byte("session-hash-0123456789abcdef-01")
)

type fakeLookup struct{ targets map[string]Target }

func (f fakeLookup) PreviewByHost(_ context.Context, host string) (Target, error) {
	t, ok := f.targets[host]
	if !ok {
		return Target{}, ErrNotFound
	}
	return t, nil
}

// fakeAccess knows two people, a token for the member, and who may see what.
type fakeAccess struct {
	mu        sync.Mutex
	view      map[[2]uuid.UUID]bool
	canCalls  int
	err       error
	ended     map[string]bool // sessions signed out
	sessCalls int
}

func (f *fakeAccess) SessionActive(_ context.Context, hash []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessCalls++
	if f.err != nil {
		return false, f.err
	}
	return !f.ended[string(hash)], nil
}

func (f *fakeAccess) endSession(hash []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended == nil {
		f.ended = map[string]bool{}
	}
	f.ended[string(hash)] = true
}

func (f *fakeAccess) PersonByID(_ context.Context, id uuid.UUID) (Person, error) {
	if f.err != nil {
		return Person{}, f.err
	}
	for _, p := range []Person{personMember, personOut} {
		if p.ID == id {
			return p, nil
		}
	}
	return Person{}, ErrNoPerson
}

func (f *fakeAccess) PersonByAPIToken(_ context.Context, hash []byte) (Person, error) {
	if f.err != nil {
		return Person{}, f.err
	}
	if string(hash) == string(auth.HashToken("frk_member")) {
		return personMember, nil
	}
	return Person{}, ErrNoPerson
}

func (f *fakeAccess) CanView(_ context.Context, person, project uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canCalls++
	if f.err != nil {
		return false, f.err
	}
	return f.view[[2]uuid.UUID{person, project}], nil
}

type env struct {
	gate   *Gate
	access *fakeAccess
	now    *time.Time
	target Target
}

func newEnv(t *testing.T) *env {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	e := &env{
		now:    &now,
		access: &fakeAccess{view: map[[2]uuid.UUID]bool{{personMember.ID, projectGC}: true}},
		target: Target{Host: testHost, Key: "gc-1", ProjectID: projectGC, ProjectPrefix: "gc", Status: "ready", Upstream: "http://127.0.0.1:1", Ready: true},
	}
	e.gate = &Gate{
		Domain: testDomain, FrankieURL: "https://frankie.example.org/",
		Lookup: fakeLookup{targets: map[string]Target{testHost: e.target}},
		Access: e.access, Signer: testSigner(t, &now), Now: func() time.Time { return *e.now },
	}
	return e
}

func (e *env) cookieFor(t *testing.T, host string, p Person) *http.Cookie {
	t.Helper()
	v, err := e.gate.Signer.IssueCookie(host, p.ID.String(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: CookieName, Value: v}
}

func page_(method, path string, cs ...*http.Cookie) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), method, "https://"+testHost+path, nil)
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	for _, c := range cs {
		r.AddCookie(c)
	}
	return r
}

func TestNormalizeHost_M20_1(t *testing.T) {
	g := &Gate{Domain: "Example.org"}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"gc-1.example.org", "gc-1.example.org", true},
		{"GC-1.Example.ORG:8083", "gc-1.example.org", true},
		{"gc-1.example.org.", "gc-1.example.org", true},
		{"a.b.example.org", "", false},
		{"example.org", "", false},
		{".example.org", "", false},
		{"evil.org", "", false},
		{"gc-1.example.org.evil.org", "", false},
		{"gc_1.example.org", "", false},
		{"-gc.example.org", "", false},
		{"gc-.example.org", "", false},
		{"g c.example.org", "", false},
		{"", "", false},
		{"[::1]:80", "", false},
	}
	for _, tc := range cases {
		got, ok := g.NormalizeHost(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeHost(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSafeRDKeepsAPathOnTheHost_M20_1(t *testing.T) {
	cases := map[string]string{
		"/app?x=1":               "/app?x=1",
		"/":                      "/",
		"":                       "/",
		"https://evil.org/":      "/",
		"//evil.org/x":           "/",
		"/\\evil.org":            "/",
		"/ok\r\nSet-Cookie: a=b": "/",
		"evil.org":               "/",
	}
	for in, want := range cases {
		if got := SafeRD(in); got != want {
			t.Errorf("SafeRD(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecideAdmitsAMember_M20_1(t *testing.T) {
	e := newEnv(t)
	d := e.gate.Decide(t.Context(), page_("GET", "/", e.cookieFor(t, testHost, personMember)), testHost, "/")
	if d.Kind != Allow || d.Person.ID != personMember.ID || d.Target.ProjectPrefix != "gc" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestDecideRefusals_M20_1(t *testing.T) {
	e := newEnv(t)
	gone, _ := e.gate.Signer.IssueCookie(testHost, personGone.String(), testSession)
	other, _ := e.gate.Signer.IssueCookie("gc-2.example.org", personMember.ID.String(), testSession)
	notUUID, _ := e.gate.Signer.IssueCookie(testHost, "not-a-uuid", testSession)

	cases := []struct {
		name string
		req  func() *http.Request
		want Kind
	}{
		{"no credential, page load", func() *http.Request { return page_("GET", "/x?y=1") }, Redirect},
		{"no credential, a fetch", func() *http.Request {
			r := page_("GET", "/api")
			r.Header.Set("Accept", "application/json")
			return r
		}, Unauthorized},
		{"no credential, navigation by fetch metadata", func() *http.Request {
			r := page_("GET", "/")
			r.Header.Del("Accept")
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			return r
		}, Redirect},
		{"no credential, a write", func() *http.Request { return page_("POST", "/") }, Unauthorized},
		{"no credential, a subresource that accepts html", func() *http.Request {
			r := page_("GET", "/a.js")
			r.Header.Set("Sec-Fetch-Mode", "no-cors")
			return r
		}, Unauthorized},
		{"cookie made for another host", func() *http.Request {
			return page_("GET", "/", &http.Cookie{Name: CookieName, Value: other})
		}, Redirect},
		{"forged cookie", func() *http.Request {
			return page_("GET", "/", &http.Cookie{Name: CookieName, Value: "pvc1.e30.AAAA"})
		}, Redirect},
		{"cookie of a person who is gone", func() *http.Request { return page_("GET", "/", &http.Cookie{Name: CookieName, Value: gone}) }, Redirect},
		{"cookie with no user id", func() *http.Request { return page_("GET", "/", &http.Cookie{Name: CookieName, Value: notUUID}) }, Redirect},
		{"cookie under the old plain name (cookie tossing)", func() *http.Request {
			return page_("GET", "/", &http.Cookie{Name: "frankie_preview", Value: e.cookieFor(t, testHost, personMember).Value})
		}, Redirect},
		{"a ticket as a cookie", func() *http.Request {
			tk, _ := e.gate.Signer.IssueTicket(testHost, personMember.ID.String(), testState, testSession)
			return page_("GET", "/", &http.Cookie{Name: CookieName, Value: tk})
		}, Redirect},
		{"outsider", func() *http.Request { return page_("GET", "/", e.cookieFor(t, testHost, personOut)) }, Forbidden},
		{"bearer that is not a Frankie token", func() *http.Request {
			r := page_("GET", "/")
			r.Header.Set("Authorization", "Bearer secret")
			return r
		}, Unauthorized},
		{"bearer of nobody", func() *http.Request {
			r := page_("GET", "/")
			r.Header.Set("Authorization", "Bearer frk_nobody")
			return r
		}, Unauthorized},
		{"bearer is not a fallback to the cookie", func() *http.Request {
			r := page_("GET", "/", e.cookieFor(t, testHost, personMember))
			r.Header.Set("Authorization", "Bearer frk_nobody")
			return r
		}, Unauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.req()
			if d := e.gate.Decide(t.Context(), r, testHost, r.URL.RequestURI()); d.Kind != tc.want {
				t.Errorf("kind = %v, want %v", d.Kind, tc.want)
			}
		})
	}
}

func TestDecideUnknownAndNotReady_M20_1(t *testing.T) {
	e := newEnv(t)
	member := e.cookieFor(t, "gc-9.example.org", personMember)
	if d := e.gate.Decide(t.Context(), page_("GET", "/", member), "gc-9.example.org", "/"); d.Kind != NotFound {
		t.Errorf("unknown host: kind = %v", d.Kind)
	}
	for name, mutate := range map[string]func(*Target){
		"not ready":  func(tg *Target) { tg.Ready = false },
		"no address": func(tg *Target) { tg.Upstream = "" },
	} {
		tg := e.target
		mutate(&tg)
		tg.Status = "deploying"
		e.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
		if d := e.gate.Decide(t.Context(), page_("GET", "/", e.cookieFor(t, testHost, personMember)), testHost, "/"); d.Kind != NotReady || d.Target.Status != "deploying" {
			t.Errorf("%s: decision = %+v", name, d)
		}
	}
	// A person with no access learns nothing about readiness: Forbidden first.
	tg := e.target
	tg.Ready = false
	e.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
	if d := e.gate.Decide(t.Context(), page_("GET", "/", e.cookieFor(t, testHost, personOut)), testHost, "/"); d.Kind != Forbidden {
		t.Errorf("outsider on a deploying preview: kind = %v", d.Kind)
	}
}

func TestDecideClosesWhenAccessCannotBeChecked_M20_1(t *testing.T) {
	e := newEnv(t)
	c := e.cookieFor(t, testHost, personMember)
	e.access.err = errors.New("database down")
	if d := e.gate.Decide(t.Context(), page_("GET", "/", c), testHost, "/"); d.Kind != Failed {
		t.Errorf("kind = %v, want Failed", d.Kind)
	}
	r := page_("GET", "/")
	r.Header.Set("Authorization", "Bearer frk_member")
	if d := e.gate.Decide(t.Context(), r, testHost, "/"); d.Kind != Failed {
		t.Errorf("token lookup failing: kind = %v, want Failed", d.Kind)
	}
	e.access.err = nil
	e.gate.Lookup = errLookup{}
	if d := e.gate.Decide(t.Context(), page_("GET", "/", c), testHost, "/"); d.Kind != Failed {
		t.Errorf("lookup failing: kind = %v, want Failed", d.Kind)
	}
}

type errLookup struct{}

func (errLookup) PreviewByHost(context.Context, string) (Target, error) {
	return Target{}, errors.New("database down")
}

func TestDecideAdmitsABearerToken_M20_1(t *testing.T) {
	e := newEnv(t)
	r := page_("GET", "/")
	r.Header.Set("Authorization", "Bearer frk_member")
	if d := e.gate.Decide(t.Context(), r, testHost, "/"); d.Kind != Allow || d.Person.ID != personMember.ID {
		t.Errorf("decision = %+v", d)
	}
}

func TestDecideSendsAPageLoadToTheHandshake_M20_1(t *testing.T) {
	e := newEnv(t)
	d := e.gate.Decide(t.Context(), page_("GET", "/a/b?c=d"), testHost, "/a/b?c=d")
	if d.Kind != Redirect {
		t.Fatalf("kind = %v", d.Kind)
	}
	u, err := url.Parse(d.Location)
	if err != nil || u.Scheme != "https" || u.Host != "frankie.example.org" || u.Path != AuthorizePath {
		t.Fatalf("location = %q", d.Location)
	}
	q := u.Query()
	if q.Get("host") != testHost || q.Get("rd") != "/a/b?c=d" || !ValidState(q.Get("state")) {
		t.Errorf("query = %v", q)
	}
	if len(d.Cookies) != 1 || d.Cookies[0].Name != StateCookieName || d.Cookies[0].Value != q.Get("state") {
		t.Fatalf("cookies = %+v", d.Cookies)
	}
	c := d.Cookies[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != "/" {
		t.Errorf("state cookie attributes: %+v", c)
	}
}

func TestCanViewIsCachedBriefly_M20_1(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	for range 3 {
		if ok, err := e.gate.CanView(ctx, personMember.ID, projectGC); err != nil || !ok {
			t.Fatalf("CanView = %v, %v", ok, err)
		}
	}
	if e.access.canCalls != 1 {
		t.Errorf("Postgres was asked %d times within the cache window, want 1", e.access.canCalls)
	}
	// A role removed in Postgres applies once the cache expires.
	e.access.mu.Lock()
	e.access.view[[2]uuid.UUID{personMember.ID, projectGC}] = false
	e.access.mu.Unlock()
	if ok, _ := e.gate.CanView(ctx, personMember.ID, projectGC); !ok {
		t.Error("the cache was not used")
	}
	*e.now = e.now.Add(DefaultAccessTTL)
	if ok, _ := e.gate.CanView(ctx, personMember.ID, projectGC); ok {
		t.Error("a removed role still admits after the cache window")
	}
	if e.access.canCalls != 2 {
		t.Errorf("calls = %d, want 2", e.access.canCalls)
	}
	// Errors are not cached.
	*e.now = e.now.Add(time.Hour)
	e.access.err = errors.New("down")
	if _, err := e.gate.CanView(ctx, personMember.ID, projectGC); err == nil {
		t.Error("error swallowed")
	}
	e.access.err = nil
	if _, err := e.gate.CanView(ctx, personMember.ID, projectGC); err != nil {
		t.Errorf("an error was cached: %v", err)
	}
}

func (e *env) ticket(t *testing.T, host string, p Person, state string) string {
	t.Helper()
	tk, err := e.gate.Signer.IssueTicket(host, p.ID.String(), state, testSession)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func stateCookie(v string) *http.Cookie { return &http.Cookie{Name: StateCookieName, Value: v} }

func TestCallbackSetsAHostOnlyCookie_M20_1(t *testing.T) {
	e := newEnv(t)
	tk := e.ticket(t, testHost, personMember, testState)
	d := e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, tk, "/deep/link?a=b")
	if d.Kind != Redirect || d.Location != "/deep/link?a=b" {
		t.Fatalf("decision = %+v", d)
	}
	var got, cleared *http.Cookie
	for _, c := range d.Cookies {
		switch c.Name {
		case CookieName:
			got = c
		case StateCookieName:
			cleared = c
		}
	}
	if got == nil || !got.HttpOnly || !got.Secure || got.SameSite != http.SameSiteLaxMode || got.Domain != "" || got.Path != "/" || got.MaxAge != int(CookieTTL.Seconds()) {
		t.Fatalf("preview cookie = %+v", got)
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Errorf("state cookie not cleared: %+v", cleared)
	}
	if c, err := e.gate.Signer.VerifyCookie(got.Value, testHost); err != nil || c.User != personMember.ID.String() {
		t.Errorf("cookie = %+v, %v", c, err)
	}
}

func TestCallbackRefusals_M20_1(t *testing.T) {
	cases := []struct {
		name string
		do   func(e *env) Decision
		want Kind
	}{
		{"ticket for another host", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, "gc-2.example.org", personMember, testState), "/")
		}, Unauthorized},
		{"expired ticket", func(e *env) Decision {
			tk := e.ticket(t, testHost, personMember, testState)
			*e.now = e.now.Add(TicketTTL)
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, tk, "/")
		}, Unauthorized},
		{"forged ticket", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, "pvt1.e30.AAAA", "/")
		}, Unauthorized},
		{"no ticket", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, "", "/")
		}, Unauthorized},
		{"a cookie as a ticket", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.cookieFor(t, testHost, personMember).Value, "/")
		}, Unauthorized},
		{"no state cookie: a ticket minted for someone else", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath), testHost, e.ticket(t, testHost, personMember, testState), "/")
		}, Unauthorized},
		{"another browser's state cookie", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie("other-state-other-1")), testHost, e.ticket(t, testHost, personMember, testState), "/")
		}, Unauthorized},
		{"person disabled since", func(e *env) Decision {
			tk, _ := e.gate.Signer.IssueTicket(testHost, personGone.String(), testState, testSession)
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, tk, "/")
		}, Unauthorized},
		{"outsider", func(e *env) Decision {
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personOut, testState), "/")
		}, Forbidden},
		{"preview gone", func(e *env) Decision {
			e.gate.Lookup = fakeLookup{}
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), "/")
		}, NotFound},
		{"access cannot be checked", func(e *env) Decision {
			e.access.err = errors.New("down")
			return e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), "/")
		}, Failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newEnv(t)
			got := tc.do(d)
			if got.Kind != tc.want {
				t.Errorf("kind = %v, want %v", got.Kind, tc.want)
			}
			for _, c := range got.Cookies {
				if c.Name == CookieName {
					t.Errorf("a refusal set the preview cookie")
				}
			}
		})
	}
}

func TestCallbackTicketIsSingleUse_M20_1(t *testing.T) {
	e := newEnv(t)
	tk := e.ticket(t, testHost, personMember, testState)
	req := func() *http.Request { return page_("GET", CallbackPath, stateCookie(testState)) }
	if d := e.gate.Callback(t.Context(), req(), testHost, tk, "/"); d.Kind != Redirect {
		t.Fatalf("first use: %v", d.Kind)
	}
	if d := e.gate.Callback(t.Context(), req(), testHost, tk, "/"); d.Kind != Unauthorized {
		t.Errorf("replay: kind = %v, want Unauthorized", d.Kind)
	}
}

func TestCallbackReturnsOnlyToAPathOnTheHost_M20_1(t *testing.T) {
	for _, rd := range []string{"https://evil.org/", "//evil.org", "/\\evil.org", "javascript:alert(1)", ""} {
		e := newEnv(t)
		d := e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), rd)
		if d.Kind != Redirect || d.Location != "/" {
			t.Errorf("rd %q: decision = %+v", rd, d)
		}
	}
}

func TestAuthorizeURLEscapes_M20_1(t *testing.T) {
	e := newEnv(t)
	u := e.gate.AuthorizeURL(testHost, "/a?b=c&d=e#f", "s")
	if strings.Contains(u, "&d=e") || !strings.HasPrefix(u, "https://frankie.example.org/api/previews/authorize?") {
		t.Errorf("url = %s", u)
	}
	pu, _ := url.Parse(u)
	if pu.Query().Get("rd") != "/a?b=c&d=e#f" {
		t.Errorf("rd = %q", pu.Query().Get("rd"))
	}
}

func TestDecideRefusesCrossPreviewCookieRequests_M20_1(t *testing.T) {
	e := newEnv(t)
	member := e.cookieFor(t, testHost, personMember)
	req := func(method string, h map[string]string) *http.Request {
		r := page_(method, "/", member)
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	cases := []struct {
		name string
		r    *http.Request
		want Kind
	}{
		{"same-origin", req("POST", map[string]string{"Sec-Fetch-Site": "same-origin"}), Allow},
		{"none", req("GET", map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate"}), Allow},
		{"same-site fetch", req("GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors"}), CrossSite},
		{"cross-site fetch", req("GET", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"}), CrossSite},
		{"same-site navigation", req("GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}), Allow},
		{"same-site navigation by HEAD", req("HEAD", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"}), Allow},
		{"same-site navigation by POST", req("POST", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"}), CrossSite},
		{"same-site frame", req("GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}), CrossSite},
		{"same-site websocket", req("GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "websocket"}), CrossSite},
		{"no metadata, write, other origin", req("DELETE", map[string]string{"Origin": "https://gc-2.example.org"}), CrossSite},
		{"no metadata, write, own origin", req("DELETE", map[string]string{"Origin": "https://GC-1.example.org"}), Allow},
		{"no metadata, write, no origin", req("POST", nil), Allow},
		{"no metadata, websocket, other origin", req("GET", map[string]string{"Origin": "https://gc-2.example.org", "Upgrade": "websocket", "Connection": "Upgrade"}), CrossSite},
		{"no metadata, websocket, own origin", req("GET", map[string]string{"Origin": "https://gc-1.example.org", "Upgrade": "websocket", "Connection": "Upgrade"}), Allow},
		{"no metadata, read", req("GET", map[string]string{"Origin": "https://gc-2.example.org"}), Allow},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if d := e.gate.Decide(t.Context(), tc.r, testHost, "/"); d.Kind != tc.want {
				t.Errorf("kind = %v, want %v", d.Kind, tc.want)
			}
		})
	}
	// Only a cookie is checked: a token is not sent by the browser by itself.
	r := page_("POST", "/")
	r.Header.Set("Authorization", "Bearer frk_member")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if d := e.gate.Decide(t.Context(), r, testHost, "/"); d.Kind != Allow {
		t.Errorf("token: kind = %v", d.Kind)
	}
}

func TestPreviewCookiesAreHostPrefixed_M20_1(t *testing.T) {
	e := newEnv(t)
	d := e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), "/")
	if d.Kind != Redirect || len(d.Cookies) != 2 {
		t.Fatalf("decision = %+v", d)
	}
	for _, c := range d.Cookies {
		// A browser accepts a __Host- cookie only when it is Secure, has Path=/
		// and no Domain.
		if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || c.Path != "/" || c.Domain != "" {
			t.Errorf("cookie %+v is not a valid __Host- cookie", c)
		}
	}
	login := e.gate.Decide(t.Context(), page_("GET", "/"), testHost, "/")
	if len(login.Cookies) != 1 || !strings.HasPrefix(login.Cookies[0].Name, "__Host-") {
		t.Errorf("state cookie = %+v", login.Cookies)
	}
}

// M20.1 (D263): a ticket carries the hash of the state, so a leaked ticket does
// not carry the secret that redeems it, and a hash is no state cookie.
func TestTicketCarriesTheStateHashNotTheState_M20_1(t *testing.T) {
	e := newEnv(t)
	tk := e.ticket(t, testHost, personMember, testState)
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(tk, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), testState) || !strings.Contains(string(payload), StateHash(testState)) {
		t.Errorf("claims = %s", payload)
	}
	// The cookie must hold the state itself; its hash does not redeem the ticket.
	d := e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(StateHash(testState))), testHost, tk, "/")
	if d.Kind != Unauthorized {
		t.Errorf("the hash as the state cookie: kind = %v", d.Kind)
	}
	if d := e.gate.Callback(t.Context(), page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), "/"); d.Kind != Redirect {
		t.Errorf("the state cookie: kind = %v", d.Kind)
	}
}

// M20.1 (D263): the preview cookie and the ticket are bound to the Frankie
// session; signing out ends them once the access window passes.
func TestPreviewAccessEndsWithTheSession_M20_1(t *testing.T) {
	e := newEnv(t)
	c := e.cookieFor(t, testHost, personMember)
	ctx := t.Context()
	if d := e.gate.Decide(ctx, page_("GET", "/", c), testHost, "/"); d.Kind != Allow {
		t.Fatalf("before: %v", d.Kind)
	}
	e.access.endSession(testSession)
	if d := e.gate.Decide(ctx, page_("GET", "/", c), testHost, "/"); d.Kind != Allow {
		t.Errorf("inside the window: %v", d.Kind)
	}
	*e.now = e.now.Add(DefaultAccessTTL)
	if d := e.gate.Decide(ctx, page_("GET", "/", c), testHost, "/"); d.Kind != Redirect {
		t.Errorf("after the window: kind = %v, want a sign-in redirect", d.Kind)
	}
	// A ticket whose session ended before the callback buys no cookie.
	d := e.gate.Callback(ctx, page_("GET", CallbackPath, stateCookie(testState)), testHost, e.ticket(t, testHost, personMember, testState), "/")
	if d.Kind != Unauthorized {
		t.Errorf("callback with an ended session: %v", d.Kind)
	}
	for _, ck := range d.Cookies {
		if ck.Name == CookieName {
			t.Error("a preview cookie was set")
		}
	}
	// An error while checking closes.
	e2 := newEnv(t)
	c2 := e2.cookieFor(t, testHost, personMember)
	e2.access.err = errors.New("down")
	if d := e2.gate.Decide(ctx, page_("GET", "/", c2), testHost, "/"); d.Kind != Failed {
		t.Errorf("session check failing: kind = %v", d.Kind)
	}
}
