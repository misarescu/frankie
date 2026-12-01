package workflow

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/workflow/activities"
)

// M15 (D165, D179): an issue that changed both repositories hands both change
// requests over as one change set, in the project's declared order, and its
// enqueue step succeeds once the set merged.
func TestEnqueueSetSubmitsEveryChangeRequestInOrder(t *testing.T) {
	f := newMultiFixture(t)
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.submitted) != 1 {
		t.Fatalf("change sets submitted = %d, want one for both repositories", len(f.submitted))
	}
	req := f.submitted[0]
	if len(req.Members) != 2 || req.Members[0].Issue.Repo != primaryRepoName || req.Members[1].Issue.Repo != mobileRepoName {
		t.Fatalf("members = %+v, want the primary then the mobile client", req.Members)
	}
	for i, want := range []struct{ step, branch, head string }{
		{"merge/Goodreads-Clone", testRun.Branch, "r0-sha1"},
		{"merge/GoodreadsCloneMobile", testRun.Branch, "r1-sha1"},
	} {
		m := req.Members[i]
		if m.StepID != want.step || m.Branch != want.branch || m.HeadSHA != want.head || m.Attempt != 1 || m.Issue.Repos != nil {
			t.Errorf("member %d = %+v, want %+v for its repository alone", i, m, want)
		}
	}
	if len(req.Gates) != 1 || req.Gates[0].StepID != "checks" {
		t.Errorf("gates = %+v, which each queue re-runs in its repository", req.Gates)
	}
	if !f.ended["sr-merge/Goodreads-Clone-1"] || !f.ended["sr-merge/GoodreadsCloneMobile-1"] {
		t.Errorf("ended = %v: both enqueue steps succeed with the set", f.ended)
	}
}

