package activities

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/store"
	trk "github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// issueTracker is a GitHub that lists issues labeled bug, the ones it opened
// among them, and records the issues opened and the comments made.
type issueTracker struct {
	mu       sync.Mutex
	open     []map[string]any // issues listed under the bug label
	created  []map[string]any
	comments []issueComment
}

type issueComment struct{ ref, body string }

func (it *issueTracker) client(t *testing.T) *github.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		it.mu.Lock()
		defer it.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+relRepo+"/issues" && r.URL.Query().Get("labels") == "bug":
			list := slices.Clone(it.open)
			for i, c := range it.created {
				n := 131 + i
				list = append(list, map[string]any{"number": n, "html_url": fmt.Sprintf("https://github.com/%s/issues/%d", relRepo, n), "body": c["body"], "state": "open"})
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+relRepo+"/issues":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			it.created = append(it.created, body)
			n := 130 + len(it.created)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","html_url":"https://github.com/%s/issues/%d","repository_url":"https://api.github.com/repos/%s"}`, n, relRepo, n, relRepo)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/"+relRepo+"/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			n := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"+relRepo+"/issues/"), "/comments")
			it.comments = append(it.comments, issueComment{ref: "https://github.com/" + relRepo + "/issues/" + n, body: body["body"]})
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClient("pat", srv.URL)
}

// useIssues makes the fake GitHub the git host and the issue tracker of the
// release's project.
func (f *releaseFixture) useIssues(t *testing.T, it *issueTracker) {
	t.Helper()
	c := it.client(t)
	f.a.GitHub = c
	f.a.Trackers = trackertest.Resolver{Tracker: trk.NewGitHost(c, relRepo)}
}

func (f *releaseFixture) report(t *testing.T, req ReleaseFailureReport) string {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.ReportReleaseFailure, req)
	if err != nil {
		t.Fatalf("ReportReleaseFailure: %v", err)
	}
	var ref string
	_ = v.Get(&ref)
	return ref
}

// M18, D224: a deployment that failed and was rolled back opens a bug issue
// that says so, with the driver's message and no failing tests table.
func TestReportReleaseFailureOfADeployment(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	plan := f.prepare(t)
	tracker := &issueTracker{}
	f.useIssues(t, tracker)
	f.a.IntakeLabel = "factory"
	req := ReleaseFailureReport{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, Stage: "staging", URL: "https://goodreads-stg.example.ts.net",
		RolledBack: true, Deployment: "staging: the Application is Degraded"}

	f.report(t, req)
	if len(tracker.created) != 1 {
		t.Fatalf("created %d issues", len(tracker.created))
	}
	got := tracker.created[0]
	if got["title"] != "Release ccccccc failed to deploy to staging" {
		t.Errorf("title = %q", got["title"])
	}
	if labels, _ := got["labels"].([]any); !slices.Equal(labels, []any{"factory", "bug"}) {
		t.Errorf("labels = %v", got["labels"])
	}
	body, _ := got["body"].(string)
	for _, want := range []string{
		"failed to deploy on **staging** and was rolled back",
		"the Application is Degraded",
		"the deployment failed, so every issue the release contains is a suspect",
		"- " + f.issue.Key + ": Add search",
		"Opened by Frankie when the release failed to deploy",
		releaseBugMarker(uuid.MustParse(plan.ReleaseID)),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"Failing tests", "failed verification"} {
		if strings.Contains(body, not) {
			t.Errorf("body has %q:\n%s", not, body)
		}
	}
}

// M7, FR-RL-2, FR-TA-3, D115: a failed verification opens one bug issue that
// links the release, the failing tests and the suspect issues.
func TestReportReleaseFailure(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	plan := f.prepare(t)
	tracker := &issueTracker{}
	f.useIssues(t, tracker)
	f.a.IntakeLabel = "factory"
	req := ReleaseFailureReport{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, Stage: "staging", URL: "https://goodreads-stg.example.ts.net",
		RolledBack: true, Verification: Verification{Summary: "1 of 12 tests failed", Failures: []TestFailure{
			{Test: "Books/search", IssueKeys: []string{f.issue.Key, "gc-12"}, Message: "expected 200 | got 500"}}}}

	ref := f.report(t, req)
	if ref != "https://github.com/"+relRepo+"/issues/131" {
		t.Errorf("ref = %q", ref)
	}
	if rel := f.release(t, plan.ReleaseID); rel.BugIssueRef != ref {
		t.Errorf("release bug issue = %q, want %q", rel.BugIssueRef, ref)
	}
	if len(tracker.created) != 1 {
		t.Fatalf("created %d issues", len(tracker.created))
	}
	got := tracker.created[0]
	if got["title"] != "Release ccccccc failed on staging: Books/search" {
		t.Errorf("title = %q", got["title"])
	}
	if labels, _ := got["labels"].([]any); !slices.Equal(labels, []any{"factory", "bug"}) {
		t.Errorf("labels = %v", got["labels"])
	}
	body, _ := got["body"].(string)
	for _, want := range []string{
		"failed verification on **staging** and was rolled back",
		"1 of 12 tests failed",
		"| Books/search | " + f.issue.Key + ", gc-12 | expected 200 \\| got 500 |",
		"the issues of this release the failing tests are tagged with",
		"- " + f.issue.Key + ": Add search",
		"also cover issues released earlier: gc-12",
		"https://github.com/" + relRepo + "/commit/" + relSHA,
		"Frankie release: `" + plan.ReleaseID + "`",
		"Stage: staging at https://goodreads-stg.example.ts.net",
		releaseBugMarker(uuid.MustParse(plan.ReleaseID)),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}

	// A retry opens nothing new.
	if again := f.report(t, req); again != ref || len(tracker.created) != 1 {
		t.Errorf("retry = %q with %d issues, want the first", again, len(tracker.created))
	}
}

