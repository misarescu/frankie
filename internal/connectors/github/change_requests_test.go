package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// M6 (D85): a merge names the head the gates checked and the method; GitHub's
// refusals map to errors the merge queue can tell apart.
func TestMergeChangeRequest(t *testing.T) {
	req := domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash, Title: "gc-1: add shelves (#9)", Message: "Root cause: ..."}
	tests := []struct {
		name    string
		status  int
		body    string
		pr      string // GET pulls/9 answer after a refusal
		want    string
		wantErr error
	}{
		{"merged", http.StatusOK, `{"sha":"m1","merged":true}`, "", "m1", nil},
		{"head moved", http.StatusConflict, `{"message":"Head branch was modified"}`, "", "", domain.ErrHeadMoved},
		{"conflict", http.StatusMethodNotAllowed, `{"message":"Pull Request is not mergeable"}`,
			`{"state":"open","merged":false,"head":{"sha":"abc"}}`, "", domain.ErrNotMergeable},
		{"already merged at that head", http.StatusMethodNotAllowed, `{"message":"Pull Request is not mergeable"}`,
			`{"state":"closed","merged":true,"merge_commit_sha":"m0","head":{"sha":"abc"}}`, "m0", nil},
		{"merged at another head", http.StatusMethodNotAllowed, `{"message":"Pull Request is not mergeable"}`,
			`{"state":"closed","merged":true,"merge_commit_sha":"m0","head":{"sha":"zzz"}}`, "", domain.ErrNotMergeable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPut && r.URL.Path == "/repos/o/r/pulls/9/merge":
					_ = json.NewDecoder(r.Body).Decode(&got)
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.body)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/9" && tt.pr != "":
					_, _ = io.WriteString(w, tt.pr)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusTeapot)
				}
			}))
			defer srv.Close()
			sha, err := NewClient("pat", srv.URL).MergeChangeRequest(t.Context(), "o/r", 9, req)
			if sha != tt.want || (tt.wantErr == nil) != (err == nil) || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) {
				t.Fatalf("merge = %q, %v; want %q, %v", sha, err, tt.want, tt.wantErr)
			}
			if got["sha"] != "abc" || got["merge_method"] != "squash" || got["commit_title"] != req.Title || got["commit_message"] != req.Message {
				t.Errorf("request = %v", got)
			}
		})
	}
	if _, err := NewClient("pat", "http://unused").MergeChangeRequest(t.Context(), "o/r", 9, domain.MergeRequest{Method: domain.MergeSquash}); err == nil {
		t.Error("a merge without a head was sent")
	}
}

