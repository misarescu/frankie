package activities

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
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
	st, in := readyIssue(t)
	in.Repos = twoRepos
	a := &Activities{Store: st, GitHub: repoProvider{compares: map[string][]domain.ChangedFile{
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

// carriedFixture is an issue across two repositories with a run, for what a
// retried or looped-back session ends on.
func carriedFixture(t *testing.T) (*Activities, IssueRunInput, StartRunResult) {
	t.Helper()
	st, in := readyIssue(t)
	in.Repos = twoRepos
	a := &Activities{Store: st, Log: quietLog(), GitHub: repoProvider{compares: map[string][]domain.ChangedFile{
		"misarescu/Goodreads-Clone:main...pA":           {{Filename: "api/search.go", Status: "added"}},
		"misarescu/GoodreadsCloneMobile:develop...mQ":   {{Filename: "lib/main.dart", Status: "modified"}},
		"misarescu/GoodreadsCloneMobile:develop...mNew": {{Filename: "lib/main.dart", Status: "modified"}},
	}}}
	v, err := activityEnv(a).ExecuteActivity(a.StartRun, in)
	if err != nil {
		t.Fatal(err)
	}
	var run StartRunResult
	_ = v.Get(&run)
	return a, in, run
}

// M15 (D82, D175): after a partial merge, a retried run does not take over the
// work of a repository whose change request merged. A squash merge leaves the
// branch looking unmerged against its base, so the store says what merged.
func TestCarriedReposSkipsARepositoryThatMerged(t *testing.T) {
	a, in, run := carriedFixture(t)
	issueID, runID := uuid.MustParse(in.IssueID), uuid.MustParse(run.RunID)
	cr, err := a.Store.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: issueID, RunID: runID, Repo: twoRepos[0].FullName,
		Number: 4, ProviderRef: "https://github.com/misarescu/Goodreads-Clone/pull/4", Branch: run.Branch, HeadSHA: "pA"})
	if err != nil {
		t.Fatal(err)
	}
	// The queue brought the branch up to date before it merged it.
	queued, err := a.Store.CreateStepRun(t.Context(), store.NewStepRun{RunID: runID, StepID: "merge/Goodreads-Clone", Kind: domain.StepAction, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SetStepRunCommit(t.Context(), queued.ID, "pQ"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.RecordChangeRequestMerged(t.Context(), cr.ID, "squash1"); err != nil {
		t.Fatal(err)
	}
	a.GitHub.(repoProvider).compares["misarescu/Goodreads-Clone:main...pQ"] = []domain.ChangedFile{{Filename: "api/search.go", Status: "added"}}

	// The retry is a new run: a new step, and no memory of the first run's steps.
	retry := run
	for _, sha := range []string{"pA", "pQ"} {
		repos := []RepoSessionResult{{Repo: twoRepos[0].FullName, CommitSHA: sha}, {Repo: twoRepos[1].FullName}}
		if err := a.carriedRepos(t.Context(), in, retry, uuid.New(), uuid.New(), repos); err != nil {
			t.Fatal(err)
		}
		if repos[0].Pushed {
			t.Errorf("the merged primary at %s counts as carried work", sha)
		}
	}
	// A commit the merged change request never had is new work.
	a.GitHub.(repoProvider).compares["misarescu/Goodreads-Clone:main...pNew"] = []domain.ChangedFile{{Filename: "api/other.go", Status: "added"}}
	repos := []RepoSessionResult{{Repo: twoRepos[0].FullName, CommitSHA: "pNew"}, {Repo: twoRepos[1].FullName}}
	if err := a.carriedRepos(t.Context(), in, retry, uuid.New(), uuid.New(), repos); err != nil || !repos[0].Pushed {
		t.Errorf("a commit after the merge: %+v, %v; want carried", repos, err)
	}
}

// M15 (D175): the merge queue updating a member's branch is not a push of the
// session that ends on it. Like the primary's, a member's commit that a step
// of the run recorded is not carried work.
func TestCarriedReposSkipsAMemberCommitTheRunRecorded(t *testing.T) {
	a, in, run := carriedFixture(t)
	runID := uuid.MustParse(run.RunID)
	update, err := a.Store.CreateStepRun(t.Context(), store.NewStepRun{RunID: runID, StepID: "merge/GoodreadsCloneMobile", Kind: domain.StepAction, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SetStepRunCommit(t.Context(), update.ID, "mQ"); err != nil {
		t.Fatal(err)
	}
	step := run
	step.Step = &AgentStep{Heads: []string{"pA", "mHead"}} // the workflow knows the member's own head, not the queue's update
	for sha, want := range map[string]bool{"mQ": false, "mNew": true} {
		repos := []RepoSessionResult{{Repo: twoRepos[0].FullName, CommitSHA: "pA", Pushed: true}, {Repo: twoRepos[1].FullName, CommitSHA: sha}}
		if err := a.carriedRepos(t.Context(), in, step, runID, uuid.New(), repos); err != nil {
			t.Fatal(err)
		}
		if repos[1].Pushed != want {
			t.Errorf("member at %s: pushed = %v, want %v", sha, repos[1].Pushed, want)
		}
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
	diffs, err := a.repoDiffs(t.Context(), in, "agent/gc-1/add-search", nil)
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
	if diffs, _ = a.repoDiffs(t.Context(), in, "agent/gc-1/add-search", nil); len(diffs) != 1 || diffs[0].Dir != "Goodreads-Clone" {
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
	diffs, err := a.repoDiffs(t.Context(), in, "b", nil)
	if err != nil || len(diffs) != 1 || !diffs[0].Cut || len(diffs[0].Diff) > repoDiffPerFile+200 {
		t.Errorf("diffs = %d bytes, cut %v, %v", len(diffs[0].Diff), diffs[0].Cut, err)
	}
}
