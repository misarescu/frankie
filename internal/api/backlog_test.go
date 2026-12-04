package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// backlogDrafts adds drafts to the test server's project gc, with a source.
func backlogDrafts(t *testing.T, st *store.Store, run domain.Run, titles ...string) []domain.Issue {
	t.Helper()
	is, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]domain.Issue, len(titles))
	for i, title := range titles {
		d, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: is.ProjectID, Type: domain.IssueTask, Title: title, Spec: "text of " + title,
			SourceRef: "https://github.com/misarescu/Goodreads-Clone/issues/" + title, CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		out[i] = d
	}
	return out
}

func keysBody(issues ...domain.Issue) string {
	keys := make([]string, len(issues))
	for i, is := range issues {
		keys[i] = `"` + is.Key + `"`
	}
	return `{"keys":[` + strings.Join(keys, ",") + `]}`
}

// D227: Mark ready makes drafts ready with their spec approved by the person;
// an issue that is not a draft refuses the lot.
func TestMarkReady(t *testing.T) {
	st, srv, run, _ := testServer(t)
	d := backlogDrafts(t, st, run, "a", "b")
	running, _ := st.GetIssue(t.Context(), run.IssueID)

	if code := postDecode(t, srv.URL+"/api/issues/ready", keysBody(d[0], running), nil); code != http.StatusConflict {
		t.Errorf("with a running issue = %d, want 409", code)
	}
	var got backlogResponse
	if code := postDecode(t, srv.URL+"/api/issues/ready", keysBody(d...), &got); code != http.StatusOK {
		t.Fatalf("ready = %d", code)
	}
	if !slices.Equal(got.Changed, []string{d[0].Key, d[1].Key}) {
		t.Errorf("changed = %v", got.Changed)
	}
	if is, _ := st.GetIssue(t.Context(), d[0].ID); is.Status != domain.IssueReady || is.SpecApprovedBy != testActorName {
		t.Errorf("%s is %s approved by %q", is.Key, is.Status, is.SpecApprovedBy)
	}
}

// D227: Archive cancels drafts with the archive reason.
func TestArchiveDrafts(t *testing.T) {
	st, srv, run, _ := testServer(t)
	d := backlogDrafts(t, st, run, "a")
	var got backlogResponse
	if code := postDecode(t, srv.URL+"/api/issues/archive", keysBody(d...), &got); code != http.StatusOK {
		t.Fatalf("archive = %d", code)
	}
	if is, _ := st.GetIssue(t.Context(), d[0].ID); is.Status != domain.IssueCanceled || is.CloseReason != domain.ArchiveReason {
		t.Errorf("%s is %s: %q", is.Key, is.Status, is.CloseReason)
	}
	if code := postDecode(t, srv.URL+"/api/issues/archive", keysBody(d...), nil); code != http.StatusConflict {
		t.Errorf("archive of a canceled issue = %d, want 409", code)
	}
}

// D227: merging duplicates keeps the oldest, cancels the others and tells the
// kept issue at its source what was merged into it; a failed comment is a
// warning, not a failure.
func TestMergeDuplicates(t *testing.T) {
	fake := &fakeIssueText{}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Trackers = trackertest.Resolver{Tracker: fake} })
	d := backlogDrafts(t, st, run, "export", "export again", "csv")

	var got backlogResponse
	if code := postDecode(t, srv.URL+"/api/issues/merge-duplicates", keysBody(d[2], d[0], d[1]), &got); code != http.StatusOK {
		t.Fatalf("merge = %d", code)
	}
	if got.Kept != d[0].Key || !slices.Equal(got.Changed, []string{d[1].Key, d[2].Key}) || got.Warning != "" {
		t.Fatalf("reply = %+v", got)
	}
	if len(fake.comments) != 1 || !strings.Contains(fake.comments[0], d[1].Key) || !strings.Contains(fake.comments[0], "text of csv") {
		t.Errorf("comments = %q", fake.comments)
	}
	if is, _ := st.GetIssue(t.Context(), d[2].ID); is.Status != domain.IssueCanceled {
		t.Errorf("%s is %s", is.Key, is.Status)
	}

	more := backlogDrafts(t, st, run, "x", "y")
	fake.commentErr = errors.New("github is down")
	if code := postDecode(t, srv.URL+"/api/issues/merge-duplicates", keysBody(more...), &got); code != http.StatusOK || !strings.Contains(got.Warning, "failed") {
		t.Errorf("merge with a failing comment = %d, warning %q", code, got.Warning)
	}
	if code := postDecode(t, srv.URL+"/api/issues/merge-duplicates", keysBody(d[0]), nil); code != http.StatusConflict {
		t.Errorf("merge of one draft = %d, want 409", code)
	}
}
