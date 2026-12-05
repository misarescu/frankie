package previewproxy

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// proxyEnv serves the proxy in front of an upstream that records what it got.
type proxyEnv struct {
	*env
	front    *httptest.Server
	upstream *httptest.Server
	got      chan *http.Request
}

func newProxyEnv(t *testing.T, upstream http.HandlerFunc) *proxyEnv {
	t.Helper()
	pe := &proxyEnv{env: newEnv(t), got: make(chan *http.Request, 8)}
	pe.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pe.got <- r.Clone(r.Context())
		if upstream != nil {
			upstream(w, r)
			return
		}
		_, _ = io.WriteString(w, "preview body")
	}))
	t.Cleanup(pe.upstream.Close)
	pe.target.Upstream = pe.upstream.URL + "/base"
	pe.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: pe.target}}
	pe.front = httptest.NewServer(&Proxy{Gate: pe.gate, AllowLocal: true})
	t.Cleanup(pe.front.Close)
	return pe
}

// reply is a response whose body is already read and closed.
type reply struct {
	StatusCode int
	Header     http.Header
	text       string
	cookies    []*http.Cookie
}

func (r *reply) Cookies() []*http.Cookie { return r.cookies }

func (pe *proxyEnv) do(t *testing.T, method, host, path string, header http.Header, cs ...*http.Cookie) *reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, pe.front.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, v := range header {
		req.Header[k] = v
	}
	for _, c := range cs {
		req.AddCookie(c)
	}
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return &reply{StatusCode: resp.StatusCode, Header: resp.Header, text: string(b), cookies: resp.Cookies()}
}

func body(t *testing.T, r *reply) string {
	t.Helper()
	return r.text
}

func pageHeaders() http.Header { return http.Header{"Accept": {"text/html"}} }

func TestProxyForwardsToTheUpstream_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	resp := pe.do(t, "GET", testHost, "/dir/page?x=1", http.Header{"X-Frankie-User": {"admin@evil"}, "X-Frankie-Project": {"zz"}}, member)
	if resp.StatusCode != 200 || body(t, resp) != "preview body" {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	up := <-pe.got
	if up.URL.Path != "/base/dir/page" || up.URL.RawQuery != "x=1" {
		t.Errorf("upstream saw %s?%s", up.URL.Path, up.URL.RawQuery)
	}
	if up.Host != strings.TrimPrefix(pe.upstream.URL, "http://") {
		t.Errorf("upstream Host = %q", up.Host)
	}
	if got := up.Header.Get(HeaderUser); got != "member@example.com" {
		t.Errorf("%s = %q (a client's own value must not survive)", HeaderUser, got)
	}
	if got := up.Header.Values(HeaderProject); len(got) != 1 || got[0] != "gc" {
		t.Errorf("%s = %q", HeaderProject, got)
	}
	if up.Header.Get("X-Forwarded-Host") != testHost || up.Header.Get("X-Forwarded-Proto") != "https" {
		t.Errorf("forwarded headers: %v", up.Header)
	}
}

func TestProxyStripsWhatIsFrankies_M20_1(t *testing.T) {
	pe := newProxyEnv(t, func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "planted"})
		http.SetCookie(w, &http.Cookie{Name: "frankie_session", Value: "planted"})
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "1"})
	})
	member := pe.cookieFor(t, testHost, personMember)

	// A cookie and a token both present: only a token is checked, so use a
	// separate request for each credential.
	hdr := http.Header{}
	resp := pe.do(t, "GET", testHost, "/", hdr, member, &http.Cookie{Name: "app", Value: "mine"}, &http.Cookie{Name: "frankie_session", Value: "session-secret"}, stateCookie(testState))
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	up := <-pe.got
	if got := up.Header.Get("Cookie"); got != "app=mine" {
		t.Errorf("upstream Cookie = %q, want only the app's own", got)
	}
	var names []string
	for _, c := range resp.Cookies() {
		names = append(names, c.Name)
	}
	if len(names) != 1 || names[0] != "app" {
		t.Errorf("response cookies = %v, want only app", names)
	}

	// A personal token is a credential for us and never reaches the preview.
	hdr = http.Header{"Authorization": {"Bearer frk_member"}}
	tokenResp := pe.do(t, "GET", testHost, "/", hdr)
	if tokenResp.StatusCode != 200 {
		t.Fatalf("token request status = %d", tokenResp.StatusCode)
	}
	if up := <-pe.got; up.Header.Get("Authorization") != "" {
		t.Errorf("upstream saw Authorization %q", up.Header.Get("Authorization"))
	}
}