// A member that is red sends the whole change back to the coder with the
// repository named; nothing of the set merged, so both repositories are
// submitted again as a new set.
func TestEnqueueSetRedMemberSendsTheWholeChangeBack(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.pushRepo = func(n, repo int) bool { return n == 1 || repo == 1 } // the second pass only touches mobile
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Issue.Repo == mobileRepoName && req.Attempt == 1 {
				return QueueOutcome{Kind: QueueOutcomeRed, Reason: "CI failed", Feedback: "tests failed", HeadSHA: "upd"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.submitted) != 2 || len(f.submitted[1].Members) != 2 {
		t.Fatalf("sets submitted = %+v, want both repositories again: a red member holds the other back", f.submitted)
	}
	if f.left != 1 {
		t.Errorf("left the queue %d times", f.left)
	}
	coder := f.sessions[2].Step
	if coder.StepID != "implement" || !strings.Contains(coder.Feedback, "`GoodreadsCloneMobile` directory") ||
		!strings.Contains(coder.Feedback, "None of the change requests of this issue was merged") || !strings.Contains(coder.Feedback, "tests failed") {
		t.Errorf("second coder session feedback = %q", coder.Feedback)
	}
	if got := f.stepIDs(); !strings.HasSuffix(got, "merge/Goodreads-Clone/1 merge/GoodreadsCloneMobile/1 implement/2 checks/2 code-reviewer/2 review/2 open-change-request/2 merge/Goodreads-Clone/2 merge/GoodreadsCloneMobile/2") {
		t.Errorf("steps = %s", got)
	}
	if f.ended["sr-merge/Goodreads-Clone-1"] || f.ended["sr-merge/GoodreadsCloneMobile-1"] {
		t.Errorf("ended = %v: neither enqueue step of the first set succeeded", f.ended)
	}
	// Nothing merged, so the second pass checks both repositories again.
	if len(f.gates) != 2 || len(f.gates[1].Repos) != 2 {
		t.Errorf("gates = %+v, want both repositories in the second pass", f.gates)
	}
}

// A merge that failed after earlier members merged was reverted by the
// coordinator: the primary's change request is no longer merged, so the run
// opens a new one for the branch with the next push, and the coder is told
// what happened.
func TestEnqueueSetRevertedSetSendsBackAndOpensNewChangeRequests(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.set = func(req activities.SubmitSetRequest) ChangeSetOutcome {
			if req.Members[0].Attempt > 1 {
				return activities.ChangeSetOutcome{Kind: activities.SetOutcomeMerged, Members: []activities.MemberResult{
					{Repo: primaryRepoName, Merged: true}, {Repo: mobileRepoName, Merged: true}}}
			}
			return activities.ChangeSetOutcome{Kind: activities.SetOutcomeReverted, Repo: mobileRepoName, FailedKind: QueueOutcomeRefused,
				Reason: "branch protection refused the merge", Members: []activities.MemberResult{
					{Repo: primaryRepoName, Reverted: true}, {Repo: mobileRepoName}}}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.submitted) != 2 {
		t.Fatalf("sets submitted = %d, want the set again after the revert", len(f.submitted))
	}
	coder := f.sessions[2].Step
	for _, want := range []string{primaryRepoName + " had merged", "reverted what merged", "refused: branch protection refused the merge", "`GoodreadsCloneMobile` directory"} {
		if !strings.Contains(coder.Feedback, want) {
			t.Errorf("feedback = %q, want %q", coder.Feedback, want)
		}
	}
	// Both repositories are gated again; neither is left out as merged.
	if len(f.gates) != 2 || len(f.gates[1].Repos) != 2 {
		t.Errorf("gates = %+v", f.gates)
	}
	if reviewer := f.sessions[3].Step; reviewer.Merged != nil {
		t.Errorf("second reviewer = %v, want no repository marked merged: the revert took it back out", reviewer.Merged)
	}
	var opened []string
	for _, o := range f.opens {
		opened = append(opened, o.Repo)
	}
	if want := []string{primaryRepoName, mobileRepoName, primaryRepoName, mobileRepoName}; !slices.Equal(opened, want) {
		t.Errorf("change requests opened for %v, want each repository again: %v", opened, want)
	}
}

// A revert that could not be made or did not merge leaves a base branch with
// part of the change: the run fails and says so, for a person.
func TestEnqueueSetBrokenSetFailsTheRun(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.set = func(activities.SubmitSetRequest) ChangeSetOutcome {
			return activities.ChangeSetOutcome{Kind: activities.SetOutcomeBroken, Repo: mobileRepoName, FailedKind: QueueOutcomeRefused,
				Reason: "refused; reverting what merged failed: " + primaryRepoName + ": the revert conflict", Members: []activities.MemberResult{
					{Repo: primaryRepoName, Merged: true}, {Repo: mobileRepoName}}}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if out.Succeeded || out.Merged || !strings.Contains(out.Reason, "reverting what merged failed too") {
		t.Fatalf("result = %+v", out)
	}
	if f.left != 0 || len(f.submitted) != 1 {
		t.Errorf("left %d, sets %d: a broken set is not sent back", f.left, len(f.submitted))
	}
}

// A member that is refused before anything merged fails the run, as one
// repository's refusal does.
func TestEnqueueSetRefusedMemberFailsTheRun(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Issue.Repo == mobileRepoName {
				return QueueOutcome{Kind: QueueOutcomeRefused, Reason: "branch protection"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		}
	})
	out := f.run(t, multiSnapshot(t))
	want := "step merge: merge queue of " + mobileRepoName + ": refused: branch protection"
	if out.Succeeded || out.Reason != want || f.left != 0 {
		t.Fatalf("result = %+v (left %d), want reason %q", out, f.left, want)
	}
}

// Change requests, not repositories, make a set: one change request alone is
// enqueued by itself.
func TestEnqueueSetNeedsTwoChangeRequests(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) { f.pushRepo = func(_, repo int) bool { return repo == 1 } })
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || len(f.submitted) != 0 || len(f.enqueued) != 1 {
		t.Fatalf("result = %+v, sets %d, enqueued %d", out, len(f.submitted), len(f.enqueued))
	}
}

// The outcome of a set an earlier run of the issue handed over, which reaches
// the retried run at the same step and attempt, is not this run's: only the
// set whose ID the run was given answers it.
func TestEnqueueSetIgnoresTheOutcomeOfAnotherSet(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.staleSet = &ChangeSetOutcome{SetID: "set-of-an-earlier-run", StepID: "merge/Goodreads-Clone", Attempt: 1, Kind: activities.SetOutcomeBroken,
			Repo: mobileRepoName, Reason: "an earlier run's set"}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v: the outcome of another set was taken", out)
	}
}

// A set that could not be handed to the coordinator is ended by the run, not
// left pending for ever.
func TestEnqueueSetThatCannotBeSubmittedIsReleased(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) { f.submitErr = errors.New("temporal down") })
	out := f.run(t, multiSnapshot(t))
	if out.Succeeded || !strings.Contains(out.Reason, "submitting the change requests as a change set failed") {
		t.Fatalf("result = %+v", out)
	}
	if len(f.releasedSets) != 1 || f.releasedSets[0].StepID != "merge/Goodreads-Clone" || f.releasedSets[0].Attempt != 1 || f.releasedSets[0].RunID != testRun.RunID ||
		!strings.Contains(f.releasedSets[0].Reason, "temporal down") {
		t.Errorf("released sets = %+v", f.releasedSets)
	}
}

