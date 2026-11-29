package bitbucket

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestChangeRequestsAndCommitStatus(t *testing.T) {
	state := "OPEN"
	headSHA := "1111111111111111111111111111111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repositories/ws/app/pullrequests":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     3,
				"state":  state,
				"links":  map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/pull-requests/3"}},
				"source": map[string]any{"commit": map[string]string{"hash": headSHA}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/pullrequests/3":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           3,
				"state":        state,
				"source":       map[string]any{"commit": map[string]string{"hash": headSHA}},
				"merge_commit": map[string]string{"hash": "merged-sha"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repositories/ws/app/pullrequests/3/merge":
			state = "MERGED"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           3,
				"state":        "MERGED",
				"source":       map[string]any{"commit": map[string]string{"hash": headSHA}},
				"merge_commit": map[string]string{"hash": "merged-sha"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/commit/"+headSHA+"/statuses":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]string{
					{"key": "ci", "name": "Bitbucket Pipelines", "state": "SUCCESSFUL"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	cr, err := c.OpenPullRequest(t.Context(), "ws/app", "agent/1", "main", "Fix", "body")
	if err != nil || cr.Number != 3 {
		t.Fatalf("OpenPullRequest = %+v, %v", cr, err)
	}
	cs, err := c.CommitStatus(t.Context(), "ws/app", headSHA)
	if err != nil || cs.State != domain.CheckSuccess {
		t.Fatalf("CommitStatus = %+v, %v", cs, err)
	}
	if _, err := c.MergeChangeRequest(t.Context(), "ws/app", 3, domain.MergeRequest{HeadSHA: headSHA, Method: domain.MergeRebase}); err == nil {
		t.Fatal("MergeChangeRequest(rebase) = nil, want error")
	}
	if _, err := c.MergeChangeRequest(t.Context(), "ws/app", 3, domain.MergeRequest{HeadSHA: "2222222222222222222222222222222222222222", Method: domain.MergeSquash}); !errors.Is(err, domain.ErrHeadMoved) {
		t.Fatalf("MergeChangeRequest(moved) = %v, want ErrHeadMoved", err)
	}
	msha, err := c.MergeChangeRequest(t.Context(), "ws/app", 3, domain.MergeRequest{HeadSHA: headSHA, Method: domain.MergeSquash})
	if err != nil || msha != "merged-sha" {
		t.Fatalf("MergeChangeRequest = %q, %v", msha, err)
	}
}

// M12 (D158): Bitbucket is deferred, so listing open change requests and
// setting a commit status say so instead of doing something else.
func TestPreviewChecksUnsupported(t *testing.T) {
	c := NewClient("", "tok", "https://bitbucket.org", "http://unused")
	if _, err := c.ListOpenChangeRequests(t.Context(), "ws/app"); !errors.Is(err, domain.ErrProviderUnsupported) {
		t.Errorf("ListOpenChangeRequests = %v, want ErrProviderUnsupported", err)
	}
	if err := c.SetCommitStatus(t.Context(), "ws/app", "abc", "ctx", domain.CheckPending, "d", ""); !errors.Is(err, domain.ErrProviderUnsupported) {
		t.Errorf("SetCommitStatus = %v, want ErrProviderUnsupported", err)
	}
}
