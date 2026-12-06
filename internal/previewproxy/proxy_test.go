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
	pe.front = httptest.NewServer(&Proxy{Gate: pe.gate, AllowLocal: true, Upstreams: []string{"127.0.0.1"}})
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
	front := httptest.NewServer(&Proxy{Gate: e.gate, Upstreams: []string{"*"}})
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

func TestProxyDropsReservedHeadersUnderAnySpelling_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	resp := pe.do(t, "GET", testHost, "/", http.Header{
		"X_Frankie_User":    {"admin@evil"},
		"X-Frankie_Project": {"zz"},
		"x_frankie-user":    {"admin@evil"},
		"X-FRANKIE-USER":    {"admin@evil"},
		"X-Frankie-Users":   {"kept: not a reserved name"},
	}, member)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	up := <-pe.got
	for k, v := range up.Header {
		switch strings.ToLower(strings.ReplaceAll(k, "_", "-")) {
		case "x-frankie-user":
			if len(v) != 1 || v[0] != "member@example.com" || k != HeaderUser {
				t.Errorf("header %q = %q, want only ours", k, v)
			}
		case "x-frankie-project":
			if len(v) != 1 || v[0] != "gc" || k != HeaderProject {
				t.Errorf("header %q = %q, want only ours", k, v)
			}
		}
	}
	if up.Header.Get("X-Frankie-Users") == "" {
		t.Error("a header that only looks like ours was dropped")
	}
}

func TestProxyFramesOnlyBySelf_M20_1(t *testing.T) {
	cases := []struct {
		name    string
		headers http.Header
		want    []string // Content-Security-Policy values
		xfo     string
	}{
		{"silent preview", http.Header{}, []string{"frame-ancestors 'self'"}, ""},
		{"csp without frame-ancestors", http.Header{"Content-Security-Policy": {"default-src 'self'"}}, []string{"default-src 'self'", "frame-ancestors 'self'"}, ""},
		{"csp with frame-ancestors", http.Header{"Content-Security-Policy": {"default-src 'self'; Frame-Ancestors https://x.example"}}, []string{"default-src 'self'; Frame-Ancestors https://x.example"}, ""},
		{"x-frame-options", http.Header{"X-Frame-Options": {"SAMEORIGIN"}}, nil, "SAMEORIGIN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe := newProxyEnv(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header()[k] = v
				}
			})
			resp := pe.do(t, "GET", testHost, "/", nil, pe.cookieFor(t, testHost, personMember))
			if got := resp.Header.Values("Content-Security-Policy"); strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("Content-Security-Policy = %q, want %q", got, tc.want)
			}
			if resp.Header.Get("X-Frame-Options") != tc.xfo {
				t.Errorf("X-Frame-Options = %q, want %q", resp.Header.Get("X-Frame-Options"), tc.xfo)
			}
		})
	}
}

// M20.1 (D263): another preview is the same site, so a request with this
// preview's cookie that a page of another origin made is refused.
func TestProxyRefusesCrossPreviewRequests_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	cases := []struct {
		name   string
		method string
		header http.Header
		status int
	}{
		{"same-origin fetch", "GET", http.Header{"Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Mode": {"cors"}}, 200},
		{"typed address", "GET", http.Header{"Sec-Fetch-Site": {"none"}, "Sec-Fetch-Mode": {"navigate"}}, 200},
		{"cross-site fetch from another preview", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"cors"}, "Origin": {"https://gc-2.example.org"}}, 403},
		{"cross-site no-cors subresource", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Dest": {"script"}}, 403},
		{"link from another preview", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}, 200},
		{"link from another site", "GET", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}, 200},
		{"iframe in another preview", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"iframe"}}, 403},
		{"form post from another preview", "POST", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"}}, 403},
		{"websocket from another preview", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"websocket"}}, 403},
		{"old browser: write from another preview", "POST", http.Header{"Origin": {"https://gc-2.example.org"}}, 403},
		{"old browser: write with a null origin", "POST", http.Header{"Origin": {"null"}}, 403},
		{"old browser: write from itself", "POST", http.Header{"Origin": {"https://gc-1.example.org"}}, 200},
		{"old browser: write with no origin", "PUT", http.Header{}, 200},
		{"old browser: read", "GET", http.Header{}, 200},
		{"old browser: read with a foreign origin header", "GET", http.Header{"Origin": {"https://gc-2.example.org"}}, 200},
		{"old browser: websocket from another preview", "GET", http.Header{"Origin": {"https://gc-2.example.org"}, "Upgrade": {"websocket"}, "Connection": {"Upgrade"}}, 403},
		{"old browser: websocket from itself", "GET", http.Header{"Origin": {"https://gc-1.example.org"}}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := pe.do(t, tc.method, testHost, "/x", tc.header, member)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			select {
			case <-pe.got:
				if tc.status != 200 {
					t.Error("a refused request reached the upstream")
				}
			default:
				if tc.status == 200 {
					t.Error("an admitted request did not reach the upstream")
				}
			}
			if tc.status == 403 && !strings.Contains(body(t, resp), "another page") {
				t.Errorf("body = %s", body(t, resp))
			}
		})
	}
	// A personal token is not sent by a browser on its own: no check.
	resp := pe.do(t, "POST", testHost, "/x", http.Header{"Authorization": {"Bearer frk_member"}, "Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"cors"}})
	if resp.StatusCode != 200 {
		t.Errorf("token request: status %d", resp.StatusCode)
	}
	<-pe.got
}

func TestProxyUpstreamAllowlist_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	front := func(upstreams ...string) *httptest.Server {
		srv := httptest.NewServer(&Proxy{Gate: pe.gate, AllowLocal: true, Upstreams: upstreams})
		t.Cleanup(srv.Close)
		return srv
	}
	get := func(srv *httptest.Server) *http.Response {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/", nil)
		req.Host = testHost
		req.AddCookie(member)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for name, tc := range map[string]struct {
		upstreams []string
		status    int
		text      string
	}{
		"no list allows none":           {nil, 502, "previews.upstreams is empty"},
		"a list that does not match":    {[]string{"*.svc.cluster.local"}, 502, "not one the administrator allowed"},
		"an exact host":                 {[]string{"127.0.0.1"}, 200, ""},
		"a pattern":                     {[]string{"*.svc.cluster.local", "127.*"}, 200, ""},
		"a pattern is a whole host":     {[]string{"127.0.0"}, 502, "not one the administrator allowed"},
		"a host suffix is not a prefix": {[]string{"*.0.0.1x"}, 502, "not one the administrator allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			resp := get(front(tc.upstreams...))
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.status || !strings.Contains(string(b), tc.text) {
				t.Errorf("status %d, body %s", resp.StatusCode, b)
			}
			if tc.status == 200 {
				<-pe.got
			}
		})
	}
}

