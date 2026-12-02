package workflow

import "testing"

// M15.1, D189: an issue that names a repository other than its project's primary
// runs as a single-repository run in it: the change request opens and the queue
// takes it in that repository, and nothing is built across repositories.
func TestInterpretRunsASubIssueInItsRepository(t *testing.T) {
	sub := testInput
	sub.Repo, sub.BaseBranch = mobileRepoName, "develop"
	f := newInterpretFixture(t, func(f *interpretFixture) { f.input = &sub })
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.opens) != 1 || f.opens[0].Repo != mobileRepoName || f.opens[0].BaseBranch != "develop" {
		t.Errorf("change requests opened for %+v, want one in %s", f.opens, mobileRepoName)
	}
	if len(f.enqueued) != 1 || f.enqueued[0].Issue.Repo != mobileRepoName {
		t.Errorf("enqueued %+v, want the change request on %s's queue", f.enqueued, mobileRepoName)
	}
	if len(f.images) != 0 {
		t.Errorf("combined images %v, want none for a single-repository run", f.images)
	}
}
