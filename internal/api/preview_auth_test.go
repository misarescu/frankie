package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/auth"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/previewproxy"
	"github.com/misarescu/frankie/internal/store"
)

const (
	pvDomain = "previews.example.org"
	pvHost   = "gc-1." + pvDomain
	pvState  = "state-state-state-1"
)

type pvLookup struct {
	project uuid.UUID
	ready   bool
}

func (l pvLookup) PreviewByHost(_ context.Context, host string) (previewproxy.Target, error) {
	if host != pvHost {
		return previewproxy.Target{}, previewproxy.ErrNotFound
	}
	return previewproxy.Target{Host: host, Key: "gc-1", ProjectID: l.project, ProjectPrefix: "gc", Status: "ready", Upstream: "http://app.svc:80", Ready: l.ready}, nil
}

// pvAccess answers from the store the way the control plane's adapter does.
type pvAccess struct{ st *store.Store }

func (a pvAccess) PersonByID(ctx context.Context, id uuid.UUID) (previewproxy.Person, error) {
	u, err := a.st.GetUser(ctx, id)
	if err != nil || !u.Active() {
		return previewproxy.Person{}, previewproxy.ErrNoPerson
	}
	return previewproxy.Person{ID: u.ID, Username: u.Username, Email: u.Email}, nil
}

func (a pvAccess) SessionActive(ctx context.Context, hash []byte) (bool, error) {
	_, _, err := a.st.GetSessionByHash(ctx, hash)
	return err == nil, nil
}

func (a pvAccess) PersonByAPIToken(ctx context.Context, hash []byte) (previewproxy.Person, error) {
	_, u, err := a.st.GetAPITokenByHash(ctx, hash)
	if err != nil {
		return previewproxy.Person{}, previewproxy.ErrNoPerson
	}
	return previewproxy.Person{ID: u.ID, Username: u.Username, Email: u.Email}, nil
}

func (a pvAccess) CanView(ctx context.Context, person, project uuid.UUID) (bool, error) {
	u, err := a.st.GetUser(ctx, person)
	if err != nil {
		return false, nil
	}
	if u.Admin {
		return true, nil
	}
	acc, ok, err := a.st.UserProjectAccess(ctx, person, project)
	return ok && acc.Permissions.Has(domain.PermViewProject), err
}

type pvEnv struct {
	srv      *httptest.Server
	st       *store.Store
	gate     *previewproxy.Gate
	member   string // session cookie values
	outsider string
	admin    string
}

