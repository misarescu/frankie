package activities

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/gitproxy"
)

func TestRepoDirs(t *testing.T) {
	tests := []struct {
		name  string
		repos []string
		want  []string
	}{
		{"short names", []string{"misarescu/Goodreads-Clone", "misarescu/GoodreadsCloneMobile"}, []string{"Goodreads-Clone", "GoodreadsCloneMobile"}},
		{"a collision takes the owner too", []string{"acme/app", "misarescu/app"}, []string{"app", "misarescu-app"}},
		{"then a number", []string{"acme/app", "misarescu/app", "misarescu/app"}, []string{"app", "misarescu-app", "app-2"}},
		{"deps is the dependency warm-up's", []string{"acme/deps", "acme/web"}, []string{"acme-deps", "web"}},
		{"a hidden repository is not hidden", []string{"acme/.github", "acme/web"}, []string{"github", "web"}},
		{"a subgroup", []string{"group/sub/svc", "group/other/svc"}, []string{"svc", "other-svc"}},
		{"odd characters", []string{"acme/we ird"}, []string{"we-ird"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var repos []RepoRef
			for _, r := range tt.repos {
				repos = append(repos, RepoRef{FullName: r, BaseBranch: "main"})
			}
			got := RepoDirs(repos)
			if !slices.Equal(got, tt.want) {
				t.Errorf("RepoDirs = %v, want %v", got, tt.want)
			}
			if again := RepoDirs(repos); !slices.Equal(again, got) {
				t.Errorf("RepoDirs is not deterministic: %v then %v", got, again)
			}
		})
	}
}

// branchProvider is a git host with the given branch heads, as "repo:branch".
type branchProvider struct {
	connectors.Provider
	heads map[string]string
}

func (p branchProvider) BranchHead(_ context.Context, repo, branch string) (string, bool, error) {
	sha, ok := p.heads[repo+":"+branch]
	return sha, ok, nil
}

func multiRepoActivities(t *testing.T, heads map[string]string) *Activities {
	t.Helper()
	signer, err := gitproxy.NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	return &Activities{Signer: signer, GitHub: branchProvider{heads: heads},
		Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour, GitProxyURL: "http://cp:8081/",
			GatewayURL: "http://gw:4000", AuthorName: "frankie", AuthorEmail: "agent@frankie.invalid"}}
}

var twoRepos = []RepoRef{
	{FullName: "misarescu/Goodreads-Clone", BaseBranch: "main", Primary: true},
	{FullName: "misarescu/GoodreadsCloneMobile", BaseBranch: "develop"},
}

