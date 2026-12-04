package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeIssueText is a provider issue: UpdateIssueBody is conditional on its
// updated_at like the real connectors', and comments are recorded.
type fakeIssueText struct {
	trackertest.Base
	mu          sync.Mutex
	body        string
	updatedAt   time.Time
	comments    []string
	commentErr  error
	unsupported bool
}

// Capabilities and Kind say what the fake's provider can do: a git host that
// updates bodies, or Bitbucket when unsupported is set.
func (f *fakeIssueText) Capabilities() tracker.Capabilities {
	return tracker.Capabilities{BodyUpdate: !f.unsupported}
}

func (f *fakeIssueText) Kind() tracker.Kind {
	if f.unsupported {
		return tracker.KindBitbucket
	}
	return tracker.KindGitHub
}

func (f *fakeIssueText) UpdateIssueBody(_ context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unsupported {
		return domain.ExternalIssue{}, domain.ErrBodyUpdateUnsupported
	}
	if !f.updatedAt.Equal(ifUpdatedAt) {
		return domain.ExternalIssue{}, &domain.IssueChangedError{Newer: domain.ExternalIssue{Ref: ref, Body: f.body, UpdatedAt: f.updatedAt}}
	}
	f.body, f.updatedAt = body, f.updatedAt.Add(time.Minute)
	return domain.ExternalIssue{Ref: ref, Body: f.body, UpdatedAt: f.updatedAt}, nil
}

func (f *fakeIssueText) Comment(_ context.Context, _, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments = append(f.comments, body)
	return nil
}

// putSpec sends PUT /api/issues/{key}/spec as the holder of token.
func putSpec(t *testing.T, srvURL, key, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srvURL+"/api/issues/"+key+"/spec", strings.NewReader(body))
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
	return resp.StatusCode, string(b)
}

func specEditServer(t *testing.T) (*store.Store, *httptest.Server, domain.Run, *fakeIssueText) {
	t.Helper()
	fake := &fakeIssueText{body: "Original body", updatedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Trackers = trackertest.Resolver{Tracker: fake} })
	return st, srv, run, fake
}