// Closing comments why, then closes; a closed one is not commented twice and
// a merged one is not closed.
func TestCloseChangeRequest(t *testing.T) {
	tests := []struct {
		name    string
		pr      string
		want    []string
		wantErr bool
	}{
		{"open", `{"state":"open"}`, []string{"GET /repos/o/r/pulls/9", "POST /repos/o/r/issues/9/comments", "PATCH /repos/o/r/pulls/9"}, false},
		{"already closed", `{"state":"closed"}`, []string{"GET /repos/o/r/pulls/9"}, false},
		{"merged", `{"state":"closed","merged":true}`, []string{"GET /repos/o/r/pulls/9"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			var comment, patch map[string]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, tt.pr)
				case http.MethodPost:
					_ = json.NewDecoder(r.Body).Decode(&comment)
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{}`)
				case http.MethodPatch:
					_ = json.NewDecoder(r.Body).Decode(&patch)
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer srv.Close()
			err := NewClient("pat", srv.URL).CloseChangeRequest(t.Context(), "o/r", 9, "Rejected by mi: wrong approach")
			if (err != nil) != tt.wantErr || strings.Join(calls, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("close = %v, calls %v; want %v", err, calls, tt.want)
			}
			if tt.name == "open" && (comment["body"] != "Rejected by mi: wrong approach" || patch["state"] != "closed") {
				t.Errorf("comment %v, patch %v", comment, patch)
			}
		})
	}
}

// M6 (D85): a commit's checks combine its check runs, over pages, and its
// commit statuses.
func TestCommitStatus(t *testing.T) {
	runs := func(n, from int, status, conclusion string) string {
		var rs []string
		for i := range n {
			rs = append(rs, fmt.Sprintf(`{"name":"job-%d","status":%q,"conclusion":%q,"html_url":"u","output":{"title":"t"}}`, from+i, status, conclusion))
		}
		return strings.Join(rs, ",")
	}
	tests := []struct {
		name     string
		pages    []string
		statuses string
		want     domain.CheckState
		checks   int
	}{
		{"no checks", []string{`{"total_count":0,"check_runs":[]}`}, `{"statuses":[]}`, domain.CheckNone, 0},
		{"all green over two pages", []string{
			`{"total_count":101,"check_runs":[` + runs(100, 0, "completed", "success") + `]}`,
			`{"total_count":101,"check_runs":[` + runs(1, 100, "completed", "skipped") + `]}`,
		}, `{"statuses":[{"context":"ci/legacy","state":"success"}]}`, domain.CheckSuccess, 102},
		{"a run in progress", []string{`{"total_count":2,"check_runs":[` + runs(1, 0, "completed", "success") + `,` + runs(1, 1, "in_progress", "") + `]}`},
			`{"statuses":[]}`, domain.CheckPending, 2},
		{"a cancelled run fails", []string{`{"total_count":1,"check_runs":[` + runs(1, 0, "completed", "cancelled") + `]}`},
			`{"statuses":[]}`, domain.CheckFailure, 1},
		{"a failed status fails", []string{`{"total_count":1,"check_runs":[` + runs(1, 0, "completed", "success") + `]}`},
			`{"statuses":[{"context":"ci/legacy","state":"error","description":"boom"}]}`, domain.CheckFailure, 2},
		{"only a pending status", []string{`{"total_count":0,"check_runs":[]}`},
			`{"statuses":[{"context":"ci/legacy","state":"pending"}]}`, domain.CheckPending, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/o/r/commits/abc/check-runs":
					var page int
					_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
					if page < 1 || page > len(tt.pages) {
						t.Errorf("unexpected page %d", page)
						_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
						return
					}
					_, _ = io.WriteString(w, tt.pages[page-1])
				case "/repos/o/r/commits/abc/status":
					_, _ = io.WriteString(w, tt.statuses)
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer srv.Close()
			got, err := NewClient("pat", srv.URL).CommitStatus(t.Context(), "o/r", "abc")
			if err != nil || got.State != tt.want || len(got.Checks) != tt.checks || got.SHA != "abc" {
				t.Fatalf("status = %s with %d checks, %v; want %s with %d", got.State, len(got.Checks), err, tt.want, tt.checks)
			}
		})
	}
}

// M6 (D86): a fine-grained token cannot read check runs; the commit's
// workflow runs stand in, the newest per workflow and event.
func TestCommitStatusFallsBackToWorkflowRuns(t *testing.T) {
	tests := []struct {
		name   string
		status int
		runs   string
		want   domain.CheckState
		checks int
	}{
		{"forbidden, latest attempt passed", http.StatusForbidden, `{"total_count":3,"workflow_runs":[
			{"name":"ci","workflow_id":1,"event":"push","status":"completed","conclusion":"success"},
			{"name":"ci","workflow_id":1,"event":"push","status":"completed","conclusion":"failure"},
			{"name":"images","workflow_id":2,"event":"push","status":"completed","conclusion":"skipped"}]}`, domain.CheckSuccess, 2},
		{"not found, one running", http.StatusNotFound, `{"total_count":2,"workflow_runs":[
			{"name":"ci","workflow_id":1,"event":"pull_request","status":"in_progress","conclusion":null},
			{"name":"ci","workflow_id":1,"event":"push","status":"completed","conclusion":"success"}]}`, domain.CheckPending, 2},
		{"no workflows", http.StatusForbidden, `{"total_count":0,"workflow_runs":[]}`, domain.CheckNone, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/o/r/commits/abc/check-runs":
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, `{"message":"Resource not accessible by personal access token"}`)
				case "/repos/o/r/actions/runs":
					if r.URL.Query().Get("head_sha") != "abc" {
						t.Errorf("runs for %q", r.URL.Query().Get("head_sha"))
					}
					_, _ = io.WriteString(w, tt.runs)
				case "/repos/o/r/commits/abc/status":
					_, _ = io.WriteString(w, `{"statuses":[]}`)
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer srv.Close()
			got, err := NewClient("pat", srv.URL).CommitStatus(t.Context(), "o/r", "abc")
			if err != nil || got.State != tt.want || len(got.Checks) != tt.checks {
				t.Fatalf("status = %s with %d checks, %v; want %s with %d", got.State, len(got.Checks), err, tt.want, tt.checks)
			}
		})
	}
}

// Another refusal is not hidden behind the fallback.
func TestCommitStatusReportsOtherErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := noRetries(NewClient("pat", srv.URL)).CommitStatus(t.Context(), "o/r", "abc"); err == nil {
		t.Fatal("a server error was not reported")
	}
}

func TestCheckRunState(t *testing.T) {
	for _, tt := range []struct {
		status, conclusion string
		want               domain.CheckState
	}{
		{"queued", "", domain.CheckPending},
		{"completed", "success", domain.CheckSuccess},
		{"completed", "neutral", domain.CheckSuccess},
		{"completed", "timed_out", domain.CheckFailure},
		{"completed", "action_required", domain.CheckFailure},
	} {
		if got := checkRunState(tt.status, tt.conclusion); got != tt.want {
			t.Errorf("%s/%s = %s, want %s", tt.status, tt.conclusion, got, tt.want)
		}
	}
}

// M7 (D120): each check keeps the ID its log is read by: a check run's, a
// workflow run's; a commit status has none.
func TestCommitStatusCheckIDs(t *testing.T) {
	for _, forbidden := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/commits/abc/check-runs":
				if forbidden {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = io.WriteString(w, `{"total_count":1,"check_runs":[{"id":42,"name":"test","status":"completed","conclusion":"failure"}]}`)
			case "/repos/o/r/actions/runs":
				_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":9,"name":"ci","workflow_id":1,"event":"push","status":"completed","conclusion":"failure"}]}`)
			case "/repos/o/r/commits/abc/status":
				_, _ = io.WriteString(w, `{"statuses":[{"context":"ci/legacy","state":"failure"}]}`)
			}
		}))
		got, err := NewClient("pat", srv.URL).CommitStatus(t.Context(), "o/r", "abc")
		srv.Close()
		want := "check-run/42"
		if forbidden {
			want = "workflow-run/9"
		}
		if err != nil || len(got.Checks) != 2 || got.Checks[0].ID != want || got.Checks[1].ID != "" {
			t.Errorf("forbidden=%v: checks = %+v, %v; want %s then none", forbidden, got.Checks, err, want)
		}
	}
}

