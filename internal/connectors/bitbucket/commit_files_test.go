package bitbucket

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// D169: a change of several files is one commit on a new branch.
func TestCommitFiles(t *testing.T) {
	var form map[string][]string
	files := map[string]string{}
	created := false
	existing := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/commit/main":
			_ = json.NewEncoder(w).Encode(map[string]string{"hash": "basesha"})
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/refs/branches/agent/app-1/config":
			if !created && existing == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"target": map[string]string{"hash": "newcommit"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repositories/ws/app/src":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			form = r.MultipartForm.Value
			for name, fhs := range r.MultipartForm.File {
				f, _ := fhs[0].Open()
				b := make([]byte, 64)
				n, _ := f.Read(b)
				files[name] = string(b[:n])
			}
			created = true
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	changes := []domain.FileChange{
		{Path: ".factory/roles/coder.yaml", Content: []byte("name: coder\n")},
		{Path: ".factory/workflows/old.yaml", Delete: true},
	}

	sha, err := c.CommitFiles(t.Context(), "ws/app", "agent/app-1/config", "main", changes, "Change roles")
	if err != nil || sha != "newcommit" {
		t.Fatalf("CommitFiles = %q, %v", sha, err)
	}
	if form["branch"][0] != "agent/app-1/config" || form["parents"][0] != "basesha" || form["message"][0] != "Change roles" {
		t.Errorf("form = %v", form)
	}
	if files[".factory/roles/coder.yaml"] != "name: coder\n" || form["files"][0] != ".factory/workflows/old.yaml" {
		t.Errorf("files = %v, removals = %v", files, form["files"])
	}

	existing = "x"
	if _, err := c.CommitFiles(t.Context(), "ws/app", "agent/app-1/config", "main", changes, "again"); !errors.Is(err, domain.ErrBranchExists) {
		t.Errorf("an existing branch: err = %v, want ErrBranchExists", err)
	}
}
