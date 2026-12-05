package previewproxy

import (
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"sync"
)

// ours are the cookies a preview never receives or sets. Frankie's session
// cookie is host-only and never reaches a preview host; it is listed anyway, so
// a misconfigured Domain attribute could not leak it.
//
// The plain names are the ones before the __Host- prefix (M20.1, D263), listed
// so a client that still has one never passes it on.
var ours = []string{CookieName, StateCookieName, "frankie_session", "__Host-frankie_session", "frankie_preview", "frankie_preview_state"}

// Header names the proxy sets on what it forwards (D263). Whatever a client
// sent under these names is removed first.
const (
	HeaderUser    = "X-Frankie-User"
	HeaderProject = "X-Frankie-Project"
)

// Proxy serves preview hosts: it admits a person through the Gate and
// reverse-proxies to the preview's upstream. It strips what is Frankie's (the
// preview cookie, the handshake state cookie, Authorization) so a preview never
// sees a credential, and it never sees Frankie's session cookie at all: that
// cookie is host-only on Frankie's own host.
type Proxy struct {
	Gate *Gate
	Log  *slog.Logger
	// Upstreams are the host patterns a preview's upstream must match
	// (previews.upstreams). Empty allows none: every preview answers an error
	// page naming the setting.
	Upstreams []string
	// Transport reaches upstreams. When nil the proxy builds one that refuses
	// to connect to this machine's own, link-local, unspecified and multicast
	// addresses, checked on the resolved address. A Transport set here brings
	// its own guard; tests only.
	Transport http.RoundTripper
	// AllowLocal admits upstreams on this machine's own addresses; tests only.
	AllowLocal bool

	once sync.Once
	tr   http.RoundTripper
}

func (p *Proxy) transport() http.RoundTripper {
	if p.Transport != nil {
		return p.Transport
	}
	p.once.Do(func() { p.tr = newTransport(p.AllowLocal) })
	return p.tr
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, ok := p.Gate.NormalizeHost(r.Host)
	if !ok {
		page(w, http.StatusNotFound, "No such preview", "This address is not a preview.", nil)
		return
	}
	if r.URL.Path == CallbackPath {
		p.callback(w, r, host)
		return
	}
	d := p.Gate.Decide(r.Context(), r, host, r.URL.RequestURI())
	if !Respond(w, r, d, p.log()) {
		return
	}
	p.forward(w, r, d)
}

func (p *Proxy) callback(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodGet {
		page(w, http.StatusMethodNotAllowed, "Not allowed", "Open this address from the sign-in.", nil)
		return
	}
	q := r.URL.Query()
	d := p.Gate.Callback(r.Context(), r, host, q.Get("ticket"), q.Get("rd"))
	Respond(w, r, d, p.log())
}

// Respond writes the response for every decision but Allow and reports whether
// the request may go on. It sets the decision's cookies first. The Proxy and
// the API's forward-auth route share it.
func Respond(w http.ResponseWriter, r *http.Request, d Decision, log *slog.Logger) bool {
	for _, c := range d.Cookies {
		http.SetCookie(w, c)
	}
	switch d.Kind {
	case Allow:
		return true
	case Redirect:
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, d.Location, http.StatusFound)
	case Unauthorized:
		w.Header().Set("WWW-Authenticate", `Bearer realm="frankie"`)
		page(w, http.StatusUnauthorized, "Sign in required", "Open this preview from a page in your browser to sign in with your Frankie account.", nil)
	case CrossSite:
		page(w, http.StatusForbidden, "Request refused", "This request came from another page, not from this preview. Open the preview's own address to use it.", nil)
	case Forbidden:
		page(w, http.StatusForbidden, "No access", "You are signed in, but your Frankie account has no access to this preview's project. Ask a project administrator to add you.", nil)
	case NotFound:
		page(w, http.StatusNotFound, "No such preview", "There is no preview at this address. It may have been merged, closed or removed.", nil)
	case NotReady:
		status := d.Target.Status
		if status == "" {
			status = "queued"
		}
		page(w, http.StatusServiceUnavailable, "Preview not ready", "This preview is "+status+". This page reloads by itself.", http.Header{"Retry-After": {"10"}, "Refresh": {"10"}})
	default:
		log.ErrorContext(r.Context(), "preview access could not be checked", "host", r.Host)
		page(w, http.StatusBadGateway, "Try again", "Frankie could not check your access just now.", nil)
	}
	return false
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, d Decision) {
	up, err := url.Parse(d.Target.Upstream)
	if err != nil || !usableUpstream(up, p.AllowLocal) {
		p.log().ErrorContext(r.Context(), "preview upstream is not a URL", "host", d.Target.Host)
		page(w, http.StatusBadGateway, "Preview unavailable", "This preview has no usable address.", nil)
		return
	}
	if len(p.Upstreams) == 0 {
		p.log().ErrorContext(r.Context(), "previews.upstreams is empty: no preview can be reached", "host", d.Target.Host)
		page(w, http.StatusBadGateway, "Previews are not reachable", "The administrator has not allowed any preview address yet (previews.upstreams is empty).", nil)
		return
	}
	if !UpstreamAllowed(p.Upstreams, up.Hostname()) {
		p.log().ErrorContext(r.Context(), "preview upstream is not in previews.upstreams", "host", d.Target.Host, "upstream", up.Hostname())
		page(w, http.StatusBadGateway, "Preview unavailable", "This preview's address is not one the administrator allowed (previews.upstreams).", nil)
		return
	}
	rp := &httputil.ReverseProxy{
		Transport: p.transport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(up)
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			// What a client sent as ours is never believed, under any spelling:
			// a server that maps `_` to `-` (CGI, Rack, PHP) would read
			// X_Frankie_User as ours.
			dropReserved(pr.Out.Header)
			pr.Out.Header.Set(HeaderUser, d.Person.Name())
			pr.Out.Header.Set(HeaderProject, d.Target.ProjectPrefix)
			pr.Out.Header.Del("Authorization")
			stripCookies(pr.Out.Header, ours...)
		},
		ModifyResponse: func(resp *http.Response) error {
			dropSetCookies(resp.Header, ours...)
			ensureFrameAncestors(resp.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.log().WarnContext(r.Context(), "preview upstream failed", "host", d.Target.Host, "err", err)
			page(w, http.StatusBadGateway, "Preview unavailable", "The preview did not answer. It may be restarting.", http.Header{"Retry-After": {"10"}})
		},
	}
	rp.ServeHTTP(w, r)
}

