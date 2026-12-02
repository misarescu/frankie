package gitlab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/domain"
)

var _ connectors.Provider = (*Client)(nil)

func TestClientCoreOperations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"username": "bot"})
		case r.URL.Path == "/projects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"path_with_namespace": "grp/sub/app",
					"http_url_to_repo":    "https://gitlab.example.com/grp/sub/app.git",
					"default_branch":      "main",
					"visibility":          "private",
				},
			})
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/commits/main":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "abc123"})
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/branches/feat":
			_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": "def456"}})
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/branches/missing":
			http.NotFound(w, r)
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/files/README.md/raw":
			_, _ = w.Write([]byte("hello gitlab"))
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/compare":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"compare_overflow": false,
				"diffs": []map[string]any{
					{"old_path": "a.go", "new_path": "a.go", "diff": "+line"},
					{"old_path": "old.go", "new_path": "new.go", "renamed_file": true},
				},
			})
		case r.URL.EscapedPath() == "/projects/grp%2Fsub%2Fapp/repository/tree":
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"path": "a.go", "type": "blob"},
				{"path": "dir", "type": "tree"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("glpat-secret", "https://gitlab.example.com", srv.URL)
	if c.ProviderKind() != domain.GitProviderGitLab {
		t.Fatalf("ProviderKind = %q", c.ProviderKind())
	}
	if got := c.CommitURL("grp/sub/app", "abc"); got != "https://gitlab.example.com/grp/sub/app/-/commit/abc" {
		t.Fatalf("CommitURL = %q", got)
	}
	authFn, err := c.Authorizer(t.Context())
	if err != nil {
		t.Fatalf("Authorizer: %v", err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://gitlab.example.com/grp/sub/app.git", nil)
	authFn(req)
	if u, p, ok := req.BasicAuth(); !ok || u != "oauth2" || p != "glpat-secret" {
		t.Fatalf("BasicAuth = (%q, %q, %v)", u, p, ok)
	}

	summary, err := c.TestConnection(t.Context())
	if err != nil || !strings.Contains(summary, "bot") {
		t.Fatalf("TestConnection = %q, %v", summary, err)
	}
	repos, err := c.ListRepositories(t.Context())
	if err != nil || len(repos) != 1 || repos[0].FullName != "grp/sub/app" {
		t.Fatalf("ListRepositories = %+v, %v", repos, err)
	}
	if sha, err := c.ResolveRef(t.Context(), "grp/sub/app", "main"); err != nil || sha != "abc123" {
		t.Fatalf("ResolveRef = %q, %v", sha, err)
	}
	if sha, ok, err := c.BranchHead(t.Context(), "grp/sub/app", "feat"); err != nil || !ok || sha != "def456" {
		t.Fatalf("BranchHead = %q, %v, %v", sha, ok, err)
	}
	if _, ok, err := c.BranchHead(t.Context(), "grp/sub/app", "missing"); err != nil || ok {
		t.Fatalf("BranchHead(missing) = %v, %v", ok, err)
	}
	if data, ok, err := c.FileAt(t.Context(), "grp/sub/app", "README.md", "main"); err != nil || !ok || string(data) != "hello gitlab" {
		t.Fatalf("FileAt = %q, %v, %v", data, ok, err)
	}
	files, complete, err := c.Compare(t.Context(), "grp/sub/app", "abc", "def")
	if err != nil || !complete || len(files) != 2 || files[1].Status != "renamed" || files[1].PreviousFilename != "old.go" {
		t.Fatalf("Compare = %+v, %v, %v", files, complete, err)
	}
	paths, complete, err := c.ListFiles(t.Context(), "grp/sub/app", "abc")
	if err != nil || !complete || len(paths) != 1 || paths[0] != "a.go" {
		t.Fatalf("ListFiles = %+v, %v, %v", paths, complete, err)
	}
}

// instantWaits makes c wait without sleeping and records each wait.
func instantWaits(c *Client) (*Client, *[]time.Duration) {
	var waits []time.Duration
	c.retry = transient.Policy{After: func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}}
	return c, &waits
}

// A host's passing 5xx does not fail a read; a 401 fails at once.
func TestClientRetriesServerErrorsOfReads(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"id":"abc123"}`))
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("tok", "", srv.URL))
	sha, err := c.ResolveRef(t.Context(), "acme/app", "main")
	if err != nil || sha != "abc123" || calls != 3 || len(*waits) != 2 {
		t.Fatalf("sha = %q, err = %v, calls = %d, waits = %v", sha, err, calls, *waits)
	}

	calls = 0
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer unauthorized.Close()
	c, _ = instantWaits(NewClient("tok", "", unauthorized.URL))
	if _, err := c.ResolveRef(t.Context(), "acme/app", "main"); err == nil || calls != 1 {
		t.Errorf("err = %v, calls = %d, want one failed call", err, calls)
	}
}

// A 429's Retry-After is honored.
func TestClientHonorsRetryAfter(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Retry-After", "23")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"id":"abc123"}`))
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("tok", "", srv.URL))
	if _, err := c.ResolveRef(t.Context(), "acme/app", "main"); err != nil || len(*waits) != 1 || (*waits)[0] != 23*time.Second {
		t.Errorf("err = %v, waits = %v, want 23s", err, *waits)
	}
}

// Other writes (an issue, a note) are not repeated after a 5xx.
func TestClientDoesNotRepeatWritesThatMayHaveRun(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("tok", "", srv.URL))
	if err := c.do(t.Context(), http.MethodPost, "/projects/1/issues", map[string]string{"title": "t"}, nil); err == nil || calls != 1 {
		t.Errorf("err = %v, calls = %d, want one failed call", err, calls)
	}
}
