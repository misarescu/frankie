package registry

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeRegistry is an in-process OCI registry that enforces token auth and
// records every request it gets as "METHOD path?query".
type fakeRegistry struct {
	t    *testing.T
	host string
	// user and pass, when set, are what the token endpoint takes; a token
	// request without them gets a token that can only pull.
	user, pass string
	// private: nothing may be read without a token that has pull.
	refuseMount bool

	mu        sync.Mutex
	blobs     map[string]map[string][]byte // repo -> digest -> bytes
	manifests map[string]map[string]stored // repo -> tag or digest -> manifest
	tokens    map[string]map[string]bool   // token -> "repo:action" granted
	uploads   map[string]string            // upload id -> repo
	Requests  []string
}

type stored struct {
	mt    string
	bytes []byte
}

func newFakeRegistry(t *testing.T, host string) *fakeRegistry {
	return &fakeRegistry{t: t, host: host, blobs: map[string]map[string][]byte{}, manifests: map[string]map[string]stored{},
		tokens: map[string]map[string]bool{}, uploads: map[string]string{}}
}

func (f *fakeRegistry) addBlob(repo string, b []byte) string {
	d := digestOf(b)
	if f.blobs[repo] == nil {
		f.blobs[repo] = map[string][]byte{}
	}
	f.blobs[repo][d] = b
	return d
}

func (f *fakeRegistry) addManifest(repo, ref, mt string, b []byte) string {
	if f.manifests[repo] == nil {
		f.manifests[repo] = map[string]stored{}
	}
	d := digestOf(b)
	f.manifests[repo][ref] = stored{mt, b}
	f.manifests[repo][d] = stored{mt, b}
	return d
}

func (f *fakeRegistry) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Requests...)
}

func (f *fakeRegistry) count(prefix string) int {
	n := 0
	for _, r := range f.requests() {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.RequestURI())
	if r.URL.Path == "/token" {
		f.token(w, r)
		return
	}
	repo, rest, ok := splitName(strings.TrimPrefix(r.URL.Path, "/v2/"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	action := "pull"
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		action = "push"
	}
	if !f.allowed(r, repo, action) {
		scope := "repository:" + repo + ":pull,push"
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+f.host+`/token",service="fake",scope="`+scope+`"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case strings.HasPrefix(rest, "manifests/"):
		f.manifest(w, r, repo, strings.TrimPrefix(rest, "manifests/"))
	case rest == "blobs/uploads/":
		f.openUpload(w, r, repo)
	case strings.HasPrefix(rest, "blobs/uploads/"):
		f.finishUpload(w, r, repo, strings.TrimPrefix(rest, "blobs/uploads/"))
	case strings.HasPrefix(rest, "blobs/"):
		d := strings.TrimPrefix(rest, "blobs/")
		b, ok := f.blobs[repo][d]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", itoa(len(b)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(b)
		}
	default:
		http.NotFound(w, r)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func splitName(p string) (repo, rest string, ok bool) {
	for _, sep := range []string{"/manifests/", "/blobs/"} {
		if i := strings.Index(p, sep); i > 0 {
			return p[:i], p[i+1:], true
		}
	}
	return "", "", false
}

func (f *fakeRegistry) token(w http.ResponseWriter, r *http.Request) {
	user, pass, hasAuth := r.BasicAuth()
	if hasAuth && (user != f.user || pass != f.pass) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	logged := hasAuth && f.user != ""
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	tok := hex.EncodeToString(buf)
	grants := map[string]bool{}
	for _, s := range r.URL.Query()["scope"] {
		parts := strings.Split(s, ":") // repository:name:actions
		if len(parts) != 3 {
			continue
		}
		for _, a := range strings.Split(parts[2], ",") {
			if a == "pull" || logged {
				grants[parts[1]+":"+a] = true
			}
		}
	}
	f.tokens[tok] = grants
	_ = json.NewEncoder(w).Encode(map[string]string{"token": tok})
}

func (f *fakeRegistry) allowed(r *http.Request, repo, action string) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return f.tokens[tok][repo+":"+action]
}

func (f *fakeRegistry) manifest(w http.ResponseWriter, r *http.Request, repo, ref string) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		m, ok := f.manifests[repo][ref]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", m.mt)
		w.Header().Set("Docker-Content-Digest", digestOf(m.bytes))
		if r.Method == http.MethodGet {
			_, _ = w.Write(m.bytes)
		}
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		var body manifestBody
		_ = json.Unmarshal(b, &body)
		missing := func(d string) bool { _, ok := f.blobs[repo][d]; return !ok }
		for _, l := range body.Layers {
			if missing(l.Digest) {
				http.Error(w, "blob unknown", http.StatusBadRequest)
				return
			}
		}
		for _, m := range body.Manifests {
			if _, ok := f.manifests[repo][m.Digest]; !ok {
				http.Error(w, "manifest unknown", http.StatusBadRequest)
				return
			}
		}
		f.addManifest(repo, ref, r.Header.Get("Content-Type"), b)
		w.WriteHeader(http.StatusCreated)
	}
}

func (f *fakeRegistry) openUpload(w http.ResponseWriter, r *http.Request, repo string) {
	q := r.URL.Query()
	if d, from := q.Get("mount"), q.Get("from"); d != "" && !f.refuseMount {
		// A mount needs pull on the source repository too.
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if b, ok := f.blobs[from][d]; ok && f.tokens[tok][from+":pull"] {
			if f.blobs[repo] == nil {
				f.blobs[repo] = map[string][]byte{}
			}
			f.blobs[repo][d] = b
			w.WriteHeader(http.StatusCreated)
			return
		}
	}
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	id := hex.EncodeToString(buf)
	f.uploads[id] = repo
	w.Header().Set("Location", "https://"+f.host+"/v2/"+repo+"/blobs/uploads/"+id)
	w.WriteHeader(http.StatusAccepted)
}

func (f *fakeRegistry) finishUpload(w http.ResponseWriter, r *http.Request, repo, id string) {
	if f.uploads[id] != repo || r.Method != http.MethodPut {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	d := r.URL.Query().Get("digest")
	if digestOf(b) != d {
		http.Error(w, "digest invalid", http.StatusBadRequest)
		return
	}
	f.addBlob(repo, b)
	w.WriteHeader(http.StatusCreated)
}

// routeTransport sends requests for each fake's host to its test server.
type routeTransport map[string]*httptest.Server

func (rt routeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	srv, ok := rt[req.URL.Host]
	if !ok {
		return nil, &url.Error{Op: "dial", URL: req.URL.String(), Err: io.ErrUnexpectedEOF}
	}
	u, _ := url.Parse(srv.URL)
	r2 := req.Clone(req.Context())
	r2.Host = req.URL.Host
	r2.URL.Scheme, r2.URL.Host = "http", u.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// serve starts the fakes and returns an HTTP client that reaches them by
// their hosts.
func serve(t *testing.T, fakes ...*fakeRegistry) *http.Client {
	t.Helper()
	rt := routeTransport{}
	for _, f := range fakes {
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		rt[f.host] = srv
	}
	return &http.Client{Transport: rt}
}
