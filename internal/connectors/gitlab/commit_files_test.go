package gitlab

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
	var body map[string]any
	exists := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/g%2Fapp/repository/files/.factory%2Froles%2Fcoder.yaml/raw":
			_, _ = w.Write([]byte("name: coder\n"))
		case r.Method == http.MethodGet:
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/g%2Fapp/repository/commits":
			body = nil
			_ = json.NewDecoder(r.Body).Decode(&body)
			if exists {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"A branch called 'agent/app-1/config' already exists."}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"newcommit"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient("tok", srv.URL, srv.URL)
	files := []domain.FileChange{
		{Path: ".factory/roles/coder.yaml", Content: []byte("name: coder\nversion: 4\n")},
		{Path: ".factory/roles/new.yaml", Content: []byte("name: new\n")},
		{Path: ".factory/workflows/old.yaml", Delete: true},
	}

	sha, err := c.CommitFiles(t.Context(), "g/app", "agent/app-1/config", "main", files, "Change roles")
	if err != nil || sha != "newcommit" {
		t.Fatalf("CommitFiles = %q, %v", sha, err)
	}
	if body["branch"] != "agent/app-1/config" || body["start_branch"] != "main" || body["commit_message"] != "Change roles" {
		t.Errorf("body = %v", body)
	}
	actions := body["actions"].([]any)
	var got []string
	for _, a := range actions {
		m := a.(map[string]any)
		got = append(got, m["action"].(string)+" "+m["file_path"].(string))
	}
	want := []string{"update .factory/roles/coder.yaml", "create .factory/roles/new.yaml", "delete .factory/workflows/old.yaml"}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("actions = %v, want %v", got, want)
		}
	}

	// A commit as the base is passed as start_sha.
	sha40 := "0123456789abcdef0123456789abcdef01234567"
	if _, err := c.CommitFiles(t.Context(), "g/app", "agent/app-1/config", sha40, files[2:], "Delete"); err != nil || body["start_sha"] != sha40 || body["start_branch"] != nil {
		t.Errorf("start from a commit: body %v, err %v", body, err)
	}

	exists = true
	if _, err := c.CommitFiles(t.Context(), "g/app", "agent/app-1/config", "main", files, "again"); !errors.Is(err, domain.ErrBranchExists) {
		t.Errorf("an existing branch: err = %v, want ErrBranchExists", err)
	}
}