// A set that did not get to merge in time says nothing of the change: the run
// goes back to the coder, within its loops, and queues both change requests again.
func TestEnqueueSetThatTimedOutGoesBackToTheCoder(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.set = func(req activities.SubmitSetRequest) ChangeSetOutcome {
			if req.Members[0].Attempt > 1 {
				return activities.ChangeSetOutcome{Kind: activities.SetOutcomeMerged, Members: []activities.MemberResult{
					{Repo: primaryRepoName, Merged: true}, {Repo: mobileRepoName, Merged: true}}}
			}
			return activities.ChangeSetOutcome{Kind: QueueOutcomeTimedOut, Repo: mobileRepoName,
				Reason: "the change request in " + mobileRepoName + " did not turn green within 8h0m0s", Members: []activities.MemberResult{{Repo: primaryRepoName}, {Repo: mobileRepoName}}}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged || len(f.submitted) != 2 || f.left != 1 {
		t.Fatalf("result = %+v, sets %d, left %d", out, len(f.submitted), f.left)
	}
	coder := f.sessions[2].Step
	for _, want := range []string{"None of the change requests of this issue was merged", "did not turn green within 8h", "Nothing is known to be wrong with your change"} {
		if !strings.Contains(coder.Feedback, want) {
			t.Errorf("feedback = %q, want %q", coder.Feedback, want)
		}
	}
}

// A reverted member whose branch was put back on top of the reverted base is at
// the commit the restore made, whether or not the coder pushes to it again; and
// the coder is told what was done to each branch.
func TestEnqueueSetRestoredBranchIsTheMembersHead(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.pushRepo = func(n, repo int) bool { return n == 1 || repo == 1 } // the second pass only touches mobile
		f.set = func(req activities.SubmitSetRequest) ChangeSetOutcome {
			if req.Members[0].Attempt > 1 {
				return activities.ChangeSetOutcome{Kind: activities.SetOutcomeMerged, Members: []activities.MemberResult{
					{Repo: primaryRepoName, Merged: true}, {Repo: mobileRepoName, Merged: true}}}
			}
			return activities.ChangeSetOutcome{Kind: activities.SetOutcomeReverted, Repo: mobileRepoName, FailedKind: QueueOutcomeRefused,
				Reason: "branch protection refused the merge", Members: []activities.MemberResult{
					{Repo: primaryRepoName, Dir: "Goodreads-Clone", BaseBranch: "main", Reverted: true, RestoredHead: "restored-sha"},
					{Repo: mobileRepoName, Dir: "GoodreadsCloneMobile"}}}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged || len(f.submitted) != 2 {
		t.Fatalf("result = %+v, sets %d", out, len(f.submitted))
	}
	if got := f.submitted[1].Members[0].HeadSHA; got != "restored-sha" {
		t.Errorf("the primary's head in the second set = %q, want the commit the restore made", got)
	}
	if fb := f.sessions[2].Step.Feedback; !strings.Contains(fb, "moved onto it with your change committed again on top (now at restored-sha)") || strings.Contains(fb, "still holds all of your change") {
		t.Errorf("feedback = %q", fb)
	}
}

// A restore that failed is said so, with what to do: the branch may hold nothing.
func TestSetFeedbackTellsWhatBecameOfEachBranch(t *testing.T) {
	out := ChangeSetOutcome{Kind: activities.SetOutcomeReverted, FailedKind: QueueOutcomeRefused, Reason: "refused", Members: []activities.MemberResult{
		{Repo: "a/api", Dir: "api", BaseBranch: "main", Reverted: true},
		{Repo: "a/web", Dir: "web", BaseBranch: "develop", Reverted: true, RestoreProblem: "later changes conflict"},
		{Repo: "a/ios", Dir: "ios", Reverted: true, RestoredHead: "abc"},
		{Repo: "a/app", Dir: "app"}}}
	got := setFeedback(out, activities.RepoRef{FullName: "a/app"}, "app")
	for _, want := range []string{
		"`api` (a/api): your branch still holds all of your change.",
		"`web` (a/web): the base branch no longer has your change, and Frankie could not put it back on your branch (later changes conflict)",
		"apply your change again on top of `origin/develop`",
		"`ios` (a/ios): the base branch no longer has your change, and your branch was moved onto it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("feedback = %q, want %q", got, want)
		}
	}
}
