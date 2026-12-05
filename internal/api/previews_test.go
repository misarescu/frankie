package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const previewsTestConfig = `
stages:
  - name: preview
    driver: flux-preview
    url: http://previews.local/pr-{changeRequest}
    preview:
      ttl: 24h
`

func previewsTestPreview(t *testing.T, st *store.Store, p domain.Project, n int, ttl time.Duration) domain.Preview {
	t.Helper()
	pv, err := st.UpsertPreviewDesired(t.Context(), store.PreviewDesired{ProjectID: p.ID, Key: "wdg-" + string(rune('0'+n)), AnchorRepo: queueRepo, AnchorNumber: n,
		Desired: []domain.PreviewHead{{Repo: queueRepo, Number: n, SHA: "aaa", Role: domain.PreviewRoleEntry}},
		Entries: []domain.PreviewEntry{{Name: "app", Repo: queueRepo, Host: "wdg-" + string(rune('0'+n)) + ".xmischu.org", Upstream: "http://x"}}, TTL: ttl})
	if err != nil {
		t.Fatal(err)
	}
	return pv
}

// M20.1, D264: the previews page lists live previews with their public URL and
// change requests, queued ones with a position, and the latest removed.
func TestListPreviews(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{".factory/config.yaml": previewsTestConfig})
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	a := previewsTestPreview(t, st, p, 1, time.Hour)
	previewsTestPreview(t, st, p, 2, time.Hour)
	if _, err := st.TransitionPreview(t.Context(), a.ID, domain.PreviewQueued, domain.PreviewDeploying, store.PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueRunning, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(t.Context(), store.NewRun{IssueID: is.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue-wdg-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: queueRepo, Number: 1,
		ProviderRef: "https://github.com/" + queueRepo + "/pull/1", Branch: "agent/x", HeadSHA: "aaa"}); err != nil {
		t.Fatal(err)
	}

	code, body := flagsDo(t, http.MethodGet, url+"/api/projects/wdg/previews", viewer, "")
	if code != http.StatusOK {
		t.Fatalf("viewer GET previews = %d %s", code, body)
	}
	var got previewsJSON
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.TTLSeconds != 24*3600 || len(got.Previews) != 2 {
		t.Fatalf("previews = %+v; want 2 with the stage's 24h ttl", got)
	}
	first := got.Previews[0]
	if first.Key != "wdg-1" || first.Status != "deploying" || len(first.Entries) != 1 || first.Entries[0].URL != "https://wdg-1.xmischu.org" ||
		len(first.ChangeRequests) != 1 || first.ChangeRequests[0].URL != "https://github.com/"+queueRepo+"/pull/1" || first.QueuePosition != 0 {
		t.Errorf("first = %+v", first)
	}
	if second := got.Previews[1]; second.Status != "queued" || second.QueuePosition != 1 {
		t.Errorf("second = %+v; want queued at position 1", second)
	}

	if code, _ := flagsDo(t, http.MethodGet, url+"/api/projects/nope/previews", viewer, ""); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("unknown project = %d", code)
	}
}

// M20.1, D264: extending keeps a preview for the stage's ttl from now; a viewer
// may not, and a removed preview cannot be extended.
func TestExtendPreview(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{".factory/config.yaml": previewsTestConfig})
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	pv := previewsTestPreview(t, st, p, 1, time.Hour)
	u := url + "/api/projects/wdg/previews/" + pv.Key + "/extend"

	if code, _ := flagsDo(t, http.MethodPost, u, viewer, ""); code != http.StatusForbidden {
		t.Errorf("viewer extend = %d, want 403", code)
	}
	code, body := flagsDo(t, http.MethodPost, u, member, "")
	if code != http.StatusOK {
		t.Fatalf("extend = %d %s", code, body)
	}
	var got previewJSON
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(got.ExpiresAt); d < 23*time.Hour+55*time.Minute || d > 24*time.Hour+time.Minute {
		t.Errorf("expires in %s, want about 24h", d)
	}
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/previews/wdg-9/extend", member, ""); code != http.StatusNotFound {
		t.Errorf("unknown key = %d, want 404", code)
	}
	if _, err := st.TransitionPreview(t.Context(), pv.ID, domain.PreviewQueued, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedTTL}); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPost, u, member, ""); code != http.StatusConflict {
		t.Errorf("extend of a preview being removed = %d, want 409", code)
	}
}