// An issue opened before its reference was recorded is found by its marker.
func TestReportReleaseFailureFindsItsIssue(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	plan := f.prepare(t)
	ref := "https://github.com/" + relRepo + "/issues/140"
	tracker := &issueTracker{open: []map[string]any{
		{"number": 139, "html_url": "https://github.com/" + relRepo + "/issues/139", "body": "another bug", "state": "open"},
		{"number": 140, "html_url": ref, "body": "...\n" + releaseBugMarker(uuid.MustParse(plan.ReleaseID)) + "\n", "state": "open"},
	}}
	f.useIssues(t, tracker)
	got := f.report(t, ReleaseFailureReport{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, Stage: "staging"})
	if got != ref || len(tracker.created) != 0 {
		t.Errorf("ref = %q, created %d; want the marked issue and none created", got, len(tracker.created))
	}
	if rel := f.release(t, plan.ReleaseID); rel.BugIssueRef != ref {
		t.Errorf("release bug issue = %q", rel.BugIssueRef)
	}
}

// D267: a release that fails a stage as an open bug issue of an earlier
// release says (the same repository, stage and failing tests, or a failed
// deployment) comments on that issue and records it, instead of opening a
// duplicate; a failure that differs in any of those opens its own issue.
func TestReportReleaseFailureCommentsOnTheSameFailure(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	plan := f.prepare(t)
	tracker := &issueTracker{}
	f.useIssues(t, tracker)
	failing := func(tests ...string) Verification {
		v := Verification{Summary: fmt.Sprintf("%d tests failed", len(tests))}
		for _, name := range tests {
			v.Failures = append(v.Failures, TestFailure{Test: name, Message: "expected 200, got 500"})
		}
		return v
	}
	footer := "gc-106 Version footer flag is listed > gc-106 version-footer is a known flag, off by default"
	first := f.report(t, ReleaseFailureReport{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, Stage: "staging",
		RolledBack: true, Verification: failing(footer, "Books/search")})

	later := func(t *testing.T, sha string) string {
		t.Helper()
		rel, _, err := f.a.Store.CreateRelease(t.Context(), store.NewRelease{ProjectID: f.issue.ProjectID, Repo: relRepo, SHA: sha})
		if err != nil {
			t.Fatal(err)
		}
		return rel.ID.String()
	}

	// The same tests, in another order and one repeated, fail again.
	againID := later(t, strings.Repeat("d", 40))
	again := f.report(t, ReleaseFailureReport{ReleaseID: againID, Repo: relRepo, SHA: strings.Repeat("d", 40), Stage: "staging",
		Verification: failing("Books/search", footer, "Books/search")})
	if again != first || len(tracker.created) != 1 {
		t.Fatalf("again = %q with %d issues, want a comment on %q", again, len(tracker.created), first)
	}
	if rel := f.release(t, againID); rel.BugIssueRef != first {
		t.Errorf("release bug issue = %q, want %q", rel.BugIssueRef, first)
	}
	if len(tracker.comments) != 1 || tracker.comments[0].ref != first {
		t.Fatalf("comments = %+v, want one on %s", tracker.comments, first)
	}
	for _, want := range []string{
		"failed the same way again",
		"Release `ddddddd` of " + relRepo + " failed verification on **staging** and was not rolled back",
		"| Books/search |",
		"Frankie release: `" + againID + "`",
	} {
		if !strings.Contains(tracker.comments[0].body, want) {
			t.Errorf("comment lacks %q:\n%s", want, tracker.comments[0].body)
		}
	}
	if strings.Contains(tracker.comments[0].body, "<!--") {
		t.Errorf("comment carries a marker:\n%s", tracker.comments[0].body)
	}

	// A failure that differs opens its own issue.
	for i, req := range []ReleaseFailureReport{
		{Stage: "staging", Verification: failing(footer)},
		{Stage: "production", Verification: failing(footer, "Books/search")},
		{Stage: "staging", Deployment: "staging: the Application is Degraded"},
	} {
		sha := strings.Repeat(string(rune('e'+i)), 40)
		req.ReleaseID, req.Repo, req.SHA = later(t, sha), relRepo, sha
		if ref := f.report(t, req); ref == first {
			t.Errorf("%+v commented on %s, want its own issue", req, first)
		}
	}
	if len(tracker.created) != 4 || len(tracker.comments) != 1 {
		t.Errorf("created %d issues and %d comments, want 4 and 1", len(tracker.created), len(tracker.comments))
	}

	// A second failed deployment of the stage comments on the first one's issue.
	deployed := tracker.created[3]["body"]
	sha := strings.Repeat("9", 40)
	ref := f.report(t, ReleaseFailureReport{ReleaseID: later(t, sha), Repo: relRepo, SHA: sha, Stage: "staging", Deployment: "staging: timed out"})
	if len(tracker.created) != 4 || len(tracker.comments) != 2 || !strings.Contains(tracker.comments[1].body, "failed to deploy on **staging**") {
		t.Errorf("created %d issues, comments %+v; want a comment on the deployment's issue", len(tracker.created), tracker.comments)
	}
	if ref != "https://github.com/"+relRepo+"/issues/134" || deployed == nil {
		t.Errorf("ref = %q, want the deployment's issue 134", ref)
	}
}

