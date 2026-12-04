package bitbucket

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

var _ connectors.Provider = (*Client)(nil)

func TestClientCoreOperations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "bbuser" || p != "bbpass" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"username": "bbuser"})
		case "/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{
						"full_name":  "ws/demo",
						"is_private": true,
						"mainbranch": map[string]string{"name": "main"},
						"links": map[string]any{
							"clone": []map[string]string{{"name": "https", "href": "https://bbuser@bitbucket.org/ws/demo.git"}},
						},
					},
				},
			})
		case "/repositories/ws/demo/commit/main":
			_ = json.NewEncoder(w).Encode(map[string]string{"hash": "abc123"})
		case "/repositories/ws/demo/refs/branches/feat":
			_ = json.NewEncoder(w).Encode(map[string]any{"target": map[string]string{"hash": "def456"}})
		case "/repositories/ws/demo/src/main/README.md":
			_, _ = w.Write([]byte("hello bitbucket"))
		case "/repositories/ws/demo/diffstat/def..abc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{"status": "modified", "new": map[string]string{"path": "main.go"}},
				},
			})
		case "/repositories/ws/demo/diff/def..abc":
			_, _ = w.Write([]byte("diff --git a/main.go b/main.go\n@@ -1 +1 @@\n-old\n+new\n"))
		case "/repositories/ws/demo/src/abc/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]string{
					{"path": "main.go", "type": "commit_file"},
					{"path": "pkg", "type": "commit_directory"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("bbuser", "bbpass", "https://bitbucket.org", srv.URL)
	if c.ProviderKind() != domain.GitProviderBitbucket {
		t.Fatalf("ProviderKind = %q", c.ProviderKind())
	}
	if got := c.CommitURL("ws/demo", "abc"); got != "https://bitbucket.org/ws/demo/commits/abc" {
		t.Fatalf("CommitURL = %q", got)
	}
	summary, err := c.TestConnection(t.Context())
	if err != nil || !strings.Contains(summary, "bbuser") {
		t.Fatalf("TestConnection = %q, %v", summary, err)
	}
	repos, err := c.ListRepositories(t.Context())
	if err != nil || len(repos) != 1 || repos[0].CloneURL != "https://bitbucket.org/ws/demo.git" {
		t.Fatalf("ListRepositories = %+v, %v", repos, err)
	}
	if sha, err := c.ResolveRef(t.Context(), "ws/demo", "main"); err != nil || sha != "abc123" {
		t.Fatalf("ResolveRef = %q, %v", sha, err)
	}
	if sha, ok, err := c.BranchHead(t.Context(), "ws/demo", "feat"); err != nil || !ok || sha != "def456" {
		t.Fatalf("BranchHead = %q, %v, %v", sha, ok, err)
	}
	if data, ok, err := c.FileAt(t.Context(), "ws/demo", "README.md", "main"); err != nil || !ok || string(data) != "hello bitbucket" {
		t.Fatalf("FileAt = %q, %v, %v", data, ok, err)
	}
	files, complete, err := c.Compare(t.Context(), "ws/demo", "abc", "def")
	if err != nil || !complete || len(files) != 1 || !strings.Contains(files[0].Patch, "+new") {
		t.Fatalf("Compare = %+v, %v, %v", files, complete, err)
	}
	paths, complete, err := c.ListFiles(t.Context(), "ws/demo", "abc")
	if err != nil || !complete || len(paths) != 1 || paths[0] != "main.go" {
		t.Fatalf("ListFiles = %+v, %v, %v", paths, complete, err)
	}
}

// D239: git over HTTPS authenticates as the user each credential kind needs,
// while REST keeps the configured username.
func TestAuthorizerGitUser(t *testing.T) {
	tests := []struct {
		name, username, wantGit, wantREST string
	}{
		{"access token", "", "x-token-auth", ""},
		{"API token with email", "me@example.com", "x-bitbucket-api-token-auth", "me@example.com"},
		{"app password", "bbuser", "bbuser", "bbuser"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewClient(tt.username, "secret", "", "")
			auth, err := c.Authorizer(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://bitbucket.org/ws/repo.git/info/refs", nil)
			auth(req)
			if u, p, _ := req.BasicAuth(); u != tt.wantGit || p != "secret" {
				t.Errorf("git auth = %q/%q, want %q/secret", u, p, tt.wantGit)
			}
			rest := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.bitbucket.org/2.0/user", nil)
			c.setAuth(rest)
			u, _, ok := rest.BasicAuth()
			if tt.wantREST == "" {
				if ok || rest.Header.Get("Authorization") != "Bearer secret" {
					t.Errorf("REST auth = %q, want Bearer", rest.Header.Get("Authorization"))
				}
			} else if u != tt.wantREST {
				t.Errorf("REST user = %q, want %q", u, tt.wantREST)
			}
		})
	}
}
