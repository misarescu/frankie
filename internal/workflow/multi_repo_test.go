package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/guard"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

const (
	primaryRepoName = "misarescu/Goodreads-Clone"
	mobileRepoName  = "misarescu/GoodreadsCloneMobile"
	mobileSHA       = "mbase"
)

// multiInput is an issue across the app (primary) and the mobile client.
func multiInput() activities.IssueRunInput {
	in := testInput
	in.Repos = []activities.RepoRef{
		{FullName: primaryRepoName, BaseBranch: "main", Primary: true},
		{FullName: mobileRepoName, BaseBranch: "develop"},
	}
	return in
}

// multiSnapshot is default-build with the base commits and protected paths of
// both repositories, as the control plane fixes them when the run starts.
func multiSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	s := defaultBuildSnapshot(t)
	s.ProtectedPaths = config.ProtectedPatterns([]string{"deploy/**"})
	s.Members = []snapshot.Member{
		{Repo: primaryRepoName, BaseSHA: "base", ProtectedPaths: s.ProtectedPaths},
		{Repo: mobileRepoName, BaseSHA: mobileSHA, ProtectedPaths: config.ProtectedPatterns([]string{"ios/Signing/**"})},
	}
	return s
}

func newMultiFixture(t *testing.T, opts ...func(*interpretFixture)) *interpretFixture {
	t.Helper()
	in := multiInput()
	return newInterpretFixture(t, append([]func(*interpretFixture){func(f *interpretFixture) { f.input = &in }}, opts...)...)
}

// M15 (D175): an issue runs across every repository of its project. A coder
// that changes both opens a change request in each, checks each in its own
// repository's image, and merges each through its own repository's queue, in
// the project's order.
func TestMultiRepoRunChangesBoth(t *testing.T) {
	f := newMultiFixture(t)
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	wantURLs := []string{"https://github.com/" + primaryRepoName + "/pull/9", "https://github.com/" + mobileRepoName + "/pull/9"}
	if !slices.Equal(out.ChangeRequestURLs, wantURLs) || out.ChangeRequestURL != wantURLs[0] {
		t.Errorf("change requests = %v (%s), want %v with the primary's first", out.ChangeRequestURLs, out.ChangeRequestURL, wantURLs)
	}

	// One image for the step, built for the issue's branch in every repository.
	if len(f.images) == 0 || f.images[0] != testRun.Branch {
		t.Errorf("images asked for branches %v", f.images)
	}
	coder, reviewer := f.sessions[0].Step, f.sessions[1].Step
	if !slices.Equal(coder.Heads, []string{"", ""}) || !slices.Equal(reviewer.Heads, []string{"r0-sha1", "r1-sha1"}) {
		t.Errorf("heads: coder %v, reviewer %v", coder.Heads, reviewer.Heads)
	}

	// A change request in each repository, each seen by its Activity as a repository of its own.
	if len(f.opens) != 2 {
		t.Fatalf("change requests opened for %+v", f.opens)
	}
	for i, want := range []activities.RepoRef{{FullName: primaryRepoName, BaseBranch: "main"}, {FullName: mobileRepoName, BaseBranch: "develop"}} {
		if o := f.opens[i]; o.Repo != want.FullName || o.BaseBranch != want.BaseBranch || o.Repos != nil {
			t.Errorf("change request %d opened for %s@%s with repos %v, want %+v alone", i, o.Repo, o.BaseBranch, o.Repos, want)
		}
	}

	// One gate step, run in every changed repository at its own head.
	if len(f.gates) != 1 {
		t.Fatalf("gates = %+v", f.gates)
	}
	wantGate := []activities.GateRepo{
		{Repo: primaryRepoName, BaseBranch: "main", Branch: testRun.Branch, CommitSHA: "r0-sha1"},
		{Repo: mobileRepoName, BaseBranch: "develop", Branch: testRun.Branch, CommitSHA: "r1-sha1"},
	}
	if !slices.Equal(f.gates[0].Repos, wantGate) {
		t.Errorf("gate repos = %+v, want %+v", f.gates[0].Repos, wantGate)
	}

	// Each repository's change is judged against its own base and its own protected paths (invariant 6).
	if len(f.guarded) != 1 || len(f.guarded[0].Repos) != 2 {
		t.Fatalf("guard = %+v", f.guarded)
	}
	g := f.guarded[0].Repos
	if g[0].BaseSHA != "base" || g[1].BaseSHA != mobileSHA || g[0].HeadSHA != "r0-sha1" || g[1].HeadSHA != "r1-sha1" {
		t.Errorf("guard ranges = %+v", g)
	}
	if !slices.Contains(g[0].Patterns, "deploy/**") || slices.Contains(g[0].Patterns, "ios/Signing/**") ||
		!slices.Contains(g[1].Patterns, "ios/Signing/**") || slices.Contains(g[1].Patterns, "deploy/**") {
		t.Errorf("patterns: primary %v, mobile %v; each repository has its own", g[0].Patterns, g[1].Patterns)
	}

	// Each change request goes to its own repository's queue, in order, one after the other merged.
	if len(f.enqueued) != 2 {
		t.Fatalf("enqueued = %+v", f.enqueued)
	}
	for i, want := range []struct{ step, repo, base, head string }{
		{"merge/Goodreads-Clone", primaryRepoName, "main", "r0-sha1"},
		{"merge/GoodreadsCloneMobile", mobileRepoName, "develop", "r1-sha1"},
	} {
		e := f.enqueued[i]
		if e.StepID != want.step || e.Issue.Repo != want.repo || e.Issue.BaseBranch != want.base || e.HeadSHA != want.head || e.Branch != testRun.Branch || e.Attempt != 1 {
			t.Errorf("enqueue %d = %s %s@%s %s attempt %d, want %+v", i, e.StepID, e.Issue.Repo, e.Issue.BaseBranch, e.HeadSHA, e.Attempt, want)
		}
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 code-reviewer/1 review/1 open-change-request/1 merge/Goodreads-Clone/1 merge/GoodreadsCloneMobile/1" {
		t.Errorf("steps = %s", got)
	}
	if f.finished == nil || !f.finished.Merged {
		t.Errorf("finished = %+v: both merged, so the issue is merged", f.finished)
	}
}