// M15: each repository of the issue is a workspace with a git proxy token of
// its own, scoped to that repository and the issue's branches (D21).
func TestSessionStartGivesEachRepositoryItsOwnWorkspaceAndToken(t *testing.T) {
	a := multiRepoActivities(t, map[string]string{"misarescu/GoodreadsCloneMobile:agent/gc-1/add-search": "abc"})
	in := testInput
	in.Repos = twoRepos
	run := testRun
	run.Step = &AgentStep{StepID: "implement", SystemPrompt: "You code."}
	set := a.sessionSettings(run)

	req, start, err := a.sessionStart(t.Context(), in, run, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", "vkey")
	if err != nil {
		t.Fatal(err)
	}
	if req.GetWorkspace() != nil || len(req.GetWorkspaces()) != 2 {
		t.Fatalf("workspace %v, workspaces %v", req.GetWorkspace(), req.GetWorkspaces())
	}
	if !start.Continuing || start.CloneRef != "main" {
		t.Errorf("start = %+v, want the primary's, continuing because the other repository has the branch", start)
	}
	want := []struct{ dir, url, base, compare string }{
		{"Goodreads-Clone", "http://cp:8081/git/misarescu/Goodreads-Clone.git", "main", "main"},
		{"GoodreadsCloneMobile", "http://cp:8081/git/misarescu/GoodreadsCloneMobile.git", "agent/gc-1/add-search", "develop"},
	}
	var tokens []string
	for i, w := range req.GetWorkspaces() {
		if w.GetDir() != want[i].dir || w.GetCloneUrl() != want[i].url || w.GetBaseRef() != want[i].base || w.GetCompareRef() != want[i].compare ||
			w.GetBranch() != "agent/gc-1/add-search" || w.GetCommitMessage() != "gc-1: Add search" || w.GetReadOnly() {
			t.Errorf("workspace %d = %v", i, w)
		}
		g, err := a.Signer.Verify(w.GetToken())
		if err != nil || g.Repo != in.Repos[i].FullName || g.IssueKey != "gc-1" || g.ReadOnly {
			t.Errorf("token %d grants %+v, %v; want %s for gc-1", i, g, err, in.Repos[i].FullName)
		}
		tokens = append(tokens, w.GetToken())
	}
	if tokens[0] == tokens[1] {
		t.Error("both repositories share one token")
	}
	p := req.GetSystemPrompt()
	for _, line := range []string{"You code.", "- Goodreads-Clone = misarescu/Goodreads-Clone (base main), the primary repository",
		"- GoodreadsCloneMobile = misarescu/GoodreadsCloneMobile (base develop)"} {
		if !strings.Contains(p, line) {
			t.Errorf("system prompt lacks %q:\n%s", line, p)
		}
	}
}

func TestSessionStartOfAReviewerIsReadOnlyInEveryRepository(t *testing.T) {
	a := multiRepoActivities(t, nil)
	in := testInput
	in.Repos = twoRepos
	run := testRun
	run.Step = &AgentStep{StepID: "review", Contract: "review-verdict", AllowedTools: []string{"read"}}
	req, _, err := a.sessionStart(t.Context(), in, run, a.sessionSettings(run), runnerv1.Harness_HARNESS_CLAUDE_CODE, "", "vkey")
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range req.GetWorkspaces() {
		g, err := a.Signer.Verify(w.GetToken())
		if !w.GetReadOnly() || err != nil || !g.ReadOnly {
			t.Errorf("workspace %d: read-only %v, grant %+v, %v", i, w.GetReadOnly(), g, err)
		}
	}
}

// An issue of no or one repository starts the session as it always did: one
// workspace, one token, the role's system prompt as it is.
func TestSessionStartOfASingleRepositoryIsUnchanged(t *testing.T) {
	a := multiRepoActivities(t, map[string]string{"misarescu/Goodreads-Clone:agent/gc-1/add-search": "abc"})
	run := testRun
	run.Step = &AgentStep{StepID: "implement", SystemPrompt: "You code."}
	set := a.sessionSettings(run)
	harness := runnerv1.Harness_HARNESS_CLAUDE_CODE

	// The token expires at a time of its own; everything else must match.
	withoutToken := func(r *runnerv1.StartRequest) *runnerv1.StartRequest {
		r = proto.Clone(r).(*runnerv1.StartRequest)
		r.GetWorkspace().Token = ""
		return r
	}
	wantStart := StartPoint{CloneRef: "agent/gc-1/add-search", FilesRef: "abc", Continuing: true}
	want := withoutToken(a.startRequest(testInput, run, set, harness, "", wantStart, "x", "vkey"))
	for name, repos := range map[string][]RepoRef{"none": nil, "one": {{FullName: testInput.Repo, BaseBranch: "main", Primary: true}}} {
		t.Run(name, func(t *testing.T) {
			in := testInput
			in.Repos = repos
			req, start, err := a.sessionStart(t.Context(), in, run, set, harness, "", "vkey")
			if err != nil {
				t.Fatal(err)
			}
			g, verr := a.Signer.Verify(req.GetWorkspace().GetToken())
			if start != wantStart || len(req.GetWorkspaces()) != 0 || verr != nil || g.Repo != testInput.Repo {
				t.Errorf("start %+v, workspaces %v, grant %+v, %v", start, req.GetWorkspaces(), g, verr)
			}
			if got := withoutToken(req); !proto.Equal(got, want) {
				t.Errorf("request = %v\nwant      %v", got, want)
			}
			if strings.Contains(req.GetSystemPrompt(), "Repositories:") {
				t.Error("a single repository's system prompt lists repositories")
			}
		})
	}
}

// Replay: a single-repository input and result serialize as before M15.
func TestMultiRepoFieldsAreAbsentFromSingleRepositoryJSON(t *testing.T) {
	for _, v := range []any{testInput, SessionResult{Status: "succeeded", Branch: "b", CommitSHA: "c", Pushed: true}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "Repos") {
			t.Errorf("%T serializes %s", v, b)
		}
	}
}

func TestRepoResultsFollowTheOrderOfTheRepositories(t *testing.T) {
	in := testInput
	in.Repos = twoRepos
	// The runner reports in its own order, by directory.
	reported := []repoOutcome{
		{Dir: "GoodreadsCloneMobile", Branch: "agent/gc-1/add-search", CommitSHA: "m1"},
		{Dir: "Goodreads-Clone", Branch: "agent/gc-1/add-search", CommitSHA: "c1", Pushed: true},
	}
	want := []RepoSessionResult{
		{Repo: "misarescu/Goodreads-Clone", Branch: "agent/gc-1/add-search", CommitSHA: "c1", Pushed: true},
		{Repo: "misarescu/GoodreadsCloneMobile", Branch: "agent/gc-1/add-search", CommitSHA: "m1"},
	}
	if got := repoResults(in, reported); !slices.Equal(got, want) {
		t.Errorf("repoResults = %+v, want %+v", got, want)
	}
	if repoResults(in, nil) != nil {
		t.Error("a session that reported no repositories has none")
	}
	if p := primaryRepo(in); p != 0 {
		t.Errorf("primary = %d", p)
	}
	in.Repos = []RepoRef{{FullName: "a/b"}, {FullName: testInput.Repo}}
	if p := primaryRepo(in); p != 1 {
		t.Errorf("without a Primary mark the issue's repository is primary, got %d", p)
	}
}

// D195: the source issue's number is the primary's, so a member repository's
// change request must not say "Closes #n" (it would close the member's own
// issue n); the primary's keeps it.
func TestForRepoKeepsTheSourceNumberOnlyInTheIssuesOwnRepository(t *testing.T) {
	in := IssueRunInput{IssueKey: "gc-1", Repo: "acme/app", BaseBranch: "main", SourceNumber: 7, Repos: []RepoRef{
		{FullName: "acme/app", BaseBranch: "main", Primary: true}, {FullName: "acme/mobile", BaseBranch: "develop"}}}
	if got := in.ForRepo(in.Repos[0]); got.SourceNumber != 7 || !strings.Contains(PRBody(got, SessionResult{}, ""), "Closes #7") {
		t.Errorf("the primary's input has source number %d, want 7", got.SourceNumber)
	}
	got := in.ForRepo(in.Repos[1])
	if got.SourceNumber != 0 || strings.Contains(PRBody(got, SessionResult{}, ""), "Closes") {
		t.Errorf("the member's input has source number %d, want none", got.SourceNumber)
	}
}
