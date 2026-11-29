package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// flagsDo sends a request with a bearer token and returns the status and body.
func flagsDo(t *testing.T, method, url, token, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// D159: GET /api/projects/{project}/flags lists the project's flags with their
// state and the issue that named each; a viewer may read it.
func TestListFlags(t *testing.T) {
	st, srv, run, _ := testServer(t)
	ctx := t.Context()
	is, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/api/projects/gc/flags"

	var empty flagsJSON
	if code := getJSON(t, url, &empty); code != http.StatusOK || empty.Enabled || empty.Flags == nil || len(empty.Flags) != 0 {
		t.Fatalf("a project without flags = %d, %+v; want 200, flags off and an empty list", code, empty)
	}
	if err := st.SetProjectFlagsEnabled(ctx, is.ProjectID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertFlag(ctx, store.NewFlag{ProjectID: is.ProjectID, Key: "new-ui", IssueID: is.ID}); err != nil {
		t.Fatal(err)
	}

	var got flagsJSON
	if code := getJSON(t, url, &got); code != http.StatusOK || !got.Enabled || len(got.Flags) != 1 {
		t.Fatalf("GET flags = %d, %+v", code, got)
	}
	if f := got.Flags[0]; f.Key != "new-ui" || f.IssueKey != is.Key || f.IssueTitle != is.Title || f.State != string(domain.RolloutOff) || f.Percentage != 0 || f.AtFullSince != nil {
		t.Errorf("flag = %+v", f)
	}

	// D163: the flag shows its cleanup issue, the provider's reference first.
	f, err := st.GetFlag(ctx, is.ProjectID, "new-ui")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetFlagCleanupRef(ctx, f.ID, "https://github.com/acme/app/issues/9"); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Flags[0].CleanupIssueRef != "https://github.com/acme/app/issues/9" || got.Flags[0].CleanupIssueKey != "" {
		t.Errorf("a flag with an opened cleanup issue = %d, %+v", code, got.Flags[0])
	}
	synced := mustSyncedIssue(t, st, is.ProjectID)
	if _, err := st.SetFlagCleanupIssue(ctx, f.ID, synced.ID); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Flags[0].CleanupIssueKey != synced.Key {
		t.Errorf("a flag with a synced cleanup issue = %d, %+v; want key %q", code, got.Flags[0], synced.Key)
	}

	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.RoleViewer)
	if code, _ := flagsDo(t, http.MethodGet, url, viewerTok, ""); code != http.StatusOK {
		t.Errorf("viewer GET flags = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET flags without a token = %d, want 401", code)
	}
	if code := getJSON(t, srv.URL+"/api/projects/nope/flags", nil); code != http.StatusNotFound {
		t.Errorf("GET flags of an unknown project = %d, want 404", code)
	}
}

// D154, D159: a member sets the cleanup days, a viewer cannot, a bad value is
// refused, and each change is recorded with the signed-in person.
func TestProjectSettings(t *testing.T) {
	st, srv, _, _ := testServer(t)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.RoleViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.RoleMember)
	url := srv.URL + "/api/projects/gc/settings"

	var got projectSettingsJSON
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 14 || got.FlagsEnabled || got.Changes == nil || len(got.Changes) != 0 {
		t.Fatalf("GET settings = %d, %+v; want the default 14 days and no changes", code, got)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, viewerTok, ""); code != http.StatusOK {
		t.Errorf("viewer GET settings = %d, want 200", code)
	}

	if code, _ := flagsDo(t, http.MethodPut, url, viewerTok, `{"flagCleanupDays":30}`); code != http.StatusForbidden {
		t.Errorf("viewer PUT settings = %d, want 403", code)
	}
	for name, body := range map[string]string{
		"negative":     `{"flagCleanupDays":-1}`,
		"too large":    `{"flagCleanupDays":366}`,
		"missing":      `{}`,
		"not a number": `{"flagCleanupDays":"soon"}`,
	} {
		if code, _ := flagsDo(t, http.MethodPut, url, memberTok, body); code != http.StatusBadRequest {
			t.Errorf("PUT settings %s = %d, want 400", name, code)
		}
	}
	if code, _ := flagsDo(t, http.MethodPut, srv.URL+"/api/projects/nope/settings", memberTok, `{"flagCleanupDays":30}`); code != http.StatusNotFound {
		t.Errorf("PUT settings of an unknown project = %d, want 404", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 14 || len(got.Changes) != 0 {
		t.Fatalf("settings after refused writes = %+v", got)
	}

	code, body := flagsDo(t, http.MethodPut, url, memberTok, `{"flagCleanupDays":30}`)
	if code != http.StatusOK {
		t.Fatalf("member PUT settings = %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil || got.FlagCleanupDays != 30 || len(got.Changes) != 1 {
		t.Fatalf("PUT reply = %+v, %v", got, err)
	}
	if c := got.Changes[0]; c.Setting != "flag_cleanup_days" || c.From != "14" || c.To != "30" || c.By != "member1" || c.At.IsZero() {
		t.Errorf("change = %+v, want 14 to 30 by the signed-in person", c)
	}

	// An administrator's change is theirs; the same value again changes nothing.
	if code, _ := flagsDo(t, http.MethodPut, url, testToken, `{"flagCleanupDays":0}`); code != http.StatusOK {
		t.Fatalf("admin PUT settings = %d", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, url, testToken, `{"flagCleanupDays":0}`); code != http.StatusOK {
		t.Fatalf("repeated PUT settings = %d", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 0 || len(got.Changes) != 2 {
		t.Fatalf("settings = %d, %+v; want 0 days and two changes", code, got)
	}
	if c := got.Changes[0]; c.From != "30" || c.To != "0" || c.By != testActorName {
		t.Errorf("newest change = %+v, want 30 to 0 by %s", c, testActorName)
	}
}

// mustSyncedIssue creates the issue intake would sync from a cleanup issue.
func mustSyncedIssue(t *testing.T, st *store.Store, projectID uuid.UUID) domain.Issue {
	t.Helper()
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: projectID, Type: domain.IssueTask, Title: "Remove flag new-ui",
		Status: domain.IssueDraft, CreatedBy: "test", Labels: []string{domain.LabelFlagCleanup}})
	if err != nil {
		t.Fatal(err)
	}
	return is
}