// Without a failing test tagged with one of its issues, every issue is a suspect.
func TestSuspects(t *testing.T) {
	tests := []struct {
		name             string
		release          []string
		failures         []TestFailure
		suspect, earlier []string
	}{
		{"tagged", []string{"gc-1", "gc-2"}, []TestFailure{{IssueKeys: []string{"gc-2"}}, {IssueKeys: []string{"gc-2", "gc-9"}}}, []string{"gc-2"}, []string{"gc-9"}},
		{"untagged", []string{"gc-1", "gc-2"}, []TestFailure{{Test: "x"}}, []string{"gc-1", "gc-2"}, nil},
		{"only earlier issues", []string{"gc-1"}, []TestFailure{{IssueKeys: []string{"gc-9"}}}, []string{"gc-1"}, []string{"gc-9"}},
		{"no issues", nil, nil, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, e := suspects(tt.release, tt.failures)
			if !slices.Equal(s, tt.suspect) || !slices.Equal(e, tt.earlier) {
				t.Errorf("suspects = %v, %v; want %v, %v", s, e, tt.suspect, tt.earlier)
			}
		})
	}
}

func TestReleaseBugTitleAndCells(t *testing.T) {
	req := ReleaseFailureReport{SHA: relSHA, Stage: "staging"}
	if got := releaseBugTitle(req); got != "Release ccccccc failed verification on staging" {
		t.Errorf("title = %q", got)
	}
	req.Verification.Failures = []TestFailure{{Test: "A"}, {Test: "B"}, {Test: "C"}}
	if got := releaseBugTitle(req); got != "Release ccccccc failed on staging: A and 2 more" {
		t.Errorf("title = %q", got)
	}
	if got := cell("a |\n b"); got != `a \| b` {
		t.Errorf("cell = %q", got)
	}
	if got := []rune(cell(strings.Repeat("x", 400))); len(got) != 300 {
		t.Errorf("long cell has %d characters, want 300", len(got))
	}
}

// M7 (D129): the release agent's analysis becomes a section of the bug issue
// when it meets the contract.
func TestReleaseBugBodyAnalysis(t *testing.T) {
	req := ReleaseFailureReport{Repo: relRepo, SHA: relSHA, Stage: "staging",
		Analysis: `{"suspects":[{"issue":"gc-74","likelihood":"high","why":"review_count counts stars"}],"summary":"The ratings change broke the counts."}`}
	body := releaseBugBody(req, uuid.New(), nil, "https://github.com/"+relRepo+"/commit/"+relSHA)
	for _, want := range []string{"**Analysis by the release agent**\n\nThe ratings change broke the counts.", "- gc-74 (high): review_count counts stars"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	req.Analysis = "I think gc-74 did it."
	if body := releaseBugBody(req, uuid.New(), nil, "https://github.com/"+relRepo+"/commit/"+relSHA); strings.Contains(body, "Analysis by the release agent") {
		t.Errorf("an answer off the contract was published:\n%s", body)
	}
}