// A coder that changes one repository opens one change request, checks that
// repository only, and enqueues it alone.
func TestMultiRepoRunChangesOne(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) { f.pushRepo = func(_, repo int) bool { return repo == 1 } })
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if want := []string{"https://github.com/" + mobileRepoName + "/pull/9"}; !slices.Equal(out.ChangeRequestURLs, want) || out.ChangeRequestURL != want[0] {
		t.Errorf("change requests = %v (%s), want %v", out.ChangeRequestURLs, out.ChangeRequestURL, want)
	}
	if len(f.opens) != 1 || f.opens[0].Repo != mobileRepoName {
		t.Errorf("opened for %+v", f.opens)
	}
	if len(f.gates) != 1 || len(f.gates[0].Repos) != 1 || f.gates[0].Repos[0].Repo != mobileRepoName || f.gates[0].Repos[0].CommitSHA != "r1-sha1" {
		t.Errorf("gates = %+v, want only the changed repository", f.gates)
	}
	if len(f.guarded[0].Repos) != 1 || f.guarded[0].Repos[0].Repo != mobileRepoName {
		t.Errorf("guard = %+v", f.guarded)
	}
	if len(f.enqueued) != 1 || f.enqueued[0].Issue.Repo != mobileRepoName {
		t.Errorf("enqueued = %+v", f.enqueued)
	}
}

// A session that pushed to no repository changed nothing.
func TestMultiRepoRunWithoutChangesFails(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) { f.pushRepo = func(int, int) bool { return false } })
	out := f.run(t, multiSnapshot(t))
	if out.Succeeded || out.Reason != "step implement: "+noChanges {
		t.Fatalf("result = %+v", out)
	}
}

