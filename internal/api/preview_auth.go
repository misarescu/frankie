package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/previewproxy"
)

// Preview reach (M20.1, D219 (3), D263). A person opens a preview at
// https://<key>.<domain>; the preview proxy sends a browser with no preview
// cookie here, to /api/previews/authorize, on Frankie's own origin where the
// session cookie lives. This route checks the person's access to the preview's
// project and sends the browser back with a 60-second ticket for that one host.
// The session cookie is host-only and never reaches a preview host.

// previewAuthorize is the handshake: GET /api/previews/authorize?host=&rd=&state=.
func (s *Server) previewAuthorize(w http.ResponseWriter, r *http.Request) {
	g := s.Previews
	if g == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	host, ok := g.NormalizeHost(q.Get("host"))
	state := q.Get("state")
	if !ok || !previewproxy.ValidState(state) {
		http.Error(w, "not a preview address", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	actor, ok := s.authenticate(r)
	if !ok {
		// Signed out: sign in, then come back to this very request. The next
		// path is on this origin, which is all the sign-in page accepts.
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	if !actor.ViaSession {
		http.Error(w, "open this from a signed-in browser", http.StatusForbidden)
		return
	}
	t, err := g.Lookup.PreviewByHost(r.Context(), host)
	switch {
	case errors.Is(err, previewproxy.ErrNotFound):
		http.Error(w, "no such preview", http.StatusNotFound)
		return
	case err != nil:
		s.Log.ErrorContext(r.Context(), "preview lookup", "host", host, "err", err)
		http.Error(w, "could not look the preview up", http.StatusBadGateway)
		return
	}
	allowed, err := s.can(r.Context(), actor, t.ProjectID, domain.PermViewProject)
	if err != nil {
		s.Log.ErrorContext(r.Context(), "preview access", "host", host, "err", err)
		http.Error(w, "could not check your access", http.StatusBadGateway)
		return
	}
	if !allowed {
		http.Error(w, "you have no access to this preview's project", http.StatusForbidden)
		return
	}
	ticket, err := g.Signer.IssueTicket(host, actor.User.ID.String(), state)
	if err != nil {
		http.Error(w, "could not sign you in to the preview", http.StatusInternalServerError)
		return
	}
	back := url.URL{
		Scheme: "https", Host: host, Path: previewproxy.CallbackPath,
		RawQuery: url.Values{"ticket": {ticket}, "rd": {previewproxy.SafeRD(q.Get("rd"))}}.Encode(),
	}
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// previewForwardAuth is GET /api/previews/auth, for a gateway that proxies the
// preview hosts itself and asks Frankie first (Traefik ForwardAuth). It reads
// the forwarded host, method and URI, and the request's own credentials (the
// preview cookie or a personal token), and answers like the proxy would: 200
// with X-Frankie-User and X-Frankie-Project to let the request through, else a
// redirect, 401, 403, 404 or 503 for the gateway to hand to the browser. Its
// answer says only whether the credential the caller presents is good for the
// host the caller names, so it needs no trust in the gateway.
func (s *Server) previewForwardAuth(w http.ResponseWriter, r *http.Request) {
	g := s.Previews
	if g == nil {
		http.NotFound(w, r)
		return
	}
	host, ok := g.NormalizeHost(r.Header.Get("X-Forwarded-Host"))
	if !ok {
		http.Error(w, "not a preview address", http.StatusBadRequest)
		return
	}
	uri := r.Header.Get("X-Forwarded-Uri")
	if uri == "" || !strings.HasPrefix(uri, "/") {
		uri = "/"
	}
	// What the browser asked for, not this call to us.
	fr := r.Clone(r.Context())
	fr.Method = http.MethodGet
	if m := r.Header.Get("X-Forwarded-Method"); m != "" {
		fr.Method = strings.ToUpper(m)
	}
	var d previewproxy.Decision
	if pu, err := url.Parse(uri); err == nil && pu.Path == previewproxy.CallbackPath {
		q := pu.Query()
		d = g.Callback(r.Context(), fr, host, q.Get("ticket"), q.Get("rd"))
	} else {
		d = g.Decide(r.Context(), fr, host, uri)
	}
	if !previewproxy.Respond(w, r, d, s.Log) {
		return
	}
	w.Header().Set(previewproxy.HeaderUser, d.Person.Name())
	w.Header().Set(previewproxy.HeaderProject, d.Target.ProjectPrefix)
	w.WriteHeader(http.StatusOK)
}