// syncedDraft is a draft synced from a provider issue whose updated_at is at.
func syncedDraft(t *testing.T, st *store.Store, run domain.Run, at time.Time) domain.Issue {
	t.Helper()
	cur, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	ref := "https://github.com/o/r/issues/9"
	res, err := st.SyncIssues(t.Context(), cur.ProjectID, []store.SourceIssue{{Ref: ref, Type: domain.IssueTask, Title: "Synced",
		Spec: "Original body", CreatedBy: "github:mi", Status: domain.IssueDraft, UpdatedAt: at}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Issues[ref]
}

func detailOf(t *testing.T, srv *httptest.Server, key string) issueDetailJSON {
	t.Helper()
	var d issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+key, &d); code != http.StatusOK {
		t.Fatalf("GET %s = %d", key, code)
	}
	return d
}

func baseJSON(spec string, at time.Time) string {
	b, _ := json.Marshal(map[string]any{"spec": spec, "base_updated_at": at})
	return string(b)
}

// D153 (1): a draft's text is written to the provider issue with its updated_at
// as the precondition; intake then reads the same text back, so the poll cannot
// undo it. A save over a newer provider issue is refused with the newer text.
func TestEditSpecOfDraft(t *testing.T) {
	st, srv, run, fake := specEditServer(t)
	is := syncedDraft(t, st, run, fake.updatedAt)

	d := detailOf(t, srv, is.Key)
	if d.SpecEdit.Mode != "source" || d.SourceUpdatedAt == nil || !d.SourceUpdatedAt.Equal(fake.updatedAt) {
		t.Fatalf("detail: spec_edit %+v, source_updated_at %v", d.SpecEdit, d.SourceUpdatedAt)
	}

	code, body := putSpec(t, srv.URL, is.Key, testToken, baseJSON("Edited in Frankie", *d.SourceUpdatedAt))
	if code != http.StatusOK || !strings.Contains(body, `"kind":"source"`) {
		t.Fatalf("PUT = %d %s", code, body)
	}
	if fake.body != "Edited in Frankie" {
		t.Errorf("provider body = %q, want the edit written to the provider", fake.body)
	}
	d = detailOf(t, srv, is.Key)
	if d.Spec != "Edited in Frankie" || d.SourceUpdatedAt == nil || !d.SourceUpdatedAt.Equal(fake.updatedAt) {
		t.Errorf("after the edit: spec %q, source_updated_at %v, want the provider's new text and clock", d.Spec, d.SourceUpdatedAt)
	}
	if len(d.SpecEdits) != 1 || d.SpecEdits[0].By != testActorName || d.SpecEdits[0].Kind != "source" {
		t.Errorf("spec_edits = %+v, want one entry by the signed-in person", d.SpecEdits)
	}
	// Intake reads the provider's body back as the draft's text: nothing changes.
	cur, _ := st.GetIssue(t.Context(), is.ID)
	if _, err := st.SyncIssues(t.Context(), cur.ProjectID, []store.SourceIssue{{Ref: cur.SourceRef, Type: domain.IssueTask, Title: "Synced",
		Spec: fake.body, CreatedBy: "github:mi", Status: domain.IssueDraft, UpdatedAt: fake.updatedAt}}); err != nil {
		t.Fatal(err)
	}
	if after := detailOf(t, srv, is.Key); after.Spec != "Edited in Frankie" {
		t.Errorf("the next sync changed the spec to %q", after.Spec)
	}

	// Someone edited the issue on the provider after the page loaded.
	fake.body, fake.updatedAt = "Edited on the provider", fake.updatedAt.Add(time.Hour)
	code, body = putSpec(t, srv.URL, is.Key, testToken, baseJSON("My second edit", *d.SourceUpdatedAt))
	var conflict sourceChangedReply
	if err := json.Unmarshal([]byte(body), &conflict); err != nil || code != http.StatusConflict || conflict.Code != "source_changed" ||
		conflict.Newer.Spec != "Edited on the provider" || !conflict.Newer.UpdatedAt.Equal(fake.updatedAt) {
		t.Fatalf("PUT over a newer issue = %d %s, want 409 source_changed carrying the newer text", code, body)
	}
	if fake.body != "Edited on the provider" {
		t.Error("the provider's newer text was overwritten")
	}
	if code, _ := putSpec(t, srv.URL, is.Key, testToken, `{"spec":"no base"}`); code != http.StatusBadRequest {
		t.Errorf("PUT of a draft without base_updated_at = %d, want 400", code)
	}
}

// D153: Bitbucket has no body update; the tracker says so, the page locks the
// spec with the reason, and the API answers with it.
func TestEditSpecOfDraftOnUnsupportedSource(t *testing.T) {
	st, srv, run, fake := specEditServer(t)
	fake.unsupported = true
	is := syncedDraft(t, st, run, fake.updatedAt)
	code, body := putSpec(t, srv.URL, is.Key, testToken, baseJSON("x", fake.updatedAt))
	if code != http.StatusConflict || !strings.Contains(body, "Bitbucket") {
		t.Errorf("PUT = %d %q, want 409 saying Bitbucket cannot be edited", code, body)
	}
}

// D153 (2): while the refiner runs the spec is locked and says why; D153 (3):
// once its proposal waits, the proposal is edited and marked as edited.
func TestEditSpecWhileRefining(t *testing.T) {
	st, srv, run, _ := specEditServer(t)
	cur, _ := st.GetIssue(t.Context(), run.IssueID)
	locked := mustTask(t, st, cur.ProjectID, "locked")
	refine(t, st, locked, nil)
	if d := detailOf(t, srv, locked.Key); d.SpecEdit.Mode != "locked" || !strings.Contains(d.SpecEdit.Reason, "refiner") {
		t.Errorf("spec_edit while the refiner runs = %+v", d.SpecEdit)
	}
	if code, body := putSpec(t, srv.URL, locked.Key, testToken, `{"spec":"x"}`); code != http.StatusConflict || !strings.Contains(body, "refiner") {
		t.Errorf("PUT while the refiner runs = %d %q, want 409 saying why", code, body)
	}

	waiting := mustTask(t, st, cur.ProjectID, "waiting")
	refine(t, st, waiting, &domain.RefinedSpec{Spec: "Refined", AcceptanceCriteria: []string{"works"}, Summary: "assumed things"})
	if d := detailOf(t, srv, waiting.Key); d.SpecEdit.Mode != "proposal" {
		t.Fatalf("spec_edit with a proposal waiting = %+v", d.SpecEdit)
	}
	if code, body := putSpec(t, srv.URL, waiting.Key, testToken, `{"spec":"Refined, then corrected"}`); code != http.StatusOK || !strings.Contains(body, `"kind":"proposal"`) {
		t.Fatalf("PUT = %d %s", code, body)
	}
	d := detailOf(t, srv, waiting.Key)
	p := d.SpecProposal
	if p == nil || p.Spec != "Refined, then corrected" || p.EditedBy != testActorName || p.Summary != "assumed things" || d.Spec == p.Spec {
		t.Errorf("proposal = %+v, spec %q; want the proposal edited and marked, the issue's spec untouched", p, d.Spec)
	}
	if len(d.SpecEdits) != 1 || d.SpecEdits[0].Kind != "proposal" || d.SpecEdits[0].By != testActorName {
		t.Errorf("spec_edits = %+v", d.SpecEdits)
	}
	var specs []specJSON
	getJSON(t, srv.URL+"/api/specs", &specs) // the inbox, when the issue is requested, shows the mark
	if _, err := st.ApproveSpec(t.Context(), waiting.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	if got := detailOf(t, srv, waiting.Key); got.Spec != "Refined, then corrected" {
		t.Errorf("approved spec = %q, want the edited proposal", got.Spec)
	}
}

func mustTask(t *testing.T, st *store.Store, projectID uuid.UUID, title string) domain.Issue {
	t.Helper()
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: projectID, Type: domain.IssueTask, Title: title, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// D153 (4): a ready issue's copy changes, the provider issue gets a comment, and
// an active build run blocks the edit. A failed comment is reported, not fatal.
func TestEditSpecOfReadyIssue(t *testing.T) {
	st, srv, run, fake := specEditServer(t)
	is := syncedDraft(t, st, run, fake.updatedAt)
	if _, err := st.ApproveSpec(t.Context(), is.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	if d := detailOf(t, srv, is.Key); d.SpecEdit.Mode != "copy" {
		t.Fatalf("spec_edit of a ready issue = %+v", d.SpecEdit)
	}

	code, body := putSpec(t, srv.URL, is.Key, testToken, `{"spec":"Ready text, edited"}`)
	if code != http.StatusOK || !strings.Contains(body, `"kind":"copy"`) || strings.Contains(body, "warning") {
		t.Fatalf("PUT = %d %s", code, body)
	}
	if fake.body != "Original body" {
		t.Errorf("provider body = %q; a ready issue's body is left as it is", fake.body)
	}
	if len(fake.comments) != 1 || !strings.Contains(fake.comments[0], "Ready text, edited") || !strings.Contains(fake.comments[0], testActorName) {
		t.Errorf("comments = %q, want one naming the editor and carrying the new text", fake.comments)
	}
	d := detailOf(t, srv, is.Key)
	if d.Spec != "Ready text, edited" || len(d.SpecEdits) != 1 || d.SpecEdits[0].Kind != "copy" {
		t.Errorf("detail: spec %q, edits %+v", d.Spec, d.SpecEdits)
	}

	fake.commentErr = io.ErrUnexpectedEOF
	code, body = putSpec(t, srv.URL, is.Key, testToken, `{"spec":"Edited again"}`)
	if code != http.StatusOK || !strings.Contains(body, "commenting on the source issue failed") {
		t.Errorf("PUT with a failing comment = %d %s, want 200 with a warning", code, body)
	}
	if d := detailOf(t, srv, is.Key); d.Spec != "Edited again" || len(d.SpecEdits) != 2 || d.SpecEdits[1].Note == "" {
		t.Errorf("after a failed comment: spec %q, edits %+v, want the edit kept with a note", d.Spec, d.SpecEdits)
	}

	// The issue of the test server has an active build run.
	running := detailOf(t, srv, "gc-1")
	if running.SpecEdit.Mode != "locked" || !strings.Contains(running.SpecEdit.Reason, "run") {
		t.Errorf("spec_edit of an issue with an active run = %+v", running.SpecEdit)
	}
	if code, body := putSpec(t, srv.URL, "gc-1", testToken, `{"spec":"x"}`); code != http.StatusConflict || !strings.Contains(body, "run") {
		t.Errorf("PUT during an active run = %d %q, want 409", code, body)
	}
}

// D153, D146: a viewer cannot edit; bad input and unknown issues are refused.
func TestEditSpecAccessAndInput(t *testing.T) {
	st, srv, run, fake := specEditServer(t)
	is := syncedDraft(t, st, run, fake.updatedAt)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	if code, _ := putSpec(t, srv.URL, is.Key, viewerTok, baseJSON("x", fake.updatedAt)); code != http.StatusForbidden {
		t.Errorf("viewer PUT = %d, want 403", code)
	}
	if code, _ := putSpec(t, srv.URL, is.Key, "", baseJSON("x", fake.updatedAt)); code != http.StatusUnauthorized {
		t.Errorf("anonymous PUT = %d, want 401", code)
	}
	if fake.body != "Original body" {
		t.Error("a refused edit reached the provider")
	}
	if code, _ := putSpec(t, srv.URL, is.Key, memberTok, baseJSON("by a member", fake.updatedAt)); code != http.StatusOK {
		t.Errorf("member PUT = %d, want 200", code)
	}
	if d := detailOf(t, srv, is.Key); len(d.SpecEdits) != 1 || d.SpecEdits[0].By != "member1" {
		t.Errorf("spec_edits = %+v, want the member as the actor", d.SpecEdits)
	}
	for name, c := range map[string]struct {
		key, body string
		code      int
	}{
		"empty spec":    {is.Key, baseJSON("  ", fake.updatedAt), http.StatusBadRequest},
		"too long":      {is.Key, baseJSON(strings.Repeat("x", store.MaxSpecBytes+1), fake.updatedAt), http.StatusBadRequest},
		"not json":      {is.Key, `nope`, http.StatusBadRequest},
		"unknown issue": {"gc-999", `{"spec":"x"}`, http.StatusNotFound},
	} {
		if code, _ := putSpec(t, srv.URL, c.key, testToken, c.body); code != c.code {
			t.Errorf("%s: PUT = %d, want %d", name, code, c.code)
		}
	}
}
