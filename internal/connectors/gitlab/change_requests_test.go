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

// M12 (D158): the open merge requests of a project, those from another
// project marked as forks.
func TestListOpenChangeRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/projects/acme%2Fapp/merge_requests" || r.URL.Query().Get("state") != "opened" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`[
		  {"iid":5,"web_url":"https://gitlab.com/acme/app/-/merge_requests/5","title":"own","draft":true,"sha":"h5","source_branch":"feat","target_branch":"main","source_project_id":1,"target_project_id":1},
		  {"iid":4,"web_url":"https://gitlab.com/acme/app/-/merge_requests/4","title":"fork","sha":"h4","source_branch":"fix","target_branch":"main","source_project_id":2,"target_project_id":1}]`))
	}))
	defer srv.Close()
	got, err := NewClient("tok", "https://gitlab.com", srv.URL).ListOpenChangeRequests(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.OpenChangeRequest{
		{Number: 5, URL: "https://gitlab.com/acme/app/-/merge_requests/5", Title: "own", Branch: "feat", BaseBranch: "main", HeadSHA: "h5", Draft: true},
		{Number: 4, URL: "https://gitlab.com/acme/app/-/merge_requests/4", Title: "fork", Branch: "fix", BaseBranch: "main", HeadSHA: "h4", Fork: true},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// M12 (D158): a commit status is set with GitLab's states.
func TestSetCommitStatus(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/projects/acme%2Fapp/statuses/abc" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := NewClient("tok", "https://gitlab.com", srv.URL)
	for state, want := range map[domain.CheckState]string{domain.CheckPending: "running", domain.CheckSuccess: "success", domain.CheckFailure: "failed"} {
		if err := c.SetCommitStatus(t.Context(), "acme/app", "abc", domain.PreviewStatusContext, state, "checking", "https://frankie/runs/1"); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		if got["state"] != want || got["name"] != "frankie/preview" || got["target_url"] != "https://frankie/runs/1" || got["description"] != "checking" {
			t.Errorf("%s: sent %v", state, got)
		}
	}
	if err := c.SetCommitStatus(t.Context(), "acme/app", "abc", "ctx", domain.CheckNone, "d", ""); err == nil {
		t.Error("a status without a state was sent")
	}
}

// A 5xx on the merge is waited out, and the merge happens once.
func TestMergeChangeRequestRetriesServerErrors(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if puts++; puts <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"iid":7,"state":"merged","merge_commit_sha":"merged1","sha":"abc"}`))
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("tok", "", srv.URL))
	sha, err := c.MergeChangeRequest(t.Context(), "acme/app", 7, domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash})
	if err != nil || sha != "merged1" || puts != 3 {
		t.Fatalf("sha = %q, err = %v, puts = %d", sha, err, puts)
	}
}

// A 5xx that did merge: the repeated merge is refused, and the merge request,
// read again, is merged at that head, so that is success.
func TestMergeChangeRequestAfterServerErrorThatMerged(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodPut:
			_, _ = w.Write([]byte(`{"iid":7,"state":"merged","merge_commit_sha":"merged1","sha":"abc"}`))
		case puts == 0:
			puts++
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			puts++
			http.Error(w, `{"message":"405 Method Not Allowed"}`, http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("tok", "", srv.URL))
	sha, err := c.MergeChangeRequest(t.Context(), "acme/app", 7, domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash})
	if err != nil || sha != "merged1" || puts != 2 {
		t.Fatalf("sha = %q, err = %v, puts = %d", sha, err, puts)
	}
}

// Creating an MR is not repeated blindly after a 5xx: the MR the first call
// created is found, not duplicated.
func TestOpenPullRequestAfterServerErrorFindsTheCreatedOne(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusBadGateway) // it did create the MR
			return
		}
		_, _ = w.Write([]byte(`[{"iid":31,"web_url":"https://gitlab.com/acme/app/-/merge_requests/31","sha":"abc"}]`))
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("tok", "", srv.URL))
	mr, err := c.OpenPullRequest(t.Context(), "acme/app", "agent/x", "main", "t", "b")
	if err != nil || mr.Number != 31 || posts != 1 {
		t.Fatalf("mr = %+v, err = %v, posts = %d", mr, err, posts)
	}
}

// A 5xx that did not create the MR is followed by a second creation.
func TestOpenPullRequestAfterServerErrorCreatesAgain(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case posts == 0:
			posts++
			w.WriteHeader(http.StatusInternalServerError)
		default:
			posts++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"iid":9,"web_url":"u","sha":"abc"}`))
		}
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("tok", "", srv.URL))
	mr, err := c.OpenPullRequest(t.Context(), "acme/app", "agent/x", "main", "t", "b")
	if err != nil || mr.Number != 9 || posts != 2 {
		t.Fatalf("mr = %+v, err = %v, posts = %d", mr, err, posts)
	}
}
