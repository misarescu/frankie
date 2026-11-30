package github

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
	var tree, commit, ref map[string]any
	exists := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/app/commits/main":
			_, _ = w.Write([]byte("basesha"))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/app/git/commits/basesha":
			_, _ = w.Write([]byte(`{"tree":{"sha":"basetree"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/app/git/trees":
			_ = json.NewDecoder(r.Body).Decode(&tree)
			_, _ = w.Write([]byte(`{"sha":"newtree"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/app/git/commits":
			_ = json.NewDecoder(r.Body).Decode(&commit)
			_, _ = w.Write([]byte(`{"sha":"newcommit"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/app/git/refs":
			_ = json.NewDecoder(r.Body).Decode(&ref)
			if exists {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Reference already exists"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient("pat", srv.URL)
	files := []domain.FileChange{
		{Path: ".factory/roles/coder.yaml", Content: []byte("name: coder\n")},
		{Path: ".factory/workflows/old.yaml", Delete: true},
	}

	sha, err := c.CommitFiles(t.Context(), "o/app", "agent/app-1/config", "main", files, "Change roles")
	if err != nil || sha != "newcommit" {
		t.Fatalf("CommitFiles = %q, %v", sha, err)
	}
	if tree["base_tree"] != "basetree" {
		t.Errorf("tree = %v", tree)
	}
	entries := tree["tree"].([]any)
	first, second := entries[0].(map[string]any), entries[1].(map[string]any)
	if first["path"] != ".factory/roles/coder.yaml" || first["content"] != "name: coder\n" || first["mode"] != "100644" {
		t.Errorf("written file = %v", first)
	}
	if _, has := second["sha"]; !has || second["sha"] != nil || second["path"] != ".factory/workflows/old.yaml" {
		t.Errorf("deleted file must carry a null sha: %v", second)
	}
	if commit["tree"] != "newtree" || commit["message"] != "Change roles" || commit["parents"].([]any)[0] != "basesha" {
		t.Errorf("commit = %v", commit)
	}
	if ref["ref"] != "refs/heads/agent/app-1/config" || ref["sha"] != "newcommit" {
		t.Errorf("ref = %v", ref)
	}

	exists = true
	if _, err := c.CommitFiles(t.Context(), "o/app", "agent/app-1/config", "main", files, "again"); !errors.Is(err, domain.ErrBranchExists) {
		t.Errorf("an existing branch: err = %v, want ErrBranchExists", err)
	}
	if _, err := c.CommitFiles(t.Context(), "o/app", "b", "main", nil, "none"); err == nil {
		t.Error("a commit of no files must be refused")
	}
}