func TestProxyPages_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	outsider := pe.cookieFor(t, testHost, personOut)

	cases := []struct {
		name   string
		host   string
		path   string
		header http.Header
		cs     []*http.Cookie
		status int
		in     string
	}{
		{"not a preview host", "evil.org", "/", pageHeaders(), nil, 404, "not a preview"},
		{"two labels", "a.gc-1.example.org", "/", pageHeaders(), nil, 404, "not a preview"},
		{"unknown preview", "gc-9.example.org", "/", pageHeaders(), []*http.Cookie{pe.cookieFor(t, "gc-9.example.org", personMember)}, 404, "no preview"},
		{"signed out page load", testHost, "/x", pageHeaders(), nil, 302, ""},
		{"signed out fetch", testHost, "/x", http.Header{"Accept": {"application/json"}}, nil, 401, "Sign in required"},
		{"outsider", testHost, "/", pageHeaders(), []*http.Cookie{outsider}, 403, "no access"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := pe.do(t, "GET", tc.host, tc.path, tc.header, tc.cs...)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			if b := body(t, resp); tc.in != "" && !strings.Contains(strings.ToLower(b), strings.ToLower(tc.in)) {
				t.Errorf("body = %s", b)
			}
			select {
			case <-pe.got:
				t.Error("the refused request reached the upstream")
			default:
			}
		})
	}

	// Not ready.
	tg := pe.target
	tg.Ready, tg.Status = false, "deploying"
	pe.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
	resp := pe.do(t, "GET", testHost, "/", pageHeaders(), member)
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" || !strings.Contains(body(t, resp), "deploying") {
		t.Errorf("not ready: status %d", resp.StatusCode)
	}
}

func TestProxyLoginRedirectCarriesTheState_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	resp := pe.do(t, "GET", testHost, "/a/b?c=d", pageHeaders())
	if resp.StatusCode != 302 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || loc.Host != "frankie.example.org" || loc.Path != AuthorizePath {
		t.Fatalf("location = %v", resp.Header.Get("Location"))
	}
	var state *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == StateCookieName {
			state = c
		}
	}
	if state == nil || state.Value != loc.Query().Get("state") || !state.HttpOnly || !state.Secure || state.Domain != "" {
		t.Errorf("state cookie = %+v", state)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("the sign-in redirect may be cached")
	}
}

func TestProxyCallbackThenBrowse_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	tk := pe.ticket(t, testHost, personMember, testState)
	path := CallbackPath + "?ticket=" + url.QueryEscape(tk) + "&rd=" + url.QueryEscape("/deep?a=b")
	resp := pe.do(t, "GET", testHost, path, nil, stateCookie(testState))
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/deep?a=b" {
		t.Fatalf("callback: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == CookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no preview cookie")
	}
	if resp := pe.do(t, "GET", testHost, "/deep", nil, cookie); resp.StatusCode != 200 {
		t.Errorf("with the cookie: status %d", resp.StatusCode)
	}
	// The cookie is for this host only.
	if resp := pe.do(t, "GET", "gc-2.example.org", "/", pageHeaders(), cookie); resp.StatusCode != 302 {
		t.Errorf("on another host: status %d, want a sign-in redirect", resp.StatusCode)
	}
	// The ticket cannot be used twice.
	if resp := pe.do(t, "GET", testHost, path, nil, stateCookie(testState)); resp.StatusCode != 401 {
		t.Errorf("replayed ticket: status %d", resp.StatusCode)
	}
}

func TestProxyCallbackRefusesWritesAndBadTickets_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	if resp := pe.do(t, "POST", testHost, CallbackPath, nil); resp.StatusCode != 405 {
		t.Errorf("POST: status %d", resp.StatusCode)
	}
	if resp := pe.do(t, "GET", testHost, CallbackPath+"?ticket=junk", nil, stateCookie(testState)); resp.StatusCode != 401 {
		t.Errorf("junk ticket: status %d", resp.StatusCode)
	}
	// The callback path is Frankie's, not the preview's: it is never proxied.
	select {
	case <-pe.got:
		t.Error("a callback request reached the upstream")
	default:
	}
}

func TestProxyUpstreamDown_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	pe.upstream.Close()
	resp := pe.do(t, "GET", testHost, "/", pageHeaders(), pe.cookieFor(t, testHost, personMember))
	if resp.StatusCode != 502 || !strings.Contains(body(t, resp), "did not answer") {
		t.Errorf("status = %d", resp.StatusCode)
	}
}