// Invariant 6: a change to a protected path of any repository, a member's
// included, needs a person before it is enqueued.
func TestMultiRepoProtectedChangeInAMemberAsksAPerson(t *testing.T) {
	report := func(req activities.GuardRequest) guard.Report {
		for _, r := range req.Repos {
			if r.Repo == mobileRepoName && slices.Contains(r.Patterns, "ios/Signing/**") {
				return guard.Report{Protected: []guard.ProtectedChange{{Path: "GoodreadsCloneMobile/ios/Signing/profile.mobileprovision", Pattern: "ios/Signing/**"}}}
			}
		}
		return guard.Report{}
	}
	t.Run("approved", func(t *testing.T) {
		f := newMultiFixture(t, func(f *interpretFixture) { f.protect = report })
		f.decide(t, time.Minute, 0, true, "signing is intended")
		out := f.run(t, multiSnapshot(t))
		if !out.Succeeded || !out.Merged || len(f.enqueued) != 2 {
			t.Fatalf("result = %+v, enqueued %d", out, len(f.enqueued))
		}
		if len(f.opened) != 1 || f.opened[0].StepID != "protected-changes" {
			t.Fatalf("human gates = %+v", f.opened)
		}
		reason := f.opened[0].Reason
		if !strings.Contains(reason, "ios/Signing/profile.mobileprovision") ||
			!strings.Contains(reason, "https://github.com/"+primaryRepoName+"/pull/9") || !strings.Contains(reason, "https://github.com/"+mobileRepoName+"/pull/9") {
			t.Errorf("reason = %q, want the protected path and both change requests", reason)
		}
		if f.opened[0].ChangeRequestURL != "https://github.com/"+primaryRepoName+"/pull/9" {
			t.Errorf("gate change request = %s", f.opened[0].ChangeRequestURL)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		f := newMultiFixture(t, func(f *interpretFixture) { f.protect = report })
		f.decide(t, time.Minute, 0, false, "not this")
		out := f.run(t, multiSnapshot(t))
		if out.Succeeded || len(f.enqueued) != 0 {
			t.Fatalf("result = %+v, enqueued %d: a rejected change must not reach a queue", out, len(f.enqueued))
		}
	})
}

// A member's change request that cannot merge sends the whole change back to
// the coder with the repository named; what already merged stays merged and
// is not enqueued again.
func TestMultiRepoMemberConflictSendsBack(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.pushRepo = func(n, repo int) bool { return n == 1 || repo == 1 } // the second pass only touches mobile
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Issue.Repo == mobileRepoName && req.Attempt == 1 {
				return QueueOutcome{Kind: QueueOutcomeConflict, Reason: "conflicts with develop", Conflicts: []string{"lib/main.dart"}, Feedback: "### lib/main.dart"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	var got []string
	for _, e := range f.enqueued {
		got = append(got, e.StepID+"#"+strings.Repeat("a", e.Attempt))
	}
	if want := "merge/Goodreads-Clone#a merge/GoodreadsCloneMobile#a merge/GoodreadsCloneMobile#aa"; strings.Join(got, " ") != want {
		t.Errorf("enqueued = %s, want %s: the primary's merged change request is not enqueued again", strings.Join(got, " "), want)
	}
	if f.left != 1 || len(f.sessions) < 3 {
		t.Fatalf("left the queue %d times, %d sessions", f.left, len(f.sessions))
	}
	coder := f.sessions[2].Step
	if coder.StepID != "implement" || !strings.Contains(coder.Feedback, "`GoodreadsCloneMobile` directory") || !strings.Contains(coder.Feedback, "origin/develop") {
		t.Errorf("second coder session feedback = %q", coder.Feedback)
	}
	if got := f.stepIDs(); !strings.HasSuffix(got, "merge/Goodreads-Clone/1 merge/GoodreadsCloneMobile/1 implement/2 checks/2 code-reviewer/2 review/2 open-change-request/2 merge/GoodreadsCloneMobile/2") {
		t.Errorf("steps = %s", got)
	}
	// The primary's merged change request is not opened again; the member's is found again.
	if len(f.opens) != 3 || f.opens[2].Repo != mobileRepoName {
		t.Errorf("opened for %+v", f.opens)
	}
}

// Once the primary merged, a loop back is about the repositories that have not:
// gates, the protected-change check, the approval a person is asked and the
// reviewer's diffs leave the merged one out, as a branch the merge deleted
// cannot be cloned again.
func TestMultiRepoMergedRepositoryIsLeftOutAfterALoopBack(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.pushRepo = func(n, repo int) bool { return n == 1 || repo == 1 } // the second pass only touches mobile
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Issue.Repo == mobileRepoName && req.Attempt == 1 {
				return QueueOutcome{Kind: QueueOutcomeRed, Reason: "CI failed", Feedback: "tests failed"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		}
	})
	f.decide(t, time.Minute, 0, true, "")
	f.decide(t, 3*time.Hour, 1, true, "")
	snap := multiSnapshot(t)
	snap.MergeApproval = true
	out := f.run(t, snap)
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	primaryURL, mobileURL := "https://github.com/"+primaryRepoName+"/pull/9", "https://github.com/"+mobileRepoName+"/pull/9"

	if len(f.gates) != 2 || len(f.gates[1].Repos) != 1 || f.gates[1].Repos[0].Repo != mobileRepoName || f.gates[1].Repos[0].CommitSHA != "r1-sha3" {
		t.Errorf("gates = %+v, want the second pass in the mobile repository only", f.gates)
	}
	if len(f.guarded) != 2 || len(f.guarded[1].Repos) != 1 || f.guarded[1].Repos[0].Repo != mobileRepoName {
		t.Errorf("guard = %+v, want the second pass in the mobile repository only", f.guarded)
	}
	if len(f.opened) != 2 {
		t.Fatalf("human gates = %+v", f.opened)
	}
	if first := f.opened[0].Reason; !strings.Contains(first, primaryURL) || !strings.Contains(first, mobileURL) {
		t.Errorf("first approval = %q, want both change requests", first)
	}
	if again := f.opened[1]; strings.Contains(again.Reason, primaryURL) || !strings.Contains(again.Reason, mobileURL) || again.ChangeRequestURL != mobileURL {
		t.Errorf("second approval = %q (%s), want only the mobile change request", again.Reason, again.ChangeRequestURL)
	}
	if reviewer := f.sessions[3].Step; reviewer.StepID != "code-reviewer" || !slices.Equal(reviewer.Merged, []bool{true, false}) {
		t.Errorf("second reviewer = %+v, want the merged primary marked", reviewer)
	}
	if first := f.sessions[1].Step; first.Merged != nil {
		t.Errorf("first reviewer merged = %v, want none", first.Merged)
	}
}

// A gate that expects failure judges the test the step before it wrote, so in
// a run across repositories it checks only the repositories that step pushed
// to: a command failing in a repository it did not touch shows no bug (D95).
func TestMultiRepoMustFailGateChecksWhatTheReproducerPushed(t *testing.T) {
	const definition = `
name: bugs
version: 1
steps:
  - id: setup
    agent: {role: coder}
  - id: reproduce
    agent: {role: coder}
  - id: shows-bug
    gate: {type: command, run: ["mise run test"], expect: fail, onFail: {goto: reproduce, maxLoops: 1}}
  - id: checks
    gate: {type: command}
  - id: open
    action: change-request.open
`
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.pushRepo = func(n, repo int) bool { return n == 1 || repo == 1 } // setup changes both, reproduce only mobile
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
	})
	snap := multiSnapshot(t)
	w, err := config.ParseWorkflow([]byte(definition))
	if err != nil {
		t.Fatal(err)
	}
	snap.Workflow = w
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.gates) < 2 || !f.gates[0].ExpectFail || f.gates[1].ExpectFail {
		t.Fatalf("gates = %+v", f.gates)
	}
	if got := f.gates[0].Repos; len(got) != 1 || got[0].Repo != mobileRepoName || got[0].CommitSHA != "r1-sha2" {
		t.Errorf("must-fail gate repos = %+v, want only the repository the reproducer pushed to", got)
	}
	if got := f.gates[1].Repos; len(got) != 2 {
		t.Errorf("checks gate repos = %+v, want every changed repository", got)
	}
}

