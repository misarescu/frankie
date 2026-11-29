package gitlab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
	if err != nil || len(issues) != 1 || issues[0].Repo != "mischu-group/mischu-project" || issues[0].Number != 1 {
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