// M20.1, D264: removing evicts: the preview moves to removing with the reason
// evicted; a second removal is 409.
func TestRemovePreview(t *testing.T) {
	st, url, p := verifyEnv(t, nil)
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	pv := previewsTestPreview(t, st, p, 1, time.Hour)
	u := url + "/api/projects/wdg/previews/" + pv.Key + "/remove"

	if code, _ := flagsDo(t, http.MethodPost, u, viewer, ""); code != http.StatusForbidden {
		t.Errorf("viewer remove = %d, want 403", code)
	}
	if code, body := flagsDo(t, http.MethodPost, u, member, ""); code != http.StatusOK {
		t.Fatalf("remove = %d %s", code, body)
	}
	got, err := st.GetPreview(t.Context(), pv.ID)
	if err != nil || got.Status != domain.PreviewRemoving || got.RemoveReason != domain.PreviewRemovedEvicted {
		t.Errorf("preview = %+v, %v; want removing, evicted", got, err)
	}
	if code, _ := flagsDo(t, http.MethodPost, u, member, ""); code != http.StatusConflict {
		t.Errorf("second remove = %d, want 409", code)
	}
}

// M20.1, D264: without a readable config an extension lasts 72 hours, and a
// preview of another project is not found under this one.
func TestExtendPreviewDefaultTTLAndProject(t *testing.T) {
	st, url, p := verifyEnv(t, nil)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	pv := previewsTestPreview(t, st, p, 1, time.Hour)
	code, body := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/previews/"+pv.Key+"/extend", member, "")
	var got previewJSON
	if code != http.StatusOK || json.Unmarshal(body, &got) != nil || time.Until(got.ExpiresAt) < 71*time.Hour {
		t.Fatalf("extend = %d %s; want about 72h", code, body)
	}
	other, err := st.CreateProject(t.Context(), "acme/other", "oth")
	if err != nil {
		t.Fatal(err)
	}
	_, admin := createUserWithToken(t, st, "root1", "root password 123", domain.PresetAdmin)
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/"+other.KeyPrefix+"/previews/"+pv.Key+"/remove", admin, ""); code != http.StatusNotFound {
		t.Errorf("another project's preview = %d, want 404", code)
	}
}

// M20.1, D264: the issue JSON lists the previews of its change requests.
func TestIssueDetailHasPreviews(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: "misarescu/Goodreads-Clone", Number: 5,
		ProviderRef: "https://github.com/misarescu/Goodreads-Clone/pull/5", Branch: "agent/gc-1/x", HeadSHA: "aaa"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPreviewDesired(t.Context(), store.PreviewDesired{ProjectID: is.ProjectID, Key: "gc-5", AnchorRepo: "misarescu/Goodreads-Clone", AnchorNumber: 5,
		Desired: []domain.PreviewHead{{Repo: "misarescu/Goodreads-Clone", Number: 5, SHA: "aaa", Role: domain.PreviewRoleEntry}},
		Entries: []domain.PreviewEntry{{Name: "app", Repo: "misarescu/Goodreads-Clone", Host: "gc-5.xmischu.org", Upstream: "http://x"}}, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	var got issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is.Key, &got); code != http.StatusOK {
		t.Fatalf("GET issue = %d", code)
	}
	if len(got.Previews) != 1 || got.Previews[0].Key != "gc-5" || got.Previews[0].Entries[0].URL != "https://gc-5.xmischu.org" {
		t.Errorf("previews = %+v", got.Previews)
	}
}
