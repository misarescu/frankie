package gitlab

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestChangeRequestsAndCommitStatus(t *testing.T) {
	mrState := "opened"
	mrSHA := "head-1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/acme%2Fapp/merge_requests":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":     7,
				"web_url": "https://gitlab.com/acme/app/-/merge_requests/7",
				"sha":     mrSHA,
				"state":   mrState,
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/merge_requests/7":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":               7,
				"state":             mrState,
				"sha":               mrSHA,
				"squash_commit_sha": "merged-1",
			})
		case r.Method == http.MethodPut && r.URL.EscapedPath() == "/projects/acme%2Fapp/merge_requests/7/merge":
			var body struct {
				SHA string `json:"sha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.SHA != mrSHA {
				http.Error(w, "sha mismatch", http.StatusConflict)
				return
			}
			mrState = "merged"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":               7,
				"state":             "merged",
				"sha":               mrSHA,
				"squash_commit_sha": "merged-1",
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/pipelines":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 100, "status": "failed"}})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/pipelines/100/jobs":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 501, "name": "test", "status": "failed", "web_url": "https://gitlab.com/acme/app/-/jobs/501"},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/repository/commits/head-1/statuses":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/jobs/501/trace":
			_, _ = w.Write([]byte("line1\nline2\nFAIL: test\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("tok", "https://gitlab.com", srv.URL)
	cr, err := c.OpenPullRequest(t.Context(), "acme/app", "agent/1", "main", "Fix bug", "body")
	if err != nil || cr.Number != 7 || cr.Head != "head-1" {
		t.Fatalf("OpenPullRequest = %+v, %v", cr, err)
	}
	st, err := c.ChangeRequestStatus(t.Context(), "acme/app", 7)
	if err != nil || st != domain.ChangeRequestOpen {
		t.Fatalf("ChangeRequestStatus = %q, %v", st, err)
	}
	cs, err := c.CommitStatus(t.Context(), "acme/app", "head-1")
	if err != nil || cs.State != domain.CheckFailure || len(cs.Checks) != 1 {
		t.Fatalf("CommitStatus = %+v, %v", cs, err)
	}
	logText, err := c.CheckLog(t.Context(), "acme/app", cs.Checks[0], domain.CILogLimits{Lines: 2, Bytes: 1024})
	if err != nil || logText != "line2\nFAIL: test" {
		t.Fatalf("CheckLog = %q, %v", logText, err)
	}
	if _, err := c.MergeChangeRequest(t.Context(), "acme/app", 7, domain.MergeRequest{HeadSHA: "wrong", Method: domain.MergeSquash}); !errors.Is(err, domain.ErrHeadMoved) {
		t.Fatalf("MergeChangeRequest(wrong sha) = %v, want ErrHeadMoved", err)
	}
	msha, err := c.MergeChangeRequest(t.Context(), "acme/app", 7, domain.MergeRequest{HeadSHA: "head-1", Method: domain.MergeSquash})
	if err != nil || msha != "merged-1" {
		t.Fatalf("MergeChangeRequest = %q, %v", msha, err)
	}
}

func TestMergedSHA(t *testing.T) {
	tests := []struct {
		name string
		mr   mergeRequest
		want string
	}{
		{"merge commit method, squashed: the merge commit is on the target", mergeRequest{MergeCommitSHA: "merge", SquashSHA: "squash"}, "merge"},
		{"fast-forward, squashed: the squash commit is the target's head", mergeRequest{SquashSHA: "squash"}, "squash"},
		{"merge commit method, not squashed", mergeRequest{MergeCommitSHA: "merge"}, "merge"},
		{"fast-forward, not squashed: the caller falls back to the head", mergeRequest{SHA: "head"}, ""},
	}
	for _, tt := range tests {
		if got := tt.mr.mergedSHA(); got != tt.want {
			t.Errorf("%s: mergedSHA() = %q, want %q", tt.name, got, tt.want)
		}
	}
}