func newPVEnv(t *testing.T, withGate bool) *pvEnv {
	t.Helper()
	e := &pvEnv{}
	signer, err := previewproxy.NewSigner(previewproxy.DeriveKey([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{PublicURL: "https://frankie.example.org"}, func(s *Server) {
		if !withGate {
			return
		}
		e.st = s.Store
		projects, _ := s.Store.ListProjects(context.Background())
		e.gate = &previewproxy.Gate{
			Domain: pvDomain, FrankieURL: "https://frankie.example.org", Signer: signer,
			Lookup: pvLookup{project: projects[0].ID, ready: true}, Access: pvAccess{st: s.Store},
		}
		s.Previews = e.gate
	})
	e.st, e.srv = st, srv
	member, _ := createUserWithToken(t, st, "pv-member", "a correct horse battery", domain.PresetMember)
	outsider, _ := createUserWithToken(t, st, "pv-outsider", "a correct horse battery", "")
	admin, err := st.GetUserByLogin(t.Context(), "test-admin")
	if err != nil {
		t.Fatal(err)
	}
	session := func(u domain.User) string {
		raw, hash, err := auth.GenerateSessionToken()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateSession(t.Context(), u.ID, hash, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	e.member, e.outsider, e.admin = session(member), session(outsider), session(admin)
	return e
}

// reply is a response whose body is already read and closed.
type reply struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (r *reply) Cookies() []*http.Cookie { return r.cookies }

func (e *pvEnv) get(t *testing.T, path string, header http.Header, cookies ...*http.Cookie) *reply {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return &reply{StatusCode: resp.StatusCode, Header: resp.Header, cookies: resp.Cookies()}
}

// sess is a session cookie as a browser sends it to Frankie over HTTPS (the
// preview tests' PublicURL is https).
func sess(v string) *http.Cookie { return &http.Cookie{Name: SecureSessionCookieName, Value: v} }

func authorizePath(host, rd, state string) string {
	return "/api/previews/authorize?" + url.Values{"host": {host}, "rd": {rd}, "state": {state}}.Encode()
}

func TestPreviewAuthorizeSendsASignedOutBrowserToSignIn_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	path := authorizePath(pvHost, "/deep?a=b", pvState)
	resp := e.get(t, path, nil)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Path != "/login" || loc.Host != "" {
		t.Fatalf("location = %s: the sign-in redirect must stay on Frankie's origin", resp.Header.Get("Location"))
	}
	if next := loc.Query().Get("next"); next != path {
		t.Errorf("next = %q, want %q", next, path)
	}
	if got := auth.SafeNext(loc.Query().Get("next"), ""); got == "" {
		t.Error("the sign-in page would refuse the next path")
	}
}

func TestPreviewAuthorizeMintsATicketForAMember_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	for name, session := range map[string]string{"member": e.member, "administrator": e.admin} {
		resp := e.get(t, authorizePath(pvHost, "/deep?a=b", pvState), nil, sess(session))
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: status = %d", name, resp.StatusCode)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || loc.Scheme != "https" || loc.Host != pvHost || loc.Path != previewproxy.CallbackPath {
			t.Fatalf("%s: location = %s", name, resp.Header.Get("Location"))
		}
		q := loc.Query()
		if q.Get("rd") != "/deep?a=b" {
			t.Errorf("%s: rd = %q", name, q.Get("rd"))
		}
		c, err := e.gate.Signer.VerifyTicket(q.Get("ticket"), pvHost)
		if err != nil || c.State != previewproxy.StateHash(pvState) {
			t.Errorf("%s: ticket = %+v, %v", name, c, err)
		}
		// M20.1: the ticket carries the hash of the state, never the state, and
		// the hash of the session that asked.
		if strings.Contains(q.Get("ticket"), pvState) || c.State == pvState {
			t.Errorf("%s: the ticket carries the state itself", name)
		}
		if sh, _ := c.SessionHash(); !bytes.Equal(sh, auth.HashToken(session)) {
			t.Errorf("%s: ticket session = %x", name, sh)
		}
		if _, err := e.gate.Signer.VerifyTicket(q.Get("ticket"), "gc-2."+pvDomain); err == nil {
			t.Errorf("%s: a ticket for one host verified on another", name)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: the ticket redirect may be cached or leaked: %v", name, resp.Header)
		}
		if sc := resp.Header.Get("Set-Cookie"); sc != "" {
			t.Errorf("%s: authorize set a cookie: %s", name, sc)
		}
	}
}

func TestPreviewAuthorizeRefusals_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	cases := []struct {
		name    string
		path    string
		cookies []*http.Cookie
		header  http.Header
		want    int
	}{
		{"outsider", authorizePath(pvHost, "/", pvState), []*http.Cookie{sess(e.outsider)}, nil, 403},
		{"unknown preview", authorizePath("gc-9."+pvDomain, "/", pvState), []*http.Cookie{sess(e.member)}, nil, 404},
		{"host outside the domain", authorizePath("gc-1.evil.org", "/", pvState), []*http.Cookie{sess(e.member)}, nil, 400},
		{"two labels", authorizePath("a.gc-1."+pvDomain, "/", pvState), []*http.Cookie{sess(e.member)}, nil, 400},
		{"no host", authorizePath("", "/", pvState), []*http.Cookie{sess(e.member)}, nil, 400},
		{"no state", authorizePath(pvHost, "/", ""), []*http.Cookie{sess(e.member)}, nil, 400},
		{"state too short", authorizePath(pvHost, "/", "abc"), []*http.Cookie{sess(e.member)}, nil, 400},
		{"state with markup", authorizePath(pvHost, "/", "<script>alert(1)</script>"), []*http.Cookie{sess(e.member)}, nil, 400},
		{"an API token, not a browser", authorizePath(pvHost, "/", pvState), nil, http.Header{"Authorization": {"Bearer " + testToken}}, 403},
		{"a forged session", authorizePath(pvHost, "/", pvState), []*http.Cookie{sess("nope")}, nil, 302},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.get(t, tc.path, tc.header, tc.cookies...)
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if loc := resp.Header.Get("Location"); strings.Contains(loc, "ticket=") {
				t.Errorf("a refusal minted a ticket: %s", loc)
			}
		})
	}
}

