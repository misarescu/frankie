package activities

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

// repoProvider is a git host with branch heads ("repo:branch") and comparisons
// ("repo:base...head").
type repoProvider struct {
	connectors.Provider
	heads    map[string]string
	compares map[string][]domain.ChangedFile
}

func (p repoProvider) BranchHead(_ context.Context, repo, branch string) (string, bool, error) {
	sha, ok := p.heads[repo+":"+branch]
	return sha, ok, nil
}

func (p repoProvider) Compare(_ context.Context, repo, base, head string) ([]domain.ChangedFile, bool, error) {
	return p.compares[repo+":"+base+"..."+head], true, nil
}

// M15 (D82, D175): a retried run takes over each repository's earlier work. A
// member that ends on a commit this run did not push, which changes files over
// its base branch, counts as pushed; one that ends on this run's own head, or
// on its base, does not.
func TestCarriedReposTakesOverEachRepositoryOfARetriedRun(t *testing.T) {
	in := testInput
	in.Repos = twoRepos
	a := &Activities{GitHub: repoProvider{compares: map[string][]domain.ChangedFile{
		"misarescu/GoodreadsCloneMobile:develop...old1": {{Filename: "lib/main.dart", Status: "modified"}},
	}}}
	// The primary pushed in this session; only the member is judged here.
	repos := func(sha string) []RepoSessionResult {
		return []RepoSessionResult{{Repo: twoRepos[0].FullName, CommitSHA: "p1", Pushed: true}, {Repo: twoRepos[1].FullName, CommitSHA: sha}}
	}
	for _, tt := range []struct {
		name   string
		heads  []string
		sha    string
		pushed bool
	}{
		{"an earlier run's work is taken over", []string{"", ""}, "old1", true},
		{"this run's own earlier push is not new work", []string{"", "old1"}, "old1", false},
		{"the base branch changes nothing", []string{"", ""}, "base1", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := StartRunResult{Step: &AgentStep{Heads: tt.heads}}
			got := repos(tt.sha)
			if err := a.carriedRepos(t.Context(), in, run, uuid.New(), uuid.New(), got); err != nil {
				t.Fatal(err)
			}
			if got[1].Pushed != tt.pushed || !got[0].Pushed {
				t.Errorf("repositories = %+v, want the member pushed=%v", got, tt.pushed)
			}
		})
	}
}

// A reviewer cannot run git in each repository's directory, so its prompt
// carries the change in each repository that has the branch and a change.
func TestRepoDiffsListEachChangedRepository(t *testing.T) {
	in := testInput
	in.Repos = twoRepos
	a := &Activities{GitHub: repoProvider{
		heads: map[string]string{"misarescu/Goodreads-Clone:agent/gc-1/add-search": "p1", "misarescu/GoodreadsCloneMobile:agent/gc-1/add-search": "m1"},
		compares: map[string][]domain.ChangedFile{
			"misarescu/Goodreads-Clone:main...p1":         {{Filename: "api/search.go", Status: "added", Patch: "@@ -0,0 +1 @@\n+package api"}},
			"misarescu/GoodreadsCloneMobile:develop...m1": {{Filename: "lib/search.dart", Status: "added", Patch: "+class Search {}"}, {Filename: "logo.png", Status: "added"}},
		}}}
	diffs, err := a.repoDiffs(t.Context(), in, "agent/gc-1/add-search")
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 2 || diffs[0].Dir != "Goodreads-Clone" || diffs[1].Dir != "GoodreadsCloneMobile" || diffs[1].BaseBranch != "develop" {
		t.Fatalf("diffs = %+v", diffs)
	}
	if !strings.Contains(diffs[0].Diff, "--- api/search.go (added)\n@@ -0,0 +1 @@\n+package api") ||
		!strings.Contains(diffs[1].Diff, "--- logo.png (added, no text diff)") || diffs[0].Cut || diffs[1].Cut {
		t.Errorf("diffs = %+v", diffs)
	}

	// A repository without the branch has no change to show.
	delete(a.GitHub.(repoProvider).heads, "misarescu/GoodreadsCloneMobile:agent/gc-1/add-search")
	if diffs, _ = a.repoDiffs(t.Context(), in, "agent/gc-1/add-search"); len(diffs) != 1 || diffs[0].Dir != "Goodreads-Clone" {
		t.Errorf("diffs = %+v, want only the primary's", diffs)
	}
}

func TestRepoDiffsAreCutToWhatAPromptHolds(t *testing.T) {
	in := testInput
	in.Repos = twoRepos[:1]
	big := "+" + strings.Repeat("x", repoDiffPerFile*2)
	a := &Activities{GitHub: repoProvider{
		heads:    map[string]string{"misarescu/Goodreads-Clone:b": "p1"},
		compares: map[string][]domain.ChangedFile{"misarescu/Goodreads-Clone:main...p1": {{Filename: "big.go", Status: "modified", Patch: big}}}}}
	diffs, err := a.repoDiffs(t.Context(), in, "b")
	if err != nil || len(diffs) != 1 || !diffs[0].Cut || len(diffs[0].Diff) > repoDiffPerFile+200 {
		t.Errorf("diffs = %d bytes, cut %v, %v", len(diffs[0].Diff), diffs[0].Cut, err)
	}
}
