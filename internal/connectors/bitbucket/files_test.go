package bitbucket

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestFilesReadWriteAndCommits(t *testing.T) {
	head := "c1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/cd/src/main/app.yaml":
			_, _ = w.Write([]byte("tag: v1\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/cd/commits/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{"hash": head, "message": "bump", "parents": []map[string]string{{"hash": "c0"}}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repositories/ws/cd/src":
			head = "c2"
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/cd/refs/branches/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"target": map[string]string{"hash": head}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("", "bearer-tok", "https://bitbucket.org", srv.URL)
	f, ok, err := c.ReadFile(t.Context(), "ws/cd", "app.yaml", "main")
	if err != nil || !ok || f.BlobSHA != "c1" {
		t.Fatalf("ReadFile = %+v, %v, %v", f, ok, err)
	}
	if _, err := c.WriteFile(t.Context(), "ws/cd", "app.yaml", "main", []byte("tag: v2\n"), "stale", "bump"); !errors.Is(err, domain.ErrFileChanged) {
		t.Fatalf("WriteFile(stale) = %v, want ErrFileChanged", err)
	}
	sha, err := c.WriteFile(t.Context(), "ws/cd", "app.yaml", "main", []byte("tag: v2\n"), "c1", "bump")
	if err != nil || sha != "c2" {
		t.Fatalf("WriteFile = %q, %v", sha, err)
	}
}
