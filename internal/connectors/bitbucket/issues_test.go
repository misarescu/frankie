package bitbucket

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