func TestPreviewAuthorizeReturnsOnlyToAPathOnTheHost_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	for _, rd := range []string{"https://evil.org/x", "//evil.org", "/\\evil.org", "javascript:alert(1)"} {
		resp := e.get(t, authorizePath(pvHost, rd, pvState), nil, sess(e.member))
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if loc == nil || loc.Host != pvHost || loc.Query().Get("rd") != "/" {
			t.Errorf("rd %q: location = %s", rd, resp.Header.Get("Location"))
		}
	}
}

func TestPreviewAuthorizeRemovedRoleApplies_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	if resp := e.get(t, authorizePath(pvHost, "/", pvState), nil, sess(e.member)); resp.StatusCode != http.StatusFound {
		t.Fatalf("before: %d", resp.StatusCode)
	}
	members, _ := e.st.ListUsers(t.Context())
	projects, _ := e.st.ListProjects(t.Context())
	for _, u := range members {
		if u.Username == "pv-member" {
			if _, err := e.st.RemoveProjectMember(t.Context(), projects[0].ID, u.ID, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if resp := e.get(t, authorizePath(pvHost, "/", pvState), nil, sess(e.member)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("after removal: %d, want 403", resp.StatusCode)
	}
}

func TestPreviewRoutesAreOffWithoutPreviews_M20_1(t *testing.T) {
	e := newPVEnv(t, false)
	for _, p := range []string{authorizePath(pvHost, "/", pvState), "/api/previews/auth"} {
		if resp := e.get(t, p, nil, sess(e.member)); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestSessionCookieIsHostOnly_M20_1(t *testing.T) {
	// The Frankie session must never reach a preview host: no Domain attribute.
	_, srv, _, _ := testServer(t)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/auth/login",
		strings.NewReader(`{"username":"test-admin","password":"correct horse battery staple"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var found bool
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName {
			found = true
			if c.Domain != "" {
				t.Errorf("session cookie Domain = %q: a preview host would receive it", c.Domain)
			}
		}
	}
	if !found {
		t.Fatal("no session cookie")
	}
}

func forwarded(host, uri string) http.Header {
	return http.Header{"X-Forwarded-Host": {host}, "X-Forwarded-Uri": {uri}, "Accept": {"text/html"}}
}

// previewCookie is a preview cookie for id on host, bound to the Frankie
// session whose cookie value is session.
func previewCookie(t *testing.T, e *pvEnv, host string, id uuid.UUID, session string) *http.Cookie {
	t.Helper()
	v, err := e.gate.Signer.IssueCookie(host, id.String(), auth.HashToken(session))
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: previewproxy.CookieName, Value: v}
}

func userID(t *testing.T, e *pvEnv, username string) uuid.UUID {
	t.Helper()
	u, err := e.st.GetUserByLogin(t.Context(), username)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestPreviewForwardAuth_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	member, outsider := userID(t, e, "pv-member"), userID(t, e, "pv-outsider")

	// A member's cookie: 200 with who and which project.
	resp := e.get(t, "/api/previews/auth", forwarded(pvHost, "/x"), previewCookie(t, e, pvHost, member, e.member))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Frankie-User") != "pv-member@example.com" || resp.Header.Get("X-Frankie-Project") != "gc" {
		t.Fatalf("member: %d %v", resp.StatusCode, resp.Header)
	}
	// No credential on a page load: to the handshake.
	resp = e.get(t, "/api/previews/auth", forwarded(pvHost, "/x"), nil)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Host != "frankie.example.org" || loc.Path != previewproxy.AuthorizePath || loc.Query().Get("host") != pvHost || loc.Query().Get("rd") != "/x" {
		t.Errorf("anonymous: location = %s", resp.Header.Get("Location"))
	}
	var state *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == previewproxy.StateCookieName {
			state = c
		}
	}
	if state == nil || state.Value != loc.Query().Get("state") {
		t.Errorf("anonymous: state cookie = %+v", state)
	}
	// A script, not a page load: 401.
	if resp := e.get(t, "/api/previews/auth", http.Header{"X-Forwarded-Host": {pvHost}, "X-Forwarded-Uri": {"/x"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a fetch: %d", resp.StatusCode)
	}
	if resp := e.get(t, "/api/previews/auth", http.Header{"X-Forwarded-Host": {pvHost}, "X-Forwarded-Uri": {"/x"}, "Authorization": {"Bearer " + testToken}}); resp.StatusCode != http.StatusOK {
		t.Errorf("an admin's token: %d", resp.StatusCode)
	}

	cases := []struct {
		name   string
		header http.Header
		cookie *http.Cookie
		want   int
	}{
		{"outsider", forwarded(pvHost, "/"), previewCookie(t, e, pvHost, outsider, e.outsider), http.StatusForbidden},
		{"unknown preview", forwarded("gc-9."+pvDomain, "/"), previewCookie(t, e, "gc-9."+pvDomain, member, e.member), http.StatusNotFound},
		{"cookie of another host", forwarded(pvHost, "/"), previewCookie(t, e, "gc-2."+pvDomain, member, e.member), http.StatusFound},
		{"host outside the domain", forwarded("gc-1.evil.org", "/"), previewCookie(t, e, pvHost, member, e.member), http.StatusBadRequest},
		{"no forwarded host", http.Header{}, nil, http.StatusBadRequest},
		{"Frankie's own session is no credential here", forwarded(pvHost, "/"), sess(e.member), http.StatusFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cs []*http.Cookie
			if tc.cookie != nil {
				cs = append(cs, tc.cookie)
			}
			if resp := e.get(t, "/api/previews/auth", tc.header, cs...); resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

// M20.1 (D263): only the proxy's own callback redeems a ticket. A gateway's
// forward-auth call for the callback path is judged like any other request: with
// no preview cookie it is sent to sign in, and the ticket stays unused.
func TestPreviewForwardAuthDoesNotRedeemATicket_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	member := userID(t, e, "pv-member")
	ticket, err := e.gate.Signer.IssueTicket(pvHost, member.String(), pvState, auth.HashToken(e.member))
	if err != nil {
		t.Fatal(err)
	}
	uri := previewproxy.CallbackPath + "?" + url.Values{"ticket": {ticket}, "rd": {"/back"}}.Encode()
	resp := e.get(t, "/api/previews/auth", forwarded(pvHost, uri), &http.Cookie{Name: previewproxy.StateCookieName, Value: pvState})
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), previewproxy.AuthorizePath) {
		t.Fatalf("forward-auth on the callback path: %d %q, want the handshake", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, c := range resp.Cookies() {
		if c.Name == previewproxy.CookieName {
			t.Fatalf("forward-auth set a preview cookie: %+v", c)
		}
	}
	// The ticket was not spent: the proxy's own callback still takes it, once.
	cb := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+pvHost+previewproxy.CallbackPath, nil)
	cb.AddCookie(&http.Cookie{Name: previewproxy.StateCookieName, Value: pvState})
	d := e.gate.Callback(t.Context(), cb, pvHost, ticket, "/back")
	if d.Kind != previewproxy.Redirect || d.Location != "/back" {
		t.Fatalf("callback: %+v", d)
	}
	var got *http.Cookie
	for _, c := range d.Cookies {
		if c.Name == previewproxy.CookieName {
			got = c
		}
	}
	if got == nil || got.Domain != "" || !got.HttpOnly || !got.Secure || !strings.HasPrefix(got.Name, "__Host-") {
		t.Fatalf("preview cookie = %+v", got)
	}
	if d := e.gate.Callback(t.Context(), cb, pvHost, ticket, "/back"); d.Kind != previewproxy.Unauthorized {
		t.Errorf("replay: %v", d.Kind)
	}
}

// M20.1 (D263): signing out ends access to every preview the session opened.
func TestPreviewCookieEndsWithTheSession_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	e.gate.AccessTTL = time.Nanosecond
	member := userID(t, e, "pv-member")
	cookie := previewCookie(t, e, pvHost, member, e.member)
	if resp := e.get(t, "/api/previews/auth", forwarded(pvHost, "/x"), cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("before sign-out: %d", resp.StatusCode)
	}
	if err := e.st.DeleteSessionByHash(t.Context(), auth.HashToken(e.member)); err != nil {
		t.Fatal(err)
	}
	if resp := e.get(t, "/api/previews/auth", forwarded(pvHost, "/x"), cookie); resp.StatusCode != http.StatusFound {
		t.Errorf("after sign-out: %d, want a sign-in redirect", resp.StatusCode)
	}
	// A cookie bound to no live session is no credential either.
	other := previewCookie(t, e, pvHost, member, "a session that never existed")
	if resp := e.get(t, "/api/previews/auth", forwarded(pvHost, "/x"), other); resp.StatusCode != http.StatusFound {
		t.Errorf("unknown session: %d", resp.StatusCode)
	}
}

// M20.1 (D263): over HTTPS the session cookie is __Host-prefixed and only that
// name is read; the plain name, which a sibling host could plant, is not a
// session. Over plain HTTP (development) the plain name stays.
func TestSessionCookieNameIsHostPrefixedWhenSecure_M20_1(t *testing.T) {
	e := newPVEnv(t, true)
	if resp := e.get(t, authorizePath(pvHost, "/", pvState), nil, &http.Cookie{Name: SessionCookieName, Value: e.member}); resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Errorf("a plain-named session cookie was accepted in secure mode: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := e.get(t, authorizePath(pvHost, "/", pvState), nil, sess(e.member)); !strings.HasPrefix(resp.Header.Get("Location"), "https://"+pvHost) {
		t.Errorf("the __Host- session cookie was refused: %q", resp.Header.Get("Location"))
	}

	login := func(srvURL, forwardedProto string) *http.Cookie {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srvURL+"/api/auth/login",
			strings.NewReader(`{"username":"test-admin","password":"correct horse battery staple"}`))
		req.Header.Set("Content-Type", "application/json")
		if forwardedProto != "" {
			req.Header.Set("X-Forwarded-Proto", forwardedProto)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		for _, c := range resp.Cookies() {
			if strings.HasSuffix(c.Name, "frankie_session") {
				return c
			}
		}
		return nil
	}
	_, srv, _, _ := testServer(t)
	if c := login(srv.URL, ""); c == nil || c.Name != SessionCookieName || c.Secure {
		t.Errorf("plain HTTP cookie = %+v", c)
	}
	c := login(srv.URL, "https")
	if c == nil || c.Name != SecureSessionCookieName || !c.Secure || c.Path != "/" || c.Domain != "" || !c.HttpOnly {
		t.Errorf("secure cookie = %+v, want a __Host- cookie (Secure, Path=/, no Domain)", c)
	}
}

// M20.1 (D263): Frankie is never framed, whatever route answers.
func TestNoFramingHeaders_M20_1(t *testing.T) {
	h := NoFraming(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/anything", nil))
	if rec.Code != http.StatusTeapot || rec.Header().Get("Content-Security-Policy") != "frame-ancestors 'none'" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("status %d, headers %v", rec.Code, rec.Header())
	}
}
