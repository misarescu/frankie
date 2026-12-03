package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

func TestListProjects(t *testing.T) {
	_, srv, _, _ := testServer(t)
	var got []projectJSON
	if code := getJSON(t, srv.URL+"/api/projects", &got); code != http.StatusOK {
		t.Fatalf("GET /api/projects = %d", code)
	}
	if len(got) != 1 || got[0].Name != "misarescu/Goodreads-Clone" || got[0].KeyPrefix != "gc" {
		t.Fatalf("projects = %+v", got)
	}
}

// D183: the project list carries the issue counts and override counts the
// Settings > Projects page shows.
func TestListProjectsOverview(t *testing.T) {
	st, srv, _, _ := testServer(t)
	gc := projectIDOf(t, st, "gc")
	for _, status := range []domain.IssueStatus{domain.IssueDraft, domain.IssueMerged, domain.IssueCanceled} {
		if _, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: gc, Type: domain.IssueTask, Title: "x", Status: status, CreatedBy: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	var got []projectJSON
	if code := getJSON(t, srv.URL+"/api/projects", &got); code != http.StatusOK {
		t.Fatalf("GET /api/projects = %d", code)
	}
	if p := got[0]; p.IssueCount < 3 || p.OpenIssues != p.IssueCount-2 || p.IssuesByStatus[domain.IssueMerged] != 1 || p.IssuesByStatus[domain.IssueCanceled] != 1 {
		t.Errorf("overview = %+v, want the counts by status with the drafts open", p)
	}
}

// D183: renaming, checking and deleting a project are for a deployment admin;
// the key prefix stays; a busy project answers 409 with what is in progress; a
// deleted project is gone and its repositories stay registered.
func TestProjectAdminAPI(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	body := func(v any) string { b, _ := json.Marshal(v); return string(b) }

	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := registerRepo(t, st, conn.ID, "acme/solo", "solo")

	for _, tok := range []string{memberTok, viewerTok} {
		for _, c := range []struct{ method, url, body string }{
			{http.MethodPatch, srv.URL + "/api/projects/solo", body(map[string]string{"name": "x"})},
			{http.MethodGet, srv.URL + "/api/projects/solo/deletion", ""},
			{http.MethodDelete, srv.URL + "/api/projects/solo", ""},
		} {
			if code, _ := flagsDo(t, c.method, c.url, tok, c.body); code != http.StatusForbidden {
				t.Errorf("%s %s as a non-admin = %d, want 403", c.method, c.url, code)
			}
		}
	}
	if code, _ := flagsDo(t, http.MethodDelete, srv.URL+"/api/projects/solo", "", ""); code != http.StatusUnauthorized {
		t.Errorf("DELETE without a token = %d, want 401", code)
	}

	// Rename: the name changes, the key prefix does not, bad names are refused.
	code, raw := flagsDo(t, http.MethodPatch, srv.URL+"/api/projects/solo", testToken, body(map[string]string{"name": "Solo project"}))
	var renamed projectNameJSON
	if err := json.Unmarshal(raw, &renamed); code != http.StatusOK || err != nil || renamed.Name != "Solo project" || renamed.KeyPrefix != "solo" {
		t.Fatalf("rename = %d %s, %v; want the new name and the same key prefix", code, raw, err)
	}
	if code, _ := flagsDo(t, http.MethodPatch, srv.URL+"/api/projects/solo", testToken, body(map[string]string{"name": "  "})); code != http.StatusBadRequest {
		t.Errorf("empty name = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodPatch, srv.URL+"/api/projects/gc", testToken, body(map[string]string{"name": "Solo project"})); code != http.StatusConflict {
		t.Errorf("a name another project has = %d, want 409", code)
	}
	if code, _ := flagsDo(t, http.MethodPatch, srv.URL+"/api/projects/nope", testToken, body(map[string]string{"name": "x"})); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}
	solo := projectIDOf(t, st, "solo")
	changes, err := st.ListProjectSettingChanges(ctx, solo)
	if err != nil || len(changes) != 1 || changes[0].Setting != store.SettingProjectName || changes[0].ChangedBy == "" {
		t.Errorf("changes = %+v, %v; want the rename with its author", changes, err)
	}

	// An issue still moving refuses the delete and the check says why.
	open, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: solo, Type: domain.IssueTask, Title: "x", Status: domain.IssueReady, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	code, raw = flagsDo(t, http.MethodGet, srv.URL+"/api/projects/solo/deletion", testToken, "")
	var check projectDeletionJSON
	if err := json.Unmarshal(raw, &check); code != http.StatusOK || err != nil || len(check.Blockers) != 1 || check.Issues != 1 || check.Repositories != 1 {
		t.Fatalf("check = %d %s, %v; want one blocker, 1 issue, 1 repository", code, raw, err)
	}
	if code, raw := flagsDo(t, http.MethodDelete, srv.URL+"/api/projects/solo", testToken, ""); code != http.StatusConflict || !strings.Contains(string(raw), "not merged, released, failed or canceled") {
		t.Errorf("delete of a busy project = %d %s, want 409 naming the issue", code, raw)
	}

	// Once the issue is canceled, the delete goes through.
	if _, err := st.TransitionIssue(ctx, open.ID, domain.IssueReady, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	if code, raw := flagsDo(t, http.MethodDelete, srv.URL+"/api/projects/solo", testToken, ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, raw)
	}
	if code, _ := flagsDo(t, http.MethodGet, srv.URL+"/api/projects/solo/deletion", testToken, ""); code != http.StatusNotFound {
		t.Errorf("check of a deleted project = %d, want 404", code)
	}
	var repos []repositoryJSON
	if code := getJSON(t, srv.URL+"/api/repositories", &repos); code != http.StatusOK || !slices.ContainsFunc(repos, func(r repositoryJSON) bool { return r.ID == repo && len(r.Projects) == 0 }) {
		t.Errorf("repositories after the delete = %d %+v; want %s registered with no project", code, repos, repo)
	}
}
