package bitbucket

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

func TestIssuesLifecycle(t *testing.T) {
	updatedState := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{
						"id":      5,
						"title":   "Ship it",
						"state":   "open",
						"kind":    "task",
						"content": map[string]string{"raw": "Please build this #frankie"},
						"links":   map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/issues/5"}},
					},
					{
						"id":      6,
						"title":   "Ignore me",
						"state":   "open",
						"kind":    "task",
						"content": map[string]string{"raw": "not labeled"},
						"links":   map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/issues/6"}},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repositories/ws/app/issues/5":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			updatedState = body["state"]
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	issues, err := c.ListLabeledIssues(t.Context(), "ws/app", "frankie")
	if err != nil || len(issues) != 1 || issues[0].Number != 5 {
		t.Fatalf("ListLabeledIssues = %+v, %v", issues, err)
	}
	if err := c.UpdateStatus(t.Context(), issues[0].Ref, domain.IssueMerged); err != nil || updatedState != "resolved" {
		t.Fatalf("UpdateStatus = %v, state=%q", err, updatedState)
	}
}

func TestListLabeledIssuesIncludesOnHold(t *testing.T) {
	all := []map[string]any{
		{
			"id":      10,
			"title":   "Active issue",
			"state":   "open",
			"kind":    "task",
			"content": map[string]string{"raw": "Ready #frankie"},
			"links":   map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/issues/10"}},
		},
		{
			"id":      11,
			"title":   "Paused issue",
			"state":   "on hold",
			"kind":    "task",
			"content": map[string]string{"raw": "Waiting #frankie"},
			"links":   map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/issues/11"}},
		},
		{
			"id":      12,
			"title":   "Resolved issue",
			"state":   "resolved",
			"kind":    "task",
			"content": map[string]string{"raw": "Done #frankie"},
			"links":   map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/issues/12"}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repositories/ws/app/issues" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query().Get("q")
		var matched []map[string]any
		for _, issue := range all {
			state, _ := issue["state"].(string)
			if strings.Contains(q, `state="`+state+`"`) {
				matched = append(matched, issue)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"values": matched})
	}))
	defer srv.Close()

	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	issues, err := c.ListLabeledIssues(t.Context(), "ws/app", "frankie")
	if err != nil {
		t.Fatalf("ListLabeledIssues error: %v", err)
	}
	if len(issues) != 2 {
		t.Fatalf("ListLabeledIssues returned %d issues, want 2 (open + on hold): %+v", len(issues), issues)
	}
	var gotOnHold bool
	for _, iss := range issues {
		if iss.Number == 11 {
			gotOnHold = true
			if !iss.Open {
				t.Errorf("on-hold issue 11 has Open=false, want true")
			}
		}
	}
	if !gotOnHold {
		t.Fatalf("on-hold labeled issue 11 was dropped: %+v", issues)
	}
}

// D153: Bitbucket has no body update; the error says so, for the API to map.
func TestUpdateIssueBodyUnsupported(t *testing.T) {
	_, err := NewClient("u", "tok", "http://unused", "http://unused").UpdateIssueBody(t.Context(), "https://bitbucket.org/ws/app/issues/5", "x", time.Now())
	if !errors.Is(err, domain.ErrBodyUpdateUnsupported) {
		t.Fatalf("err = %v, want ErrBodyUpdateUnsupported", err)
	}
}

// D174: Bitbucket issues have no parent or blockers; asking for one creates nothing.
func TestCreateIssueRefusesRelations(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	_, err := c.CreateIssue(t.Context(), "ws/app", domain.NewExternalIssue{Title: "t", Type: domain.IssueTask, ParentRef: "https://bitbucket.org/ws/app/issues/1"})
	if !errors.Is(err, domain.ErrIssueRelationUnsupported) || called {
		t.Errorf("a parent: err = %v, host called = %v", err, called)
	}
}
