package gitlab

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestFilesReadWriteAndCommits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fcd/repository/files/deploy%2Fapp.yaml":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"content":        base64.StdEncoding.EncodeToString([]byte("tag: v1\n")),
				"encoding":       "base64",
				"last_commit_id": "commit-1",
			})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/acme%2Fcd/repository/commits":
			var body struct {
				Actions []struct {
					LastCommitID string `json:"last_commit_id"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Actions) == 1 && body.Actions[0].LastCommitID == "stale" {
				http.Error(w, `{"message":"You are attempting to update a file that has changed since you started editing it."}`, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "commit-2"})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fcd/repository/commits":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "commit-2", "message": "bump", "parent_ids": []string{"commit-1"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("tok", "https://gitlab.com", srv.URL)
	f, ok, err := c.ReadFile(t.Context(), "acme/cd", "deploy/app.yaml", "main")
	if err != nil || !ok || string(f.Content) != "tag: v1\n" || f.BlobSHA != "commit-1" {
		t.Fatalf("ReadFile = %+v, %v, %v", f, ok, err)
	}
	if _, err := c.WriteFile(t.Context(), "acme/cd", "deploy/app.yaml", "main", []byte("tag: v2\n"), "stale", "bump"); !errors.Is(err, domain.ErrFileChanged) {
		t.Fatalf("WriteFile(stale) = %v, want ErrFileChanged", err)
	}
	sha, err := c.WriteFile(t.Context(), "acme/cd", "deploy/app.yaml", "main", []byte("tag: v2\n"), "commit-1", "bump")
	if err != nil || sha != "commit-2" {
		t.Fatalf("WriteFile = %q, %v", sha, err)
	}
	commits, err := c.FileCommits(t.Context(), "acme/cd", "deploy/app.yaml", "main", 5)
	if err != nil || len(commits) != 1 || commits[0].ParentSHA != "commit-1" {
		t.Fatalf("FileCommits = %+v, %v", commits, err)
	}
}