func TestProxyRefusesAnUnusableUpstream_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	for _, up := range []string{"file:///etc/passwd", "ftp://x", "not a url", "http://"} {
		tg := pe.target
		tg.Upstream = up
		pe.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
		if resp := pe.do(t, "GET", testHost, "/", pageHeaders(), pe.cookieFor(t, testHost, personMember)); resp.StatusCode != 502 {
			t.Errorf("upstream %q: status %d", up, resp.StatusCode)
		}
	}
}

func TestProxyFailsClosedWhenAccessCannotBeChecked_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	pe.access.err = io.ErrUnexpectedEOF
	if resp := pe.do(t, "GET", testHost, "/", pageHeaders(), pe.cookieFor(t, testHost, personMember)); resp.StatusCode != 502 {
		t.Errorf("status = %d", resp.StatusCode)
	}
	select {
	case <-pe.got:
		t.Error("a request went through without an access check")
	default:
	}
}

func TestProxyPagesAreEscapedAndLocked_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	tg := pe.target
	tg.Ready, tg.Status = false, `<script>alert(1)</script>`
	pe.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
	resp := pe.do(t, "GET", testHost, "/", pageHeaders(), pe.cookieFor(t, testHost, personMember))
	b := body(t, resp)
	if strings.Contains(b, "<script>alert") {
		t.Errorf("status text not escaped: %s", b)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("CSP = %q", resp.Header.Get("Content-Security-Policy"))
	}
}

func TestProxyWebSocketUpgrade_M20_1(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "no upgrade", 400)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("echo:" + line)
		_ = rw.Flush()
	}))
	t.Cleanup(up.Close)
	pe := newProxyEnv(t, nil)
	tg := pe.target
	tg.Upstream = up.URL
	pe.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(pe.front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	cookie := pe.cookieFor(t, testHost, personMember)
	_, _ = io.WriteString(conn, "GET /socket HTTP/1.1\r\nHost: "+testHost+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nCookie: "+cookie.String()+"\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("handshake: %v, %v", resp, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.WriteString(conn, "hello\n")
	line, _ := br.ReadString('\n')
	if line != "echo:hello\n" {
		t.Errorf("echo = %q", line)
	}
}

func TestProxyWebSocketNeedsAccess_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(pe.front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET /socket HTTP/1.1\r\nHost: "+testHost+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("status = %v, %v", resp, err)
	}
	defer func() { _ = resp.Body.Close() }()
	select {
	case <-pe.got:
		t.Error("an unauthenticated upgrade reached the upstream")
	default:
	}
}

func TestStripCookiesKeepsTheRest_M20_1(t *testing.T) {
	h := http.Header{"Cookie": {"a=1; frankie_preview=x", "frankie_session=y; b=2"}}
	stripCookies(h, ours...)
	if got := h.Get("Cookie"); got != "a=1; b=2" {
		t.Errorf("Cookie = %q", got)
	}
	only := http.Header{"Cookie": {"frankie_preview=x"}}
	stripCookies(only, ours...)
	if _, ok := only["Cookie"]; ok {
		t.Errorf("an empty Cookie header was left: %v", only)
	}
}

func TestProxyRefusesUpstreamsOnItsOwnMachine_M20_1(t *testing.T) {
	e := newEnv(t)
	front := httptest.NewServer(&Proxy{Gate: e.gate})
	t.Cleanup(front.Close)
	for _, up := range []string{
		"http://127.0.0.1:8080", "http://localhost:8080", "http://app.localhost", "http://[::1]:80", "http://[::ffff:127.0.0.1]:80",
		"http://169.254.169.254/latest", "http://0.0.0.0:80", "http://user:pw@svc.example", "http://[fe80::1]:80",
	} {
		tg := e.target
		tg.Upstream = up
		e.gate.Lookup = fakeLookup{targets: map[string]Target{testHost: tg}}
		req, _ := http.NewRequestWithContext(t.Context(), "GET", front.URL+"/", nil)
		req.Host = testHost
		req.AddCookie(e.cookieFor(t, testHost, personMember))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 502 {
			t.Errorf("upstream %q: status %d, want 502", up, resp.StatusCode)
		}
	}
	for _, ok := range []string{"http://frankie-web.frankie-pr-3.svc.cluster.local:3000", "https://10.1.2.3", "http://[2001:db8::1]"} {
		u, _ := url.Parse(ok)
		if !usableUpstream(u, false) {
			t.Errorf("upstream %q refused", ok)
		}
	}
}
