package gitlab

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

func TestIssuesLifecycle(t *testing.T) {
	closed := false
	commented := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"iid":         12,
					"title":       "Add feature",
					"description": "details",
					"web_url":     "https://gitlab.com/grp/app/-/issues/12",
					"state":       "opened",
					"labels":      []string{"frankie"},
					"author":      map[string]string{"username": "alice"},
				},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues/12/links":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"iid":       11,
					"title":     "Blocker",
					"web_url":   "https://gitlab.com/grp/app/-/issues/11",
					"state":     "opened",
					"link_type": "is_blocked_by",
				},
				{
					"iid":       13,
					"title":     "Related only",
					"web_url":   "https://gitlab.com/grp/app/-/issues/13",
					"state":     "opened",
					"link_type": "relates_to",
				},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues/12":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":     12,
				"title":   "Add feature",
				"web_url": "https://gitlab.com/grp/app/-/issues/12",
				"state":   "opened",
			})
		case r.Method == http.MethodPut && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues/12":
			closed = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues/12/notes":
			commented = true
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/grp%2Fapp/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":     14,
				"title":   "Bug",
				"web_url": "https://gitlab.com/grp/app/-/issues/14",
				"state":   "opened",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("tok", "https://gitlab.com", srv.URL)
	issues, err := c.ListLabeledIssues(t.Context(), "grp/app", "frankie")
	if err != nil || len(issues) != 1 || issues[0].Number != 12 {
		t.Fatalf("ListLabeledIssues = %+v, %v", issues, err)
	}
	blockers, err := c.BlockedBy(t.Context(), "grp/app", 12)
	if err != nil || len(blockers) != 1 || blockers[0].Number != 11 {
		t.Fatalf("BlockedBy = %+v, %v", blockers, err)
	}
	if subs, err := c.SubIssues(t.Context(), "grp/app", 12); err != nil || len(subs) != 0 {
		t.Fatalf("SubIssues = %+v, %v", subs, err)
	}
	got, err := c.Get(t.Context(), "https://gitlab.com/grp/app/-/issues/12")
	if err != nil || got.Number != 12 {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if err := c.UpdateStatus(t.Context(), got.Ref, domain.IssueMerged); err != nil || !closed {
		t.Fatalf("UpdateStatus = %v, closed=%v", err, closed)
	}
	if err := c.Comment(t.Context(), got.Ref, "done"); err != nil || !commented {
		t.Fatalf("Comment = %v, commented=%v", err, commented)
	}
	created, err := c.CreateIssue(t.Context(), "grp/app", domain.NewExternalIssue{Title: "Bug", Body: "broken", Labels: []string{"bug"}})
	if err != nil || created.Number != 14 {
		t.Fatalf("CreateIssue = %+v, %v", created, err)
	}
}

// gitlab.com returns .../-/work_items/<N> as a new issue's web_url; the
// factory keeps it as the issue's ref and must still reach the issue.
func TestWorkItemRefs(t *testing.T) {
	var closed, commented bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/mischu-group%2Fmischu-project/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"iid": 1, "title": "Build the todo service", "state": "opened",
				"web_url": "https://gitlab.com/mischu-group/mischu-project/-/work_items/1",
			}})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/mischu-group%2Fmischu-project/issues/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid": 1, "state": "opened",
				"web_url": "https://gitlab.com/mischu-group/mischu-project/-/work_items/1",
			})
		case r.Method == http.MethodPut && r.URL.EscapedPath() == "/projects/mischu-group%2Fmischu-project/issues/1":
			closed = true
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/mischu-group%2Fmischu-project/issues/1/notes":
			commented = true
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("tok", "https://gitlab.com", srv.URL)
	issues, err := c.ListLabeledIssues(t.Context(), "mischu-group/mischu-project", "factory")
	if err != nil || len(issues) != 1 || issues[0].Scope != "mischu-group/mischu-project" || issues[0].Number != 1 {
		t.Fatalf("ListLabeledIssues = %+v, %v", issues, err)
	}
	ref := issues[0].Ref
	if got, err := c.Get(t.Context(), ref); err != nil || got.Number != 1 || !got.Open {
		t.Fatalf("Get(%s) = %+v, %v", ref, got, err)
	}
	if err := c.Comment(t.Context(), ref, "done"); err != nil || !commented {
		t.Fatalf("Comment = %v, commented=%v", err, commented)
	}
	if err := c.UpdateStatus(t.Context(), ref, domain.IssueMerged); err != nil || !closed {
		t.Fatalf("UpdateStatus = %v, closed=%v", err, closed)
	}
}