// A primary that merged and is pushed to again is a new change with its own
// change request.
func TestMultiRepoPushAfterMergeNeedsANewChangeRequest(t *testing.T) {
	f := newMultiFixture(t, func(f *interpretFixture) {
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Issue.Repo == mobileRepoName && req.Attempt == 1 {
				return QueueOutcome{Kind: QueueOutcomeRed, Reason: "CI failed", Feedback: "tests failed"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		}
	})
	out := f.run(t, multiSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	// The coder pushed both again, so both have a change request again and are enqueued again.
	if len(f.opens) != 4 || len(f.enqueued) != 4 {
		t.Errorf("opened %d, enqueued %d, want each repository's twice", len(f.opens), len(f.enqueued))
	}
}

// The preserve gate keeps what a step wrote in every repository it pushed to.
func TestMultiRepoPreserveRepos(t *testing.T) {
	it := &interpreter{repos: []*repoRun{
		{ref: activities.RepoRef{FullName: primaryRepoName}, head: "p2", pushed: map[string][2]string{"reproduce": {"base", "p1"}}},
		{ref: activities.RepoRef{FullName: mobileRepoName}, head: "m1", pushed: map[string][2]string{}},
	}}
	got := it.preserveRepos("reproduce")
	want := []activities.PreserveRepo{{Repo: primaryRepoName, From: "base", To: "p1", Head: "p2"}}
	if !slices.Equal(got, want) {
		t.Errorf("preserveRepos = %+v, want only the repository the step pushed to: %+v", got, want)
	}
}

// A project with one repository keeps its single-repository run.
func TestSingleRepoRunHasNoRepos(t *testing.T) {
	f := newInterpretFixture(t)
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded || out.ChangeRequestURLs != nil || len(f.images) != 0 || f.gates[0].Repos != nil || f.guarded[0].Repos != nil {
		t.Errorf("result = %+v, images %v, gate %+v, guard %+v", out, f.images, f.gates, f.guarded)
	}
}