// M20.1 (D263): the address a name resolves to is checked when the connection
// is made, so a name that resolves to this machine is refused whatever it is called.
func TestUpstreamDialRefusesBlockedAddresses_M20_1(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	t.Cleanup(up.Close)
	do := func(rt http.RoundTripper) error {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", up.URL, nil)
		resp, err := rt.RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := do(newTransport(false)); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("guarded transport reached a loopback server: %v", err)
	}
	if err := do(newTransport(true)); err != nil {
		t.Errorf("the test transport cannot reach it: %v", err)
	}
	for _, addr := range []string{"127.0.0.1:80", "[::1]:80", "169.254.169.254:80", "[fe80::1]:80", "0.0.0.0:80", "[::]:80", "224.0.0.1:80", "[::ffff:127.0.0.1]:80", "[::ffff:169.254.169.254]:80"} {
		if err := refuseBlockedAddr("tcp", addr, nil); err == nil {
			t.Errorf("%s was allowed", addr)
		}
	}
	for _, addr := range []string{"10.1.2.3:80", "[2001:db8::1]:80", "172.16.0.9:443", "100.64.0.1:80"} {
		if err := refuseBlockedAddr("tcp", addr, nil); err != nil {
			t.Errorf("%s was refused: %v", addr, err)
		}
	}
	if err := refuseBlockedAddr("tcp", "not an address", nil); err == nil {
		t.Error("a malformed address was allowed")
	}
}

func TestPreviewCookieIsHostPrefixed_M20_1(t *testing.T) {
	for _, n := range []string{CookieName, StateCookieName} {
		if !strings.HasPrefix(n, "__Host-") {
			t.Errorf("cookie %q is not __Host- prefixed", n)
		}
	}
	// Whatever a client still holds under a name of ours is never passed on.
	h := http.Header{"Cookie": {"frankie_preview=x; __Host-frankie_session=y; __Host-frankie_preview=z; a=1"}}
	stripCookies(h, ours...)
	if got := h.Get("Cookie"); got != "a=1" {
		t.Errorf("Cookie = %q", got)
	}
}

// M20.1 (D263): the forged-session and signed-out cases at the proxy.
func TestProxyEndsWithTheFrankieSession_M20_1(t *testing.T) {
	pe := newProxyEnv(t, nil)
	member := pe.cookieFor(t, testHost, personMember)
	if resp := pe.do(t, "GET", testHost, "/", pageHeaders(), member); resp.StatusCode != 200 {
		t.Fatalf("before sign-out: %d", resp.StatusCode)
	}
	<-pe.got
	pe.access.endSession(testSession)
	// The answer is reused for the access window, which is the only delay.
	if resp := pe.do(t, "GET", testHost, "/", pageHeaders(), member); resp.StatusCode != 200 {
		t.Errorf("inside the cache window: %d", resp.StatusCode)
	}
	<-pe.got
	*pe.now = pe.now.Add(DefaultAccessTTL)
	if resp := pe.do(t, "GET", testHost, "/", pageHeaders(), member); resp.StatusCode != 302 {
		t.Errorf("after sign-out: %d, want a sign-in redirect", resp.StatusCode)
	}
	select {
	case <-pe.got:
		t.Error("a signed-out person's cookie reached the upstream")
	default:
	}
}