// M12 (D158): the open pull requests of a repository, with the head and
// whether the source branch lives in a fork or a deleted one.
func TestListOpenChangeRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls" || r.URL.Query().Get("state") != "open" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, `[
		  {"number":9,"html_url":"https://github.com/o/r/pull/9","title":"own","draft":true,"head":{"ref":"feat","sha":"h9","repo":{"full_name":"O/R"}},"base":{"ref":"main"}},
		  {"number":8,"html_url":"https://github.com/o/r/pull/8","title":"fork","head":{"ref":"fix","sha":"h8","repo":{"full_name":"x/r"}},"base":{"ref":"main"}},
		  {"number":7,"html_url":"https://github.com/o/r/pull/7","title":"gone","head":{"ref":"old","sha":"h7","repo":null},"base":{"ref":"dev"}}]`)
	}))
	defer srv.Close()
	got, err := NewClient("pat", srv.URL).ListOpenChangeRequests(t.Context(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.OpenChangeRequest{
		{Number: 9, URL: "https://github.com/o/r/pull/9", Title: "own", Branch: "feat", BaseBranch: "main", HeadSHA: "h9", Draft: true},
		{Number: 8, URL: "https://github.com/o/r/pull/8", Title: "fork", Branch: "fix", BaseBranch: "main", HeadSHA: "h8", Fork: true},
		{Number: 7, URL: "https://github.com/o/r/pull/7", Title: "gone", Branch: "old", BaseBranch: "dev", HeadSHA: "h7", Fork: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// M12 (D158): a commit status is set with GitHub's states, a description
// GitHub keeps, and a link; a state it has none for is refused.
func TestSetCommitStatus(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/statuses/abc" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	c := NewClient("pat", srv.URL)
	long := strings.Repeat("x", 300)
	for state, want := range map[domain.CheckState]string{domain.CheckPending: "pending", domain.CheckSuccess: "success", domain.CheckFailure: "failure"} {
		if err := c.SetCommitStatus(t.Context(), "o/r", "abc", domain.PreviewStatusContext, state, long, "https://frankie/runs/1"); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		if got["state"] != want || got["context"] != "frankie/preview" || got["target_url"] != "https://frankie/runs/1" || len([]rune(got["description"])) != 140 {
			t.Errorf("%s: sent %v", state, got)
		}
	}
	if err := c.SetCommitStatus(t.Context(), "o/r", "abc", "ctx", domain.CheckNone, "d", ""); err == nil {
		t.Error("a status without a state was sent")
	}
	if err := c.SetCommitStatus(t.Context(), "o/r", "abc", "ctx", domain.CheckPending, "d", ""); err != nil || got["target_url"] != "" {
		t.Errorf("without a link: %v, sent %v", err, got)
	}
}

// A 5xx on the merge is waited out, and the merge happens once.
func TestMergeChangeRequestRetriesServerErrors(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if puts++; puts <= 2 {
			w.WriteHeader(http.StatusInternalServerError) // GitHub's empty-bodied 500
			return
		}
		_, _ = w.Write([]byte(`{"sha":"merged1","merged":true}`))
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("pat", srv.URL))
	sha, err := c.MergeChangeRequest(t.Context(), "o/r", 9, domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash})
	if err != nil || sha != "merged1" || puts != 3 || len(*waits) != 2 {
		t.Fatalf("sha = %q, err = %v, puts = %d, waits = %v", sha, err, puts, *waits)
	}
}

// A 5xx that did merge: the repeated merge is refused as not mergeable, and
// the pull request, read again, is merged at that head, so that is success.
func TestMergeChangeRequestAfterServerErrorThatMerged(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodPut:
			_, _ = w.Write([]byte(`{"merged":true,"state":"closed","merge_commit_sha":"merged1","head":{"sha":"abc"}}`))
		case puts == 0:
			puts++
			w.WriteHeader(http.StatusBadGateway)
		default:
			puts++
			http.Error(w, `{"message":"Pull Request is not mergeable"}`, http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("pat", srv.URL))
	sha, err := c.MergeChangeRequest(t.Context(), "o/r", 9, domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash})
	if err != nil || sha != "merged1" || puts != 2 {
		t.Fatalf("sha = %q, err = %v, puts = %d", sha, err, puts)
	}
}

// A merge that keeps failing with a 5xx returns the error once the window is spent.
func TestMergeChangeRequestGivesUpOnPersistentServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("pat", srv.URL))
	_, err := c.MergeChangeRequest(t.Context(), "o/r", 9, domain.MergeRequest{HeadSHA: "abc", Method: domain.MergeSquash})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
		t.Fatalf("err = %v", err)
	}
}