// usableUpstream accepts an http(s) address that is not this machine: the proxy
// runs inside the control plane's pod, whose loopback and link-local addresses
// (its own API, the node's metadata service) are never a preview.
func usableUpstream(u *url.URL, allowLocal bool) bool {
	if u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return false
	}
	if allowLocal {
		return true
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return false
	}
	if ip, err := netip.ParseAddr(h); err == nil && blockedAddr(ip) {
		return false
	}
	return true
}

// dropReserved removes every header that would read as one of ours: its name,
// lower-cased with `_` taken as `-`, is X-Frankie-User or X-Frankie-Project.
func dropReserved(h http.Header) {
	for k := range h {
		switch strings.ToLower(strings.ReplaceAll(k, "_", "-")) {
		case "x-frankie-user", "x-frankie-project":
			delete(h, k)
		}
	}
}

// ensureFrameAncestors keeps a preview from being framed by another preview
// (the same site) or by Frankie's pages: a response that says nothing about
// framing gets `frame-ancestors 'self'`. One that sets X-Frame-Options or a
// frame-ancestors directive of its own keeps it. A second Content-Security-
// Policy header only adds to the first; browsers enforce both.
func ensureFrameAncestors(h http.Header) {
	if h.Get("X-Frame-Options") != "" {
		return
	}
	for _, v := range h.Values("Content-Security-Policy") {
		for part := range strings.SplitSeq(v, ";") {
			if f := strings.Fields(strings.ToLower(part)); len(f) > 0 && f[0] == "frame-ancestors" {
				return
			}
		}
	}
	h.Add("Content-Security-Policy", "frame-ancestors 'self'")
}

func (p *Proxy) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// stripCookies removes the named cookies from the Cookie headers and keeps the
// rest.
func stripCookies(h http.Header, names ...string) {
	lines := h.Values("Cookie")
	if len(lines) == 0 {
		return
	}
	h.Del("Cookie")
	var keep []string
	for _, line := range lines {
		for part := range strings.SplitSeq(line, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name, _, _ := strings.Cut(part, "=")
			if !hasName(names, strings.TrimSpace(name)) {
				keep = append(keep, part)
			}
		}
	}
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
}

// dropSetCookies removes Set-Cookie headers for the named cookies, so a
// preview cannot plant ours.
func dropSetCookies(h http.Header, names ...string) {
	lines := h.Values("Set-Cookie")
	if len(lines) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, line := range lines {
		name, _, _ := strings.Cut(line, "=")
		if !hasName(names, strings.TrimSpace(name)) {
			h.Add("Set-Cookie", line)
		}
	}
}

func hasName(names []string, n string) bool {
	for _, x := range names {
		if x == n {
			return true
		}
	}
	return false
}

// page writes a small HTML page. The text is escaped; none of it comes from a
// request.
func page(w http.ResponseWriter, status int, title, text string, extra http.Header) {
	h := w.Header()
	for k, v := range extra {
		h[k] = v
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>%[1]s</title><style>body{font:16px/1.5 system-ui,sans-serif;margin:0;display:grid;min-height:100vh;place-items:center;background:#0f172a;color:#e2e8f0}main{max-width:28rem;padding:2rem}h1{font-size:1.25rem;margin:0 0 .5rem}p{margin:0;color:#94a3b8}</style></head><body><main><h1>%[1]s</h1><p>%[2]s</p></main></body></html>`, html.EscapeString(title), html.EscapeString(text))
}