// D153, D157: the description is written when the issue is as the caller read
// it; a newer issue is returned in the error and left alone.
func TestUpdateIssueBody(t *testing.T) {
	updatedAt := "2026-11-29T10:00:00.000Z"
	var put map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/projects/grp%2Fapp/issues/12" {
			http.NotFound(w, r)
			return
		}
		doc := map[string]any{"iid": 12, "title": "t", "description": "old", "web_url": "https://gitlab.com/grp/app/-/issues/12", "state": "opened", "updated_at": updatedAt}
		if r.Method == http.MethodPut {
			put = map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&put)
			doc["description"], doc["updated_at"] = put["description"], "2026-11-29T10:05:00.000Z"
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()
	c := NewClient("tok", "https://gitlab.com", srv.URL)
	ref := "https://gitlab.com/grp/app/-/issues/12"

	got, err := c.UpdateIssueBody(t.Context(), ref, "new text", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	if err != nil || put["description"] != "new text" || len(put) != 1 {
		t.Fatalf("UpdateIssueBody = %+v, %v; PUT %v", got, err, put)
	}
	if got.Body != "new text" || !got.UpdatedAt.Equal(time.Date(2026, 11, 29, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("returned issue = %+v", got)
	}

	put = nil
	updatedAt = "2026-11-29T10:03:00.000Z" // someone edited it on GitLab
	_, err = c.UpdateIssueBody(t.Context(), ref, "mine", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	var changed *domain.IssueChangedError
	if !errors.Is(err, domain.ErrIssueChanged) || !errors.As(err, &changed) || changed.Newer.Body != "old" || put != nil {
		t.Fatalf("err = %v, PUT %v; want ErrIssueChanged carrying the newer issue and no write", err, put)
	}
}

// D174: a type is written as a label; a parent or blockers are refused before
// anything is created, because intake cannot read them back from GitLab.
func TestCreateIssueTypeAndRelations(t *testing.T) {
	var posts []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/projects/grp%2Fapp/issues" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		posts = append(posts, body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 5, "title": "t", "state": "opened", "labels": []string{"factory", "story"},
			"web_url": "https://gitlab.com/grp/app/-/issues/5"})
	}))
	defer srv.Close()
	c := NewClient("tok", "https://gitlab.com", srv.URL)
	is, err := c.CreateIssue(t.Context(), "grp/app", domain.NewExternalIssue{Title: "t", Type: domain.IssueStory, Labels: []string{"factory"}})
	if err != nil || is.Number != 5 {
		t.Fatalf("CreateIssue = %+v, %v", is, err)
	}
	if posts[0]["labels"] != "factory,story" {
		t.Errorf("labels = %v, want the type label added", posts[0]["labels"])
	}
	if typ, ok := domain.SourceIssueType(is); !ok || typ != domain.IssueStory {
		t.Errorf("the written type reads back as %q, %v", typ, ok)
	}
	_, err = c.CreateIssue(t.Context(), "grp/app", domain.NewExternalIssue{Title: "t", Type: domain.IssueTask, ParentRef: "https://gitlab.com/grp/app/-/issues/1"})
	if !errors.Is(err, domain.ErrIssueRelationUnsupported) || len(posts) != 1 {
		t.Errorf("a parent: err = %v, posts = %d; want ErrIssueRelationUnsupported and nothing created", err, len(posts))
	}
	_, err = c.CreateIssue(t.Context(), "grp/app", domain.NewExternalIssue{Title: "t", BlockedBy: []string{"https://gitlab.com/grp/app/-/issues/1"}})
	if !errors.Is(err, domain.ErrIssueRelationUnsupported) || len(posts) != 1 {
		t.Errorf("a blocker: err = %v, posts = %d", err, len(posts))
	}
}
