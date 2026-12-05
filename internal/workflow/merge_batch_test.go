package workflow

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// batchEntry is a change request of a project whose merge queue tests size
// together (M16, D206).
func batchEntry(key string, size int, method domain.MergeMethod) QueueEntry {
	e := queueEntry(key, 1)
	e.HeadSHA = "head-" + key
	e.BatchSize, e.Method = size, method
	return e
}

func batchEntries(size int, method domain.MergeMethod, keys ...string) []QueueEntry {
	var out []QueueEntry
	for _, k := range keys {
		out = append(out, batchEntry(k, size, method))
	}
	return out
}

// fakeGit answers the branch updates of a batch: each build of an entry is a
// new candidate commit, a sync adds a commit, and a reset puts the branch back
// at the commit it is asked to start from.
type fakeGit struct {
	mu     sync.Mutex
	builds map[string]int
	// override answers instead, when it says so.
	override func(req activities.BranchUpdateRequest) (activities.BranchUpdateResult, bool)
}

func (g *fakeGit) update(_ int, req activities.BranchUpdateRequest) activities.BranchUpdateResult {
	if g.override != nil {
		if r, ok := g.override(req); ok {
			return r
		}
	}
	key := req.Issue.IssueKey
	switch req.Mode {
	case "sync":
		return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: "sync-" + key, BaseSHA: shaM}
	case "reset":
		return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: req.Start}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.builds == nil {
		g.builds = map[string]int{}
	}
	g.builds[key]++
	return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: cand(key, g.builds[key]), BaseSHA: shaM}
}

// cand is the n-th candidate built for the issue.
func cand(key string, n int) string { return fmt.Sprintf("cand-%s-%d", key, n) }

func newBatchFixture(t *testing.T, g *fakeGit, opts ...func(*queueFixture)) *queueFixture {
	t.Helper()
	return newQueueFixture(t, append([]func(*queueFixture){func(f *queueFixture) { f.update = g.update }}, opts...)...)
}

func gateCommits(f *queueFixture) []string {
	var out []string
	for _, g := range f.gates {
		out = append(out, g.CommitSHA)
	}
	slices.Sort(out)
	return out
}

func mergedKeys(f *queueFixture) []string {
	var out []string
	for _, m := range f.merges {
		out = append(out, m.Issue.IssueKey)
	}
	return out
}

// D206: three change requests that are green merge after one gate run each.
// Each candidate is the entry's change with the one before it; the first merges
// with the base its update reported and each later one onto the commit the one
// before it merged to. A later entry is first synced with the base
// branch, and the repo's CI waits for the synced commit.
func TestMergeQueueBatchMergesAllGreen(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	if !slices.Equal(f.order, []string{"issue-gc-1", "issue-gc-2", "issue-gc-3"}) {
		t.Fatalf("answered %v", f.order)
	}
	for _, o := range f.sent {
		if !o.out.Merged() {
			t.Errorf("%s: %+v", o.target, o.out)
		}
	}
	if want := []string{cand("gc-1", 1), cand("gc-2", 1), cand("gc-3", 1)}; !slices.Equal(gateCommits(f), want) {
		t.Errorf("gates ran on %v, want one run on each candidate %v", gateCommits(f), want)
	}
	var builds, syncs []activities.BranchUpdateRequest
	for _, u := range f.updates {
		if u.Mode == "sync" {
			syncs = append(syncs, u)
		} else {
			builds = append(builds, u)
		}
	}
	if len(builds) != 3 || builds[0].From != "" || builds[1].From != "agent/gc-1/x" || builds[2].From != "agent/gc-2/x" ||
		builds[1].HeadSHA != "head-gc-2" || builds[1].Start != "" {
		t.Errorf("builds = %+v; want each on the branch before it", builds)
	}
	if len(syncs) != 2 || syncs[0].Expect != cand("gc-1", 1) || syncs[0].HeadSHA != cand("gc-2", 1) ||
		syncs[1].Expect != cand("gc-2", 1) || syncs[1].HeadSHA != cand("gc-3", 1) {
		t.Errorf("syncs = %+v", syncs)
	}
	want := []struct{ key, head, base string }{
		{"gc-1", cand("gc-1", 1), shaM}, {"gc-2", "sync-gc-2", "merge-gc-1"}, {"gc-3", "sync-gc-3", "merge-gc-2"},
	}
	if len(f.merges) != 3 {
		t.Fatalf("merges = %+v", f.merges)
	}
	for i, w := range want {
		if m := f.merges[i]; m.Issue.IssueKey != w.key || m.HeadSHA != w.head || m.BaseSHA != w.base || m.Method != domain.MergeSquash {
			t.Errorf("merge %d = %+v, want %+v", i, m, w)
		}
	}
	// CI: the three candidates, then the synced commits of the second and third.
	var ci []string
	for _, c := range f.cis {
		ci = append(ci, c.HeadSHA)
	}
	slices.Sort(ci)
	if wantCI := []string{cand("gc-1", 1), cand("gc-2", 1), cand("gc-3", 1), "sync-gc-2", "sync-gc-3"}; !slices.Equal(ci, wantCI) {
		t.Errorf("CI waited for %v, want %v", ci, wantCI)
	}
	for _, s := range []string{"enqueue-sync#1", "enqueue-sync-ci#1", "enqueue-merge#1"} {
		if !slices.Contains(f.steps, s) {
			t.Errorf("steps %v lack %s", f.steps, s)
		}
	}
}

// Whatever the merge method, a later entry is synced with the base before it
// merges: its head then contains the base branch, which "require up to date"
// branch protection and fast-forward or semi-linear merges need, and the tree
// check keeps the merge exactly the tested tree.
func TestMergeQueueBatchMergeMethodSyncsToo(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeCommit, "gc-1", "gc-2", "gc-3")})

	if len(f.updates) != 5 || len(f.cis) != 5 {
		t.Errorf("updates %d, CI waits %d; want the three candidates and two syncs", len(f.updates), len(f.cis))
	}
	if len(f.merges) != 3 || f.merges[1].HeadSHA != "sync-gc-2" || f.merges[1].BaseSHA != "merge-gc-1" ||
		f.merges[2].HeadSHA != "sync-gc-3" || f.merges[2].BaseSHA != "merge-gc-2" {
		t.Errorf("merges = %+v", f.merges)
	}
}

// Review: entries of one batch may use different methods (the config changed
// between the issues' starts). The second is synced after the first's squash
// even though it merges with a merge commit.
func TestMergeQueueBatchMixedMethodsSyncAfterASquash(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{
		batchEntry("gc-1", 2, domain.MergeSquash), batchEntry("gc-2", 2, domain.MergeCommit),
	}})
	if len(f.merges) != 2 || f.merges[1].HeadSHA != "sync-gc-2" || f.merges[1].BaseSHA != "merge-gc-1" {
		t.Errorf("merges = %+v; want gc-2's synced commit onto the squash commit", f.merges)
	}
	if !slices.ContainsFunc(f.updates, func(u activities.BranchUpdateRequest) bool {
		return u.Mode == "sync" && u.Issue.IssueKey == "gc-2" && u.Expect == cand("gc-1", 1)
	}) {
		t.Errorf("updates = %+v; want gc-2 synced after gc-1's candidate", f.updates)
	}
}

// D206: when the middle candidate is red, the entry before it merges, the red
// one goes back to its coder with the gate's feedback and its branch put back
// where its issue left it, and the one behind it, whose candidate held the red
// change, merges in the next batch.
func TestMergeQueueBatchSendsTheMiddleBackAndMergesTheRest(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			if req.CommitSHA == cand("gc-2", 1) {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "go build failed", Feedback: "undefined: Foo"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	if !slices.Equal(f.order, []string{"issue-gc-1", "issue-gc-2", "issue-gc-3"}) {
		t.Fatalf("answered %v", f.order)
	}
	if !f.outcomes["issue-gc-1"].Merged() || !f.outcomes["issue-gc-3"].Merged() {
		t.Errorf("outcomes = %+v", f.outcomes)
	}
	red := f.outcomes["issue-gc-2"]
	if red.Kind != QueueOutcomeRed || red.Feedback != "undefined: Foo" || !red.Reset || red.HeadSHA != "head-gc-2" ||
		!strings.Contains(red.Reason, "go build failed") || !strings.Contains(red.Reason, "gc-1") {
		t.Errorf("red outcome = %+v", red)
	}
	if f.outcomes["issue-gc-1"].MergeSHA != "merge-gc-1" || !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-3"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
	var reset *activities.BranchUpdateRequest
	for _, u := range f.updates {
		if u.Mode == "reset" {
			reset = &u
		}
	}
	if reset == nil || reset.Issue.IssueKey != "gc-2" || reset.Start != "head-gc-2" || reset.HeadSHA != cand("gc-2", 1) {
		t.Errorf("reset = %+v; want gc-2's branch put back at its head from the candidate", reset)
	}
	if !slices.Contains(f.steps, "enqueue-reset#1") {
		t.Errorf("steps = %v", f.steps)
	}
	// gc-3 goes round again: it builds from its own head on the branch the
	// queue left, with the next attempt's steps.
	var second *activities.BranchUpdateRequest
	for _, u := range f.updates {
		if u.Issue.IssueKey == "gc-3" && u.Mode == "" && u.Start != "" {
			second = &u
		}
	}
	if second == nil || second.Start != "head-gc-3" || second.HeadSHA != cand("gc-3", 1) || second.From != "" {
		t.Errorf("gc-3's second build = %+v; want it from its own head leasing the candidate pushed, on the base branch", second)
	}
	if !slices.Contains(f.steps, "enqueue-update#2") || !slices.Contains(f.steps, "enqueue-merge#2") {
		t.Errorf("steps = %v; want the second pass numbered 2", f.steps)
	}
	if m := f.merges[1]; m.Issue.IssueKey != "gc-3" || m.BaseSHA != shaM || m.HeadSHA != cand("gc-3", 2) {
		t.Errorf("gc-3 merged as %+v; want on the base the update reported", m)
	}
}

// The first candidate red: nothing merges in that batch, no branch needs
// putting back (it holds its own change and the base, as for a single entry),
// and the entries behind it go again.
func TestMergeQueueBatchFirstRedKeepsItsBranch(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.ci = func(req activities.ProviderChecksRequest) activities.GateOutcome {
			if req.HeadSHA == cand("gc-1", 1) {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "the repo's CI failed: test", Feedback: "- test: 2 failed"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	red := f.outcomes["issue-gc-1"]
	if red.Kind != QueueOutcomeRed || red.Reset || red.HeadSHA != cand("gc-1", 1) || red.Feedback != "- test: 2 failed" {
		t.Errorf("outcome = %+v", red)
	}
	for _, u := range f.updates {
		if u.Mode == "reset" {
			t.Errorf("reset %+v; the first entry's branch is what a single entry gets", u)
		}
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-2", "gc-3"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
}

// An entry that conflicts with the base plus the ones before it goes back to
// its coder with both sides, and the next candidate is built on the last
// survivor's.
func TestMergeQueueBatchConflictAtTheSecond(t *testing.T) {
	g := &fakeGit{override: func(req activities.BranchUpdateRequest) (activities.BranchUpdateResult, bool) {
		if req.Issue.IssueKey == "gc-2" && req.Mode == "" {
			return activities.BranchUpdateResult{Outcome: activities.BranchConflict, BaseSHA: shaM, Conflicts: []string{"a.go"}}, true
		}
		return activities.BranchUpdateResult{}, false
	}}
	f := newBatchFixture(t, g)
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	c := f.outcomes["issue-gc-2"]
	if c.Kind != QueueOutcomeConflict || !slices.Equal(c.Conflicts, []string{"a.go"}) || c.Feedback != "### a.go at "+cand("gc-1", 1) ||
		!strings.Contains(c.Reason, "queued before it") {
		t.Errorf("conflict outcome = %+v", c)
	}
	var third activities.BranchUpdateRequest
	for _, u := range f.updates {
		if u.Issue.IssueKey == "gc-3" && u.Mode == "" {
			third = u
		}
	}
	if third.From != "agent/gc-1/x" {
		t.Errorf("gc-3 built from %q, want on gc-1's candidate", third.From)
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-3"}) {
		t.Fatalf("merged %v", mergedKeys(f))
	}
	if sync := f.updates[len(f.updates)-1]; sync.Mode != "sync" || sync.Expect != cand("gc-1", 1) || f.merges[1].BaseSHA != "merge-gc-1" {
		t.Errorf("gc-3 synced as %+v, merged on %s; want it on gc-1's merge", sync, f.merges[1].BaseSHA)
	}
}

// The base moved while the first merged: the entry whose merge found it moved
// and the ones behind it go back to the front, with what the queue left on
// their branches, and are tested again; the entry that merged is answered.
func TestMergeQueueBatchBaseMovedAtTheSecondMerge(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.merge = func(n int, req activities.QueueMergeRequest) activities.QueueMergeResult {
			if n == 2 {
				return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved, Reason: "main moved"}
			}
			return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "merge-" + req.Issue.IssueKey}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	if !slices.Equal(f.order, []string{"issue-gc-1", "issue-gc-2", "issue-gc-3"}) {
		t.Fatalf("answered %v", f.order)
	}
	for _, o := range f.sent {
		if !o.out.Merged() {
			t.Errorf("%s: %+v", o.target, o.out)
		}
	}
	// gc-2 and gc-3 are built again, from their own heads, leasing what the
	// queue pushed (the synced commit for gc-2, the candidate for gc-3).
	var again []activities.BranchUpdateRequest
	for _, u := range f.updates {
		if u.Mode == "" && u.Start != "" {
			again = append(again, u)
		}
	}
	if len(again) != 2 || again[0].Issue.IssueKey != "gc-2" || again[0].HeadSHA != "sync-gc-2" || again[0].Start != "head-gc-2" ||
		again[1].Issue.IssueKey != "gc-3" || again[1].HeadSHA != cand("gc-3", 1) || again[1].From != "agent/gc-2/x" {
		t.Errorf("second pass builds = %+v", again)
	}
	if !slices.Contains(f.steps, "enqueue-merge#2") {
		t.Errorf("steps = %v", f.steps)
	}
}

// The base tip does not have the tree of the candidate before: the entry and
// those behind it are tested again in the next batch rather than merged on a
// tree no check saw.
func TestMergeQueueBatchDivergedSyncGoesAgain(t *testing.T) {
	diverged := true
	g := &fakeGit{override: func(req activities.BranchUpdateRequest) (activities.BranchUpdateResult, bool) {
		if req.Mode == "sync" && diverged {
			diverged = false
			return activities.BranchUpdateResult{Outcome: activities.BranchDiverged}, true
		}
		return activities.BranchUpdateResult{}, false
	}}
	f := newBatchFixture(t, g)
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})

	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-2", "gc-3"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
	if len(f.gates) != 3+2 {
		t.Errorf("%d gate runs; want the three candidates and the two tested again", len(f.gates))
	}
}

// A queued change request whose branch moved is answered as for a single
// entry, and the others are not held up.
func TestMergeQueueBatchMovedBranchLeaves(t *testing.T) {
	g := &fakeGit{override: func(req activities.BranchUpdateRequest) (activities.BranchUpdateResult, bool) {
		if req.Issue.IssueKey == "gc-2" && req.Mode == "" {
			return activities.BranchUpdateResult{Outcome: activities.BranchMoved, HeadSHA: "elsewhere"}, true
		}
		return activities.BranchUpdateResult{}, false
	}}
	f := newBatchFixture(t, g)
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})
	if o := f.outcomes["issue-gc-2"]; o.Kind != QueueOutcomeMoved || o.HeadSHA != "elsewhere" {
		t.Errorf("outcome = %+v", o)
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-3"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
}

// Entries whose issue left the queue or whose change request merged or closed
// are answered as for a single entry and are not part of the batch.
func TestMergeQueueBatchSkipsEntriesThatLeft(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.state = func(issue activities.IssueRunInput) activities.QueueEntryState {
			switch issue.IssueKey {
			case "gc-1":
				return activities.QueueEntryState{Queued: false, ChangeRequest: domain.ChangeRequestOpen}
			case "gc-2":
				return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestClosed}
			}
			return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestOpen}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3")})
	if f.outcomes["issue-gc-1"].Kind != QueueOutcomeDequeued || f.outcomes["issue-gc-2"].Kind != QueueOutcomeClosed || !f.outcomes["issue-gc-3"].Merged() {
		t.Errorf("outcomes = %+v", f.outcomes)
	}
	if len(f.updates) != 1 || f.updates[0].From != "" {
		t.Errorf("updates = %+v; gc-3 builds on the base alone", f.updates)
	}
}

// An entry that went back to pending more often than a batch is worth leaves
// busy, with the reason.
func TestMergeQueueBatchBoundsThePasses(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	e := batchEntry("gc-1", 3, domain.MergeSquash)
	e.Passes = maxBatchPasses
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})
	if o := f.outcomes["issue-gc-1"]; o.Kind != QueueOutcomeBusy || !strings.Contains(o.Reason, "tested 10 times") {
		t.Errorf("outcome = %+v", o)
	}
	if len(f.updates) != 0 {
		t.Errorf("updates = %+v", f.updates)
	}
}

// The step attempts of an entry never repeat across its passes: a StepRun is
// unique per run, step and attempt.
func TestMergeQueueBatchAttemptsDoNotRepeat(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.merge = func(n int, req activities.QueueMergeRequest) activities.QueueMergeResult {
			if n <= 3 { // the base keeps moving for three passes
				return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved}
			}
			return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "merge-" + req.Issue.IssueKey}
		}
	})
	e1, e2 := batchEntry("gc-1", 2, domain.MergeSquash), batchEntry("gc-2", 2, domain.MergeSquash)
	e1.Attempt = 2
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e1, e2}})
	seen := map[string]bool{}
	for _, s := range f.steps {
		if seen[s] {
			t.Errorf("step %s started twice", s)
		}
		seen[s] = true
	}
	if !seen["enqueue-update#11"] || !seen["enqueue-update#14"] {
		t.Errorf("steps = %v; want attempt 2 of the issue numbered after attempt 1's passes", f.steps)
	}
	if !f.outcomes["issue-gc-1"].Merged() {
		t.Errorf("outcome = %+v", f.outcomes["issue-gc-1"])
	}
}

// A project that keeps merge.batch.maxSize at 1 (or unset) gets today's queue:
// each entry on its own, from the base branch, with no sync.
func TestMergeQueueBatchSizeOneTestsOneAtATime(t *testing.T) {
	for _, size := range []int{0, 1} {
		f := newBatchFixture(t, &fakeGit{})
		f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(size, domain.MergeSquash, "gc-1", "gc-2")})
		for _, u := range f.updates {
			if u.From != "" || u.Mode != "" || u.Start != "" {
				t.Errorf("size %d: update %+v", size, u)
			}
		}
		if len(f.merges) != 2 || f.merges[1].BaseSHA != shaM || len(f.updates) != 2 {
			t.Errorf("size %d: merges %+v, updates %d", size, f.merges, len(f.updates))
		}
	}
}

// A revert and a member of a change set are never part of a batch, and end the
// batch before them.
func TestMergeQueueBatchStopsAtWhatIsNotBatched(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	revert := batchEntry("gc-2", 3, domain.MergeSquash)
	revert.Revert = true
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{batchEntry("gc-1", 3, domain.MergeSquash), revert, batchEntry("gc-3", 3, domain.MergeSquash)}})

	if !slices.Equal(f.order, []string{"issue-gc-1", "issue-gc-2", "issue-gc-3"}) {
		t.Fatalf("answered %v", f.order)
	}
	for _, u := range f.updates {
		if u.From != "" || u.Mode != "" {
			t.Errorf("update %+v; the entries before and after a revert go alone", u)
		}
	}
	for _, m := range f.merges {
		if m.BaseSHA != shaM {
			t.Errorf("merge %+v", m)
		}
	}
}

// The queue's view lists the batch in merge order, each entry with the commit
// its checks run on.
func TestMergeQueueViewShowsTheBatch(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			time.Sleep(300 * time.Millisecond) // the candidates are being checked while the query runs
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
	})
	var got QueueView
	var queryErr error
	f.env.RegisterDelayedCallback(func() {
		val, err := f.env.QueryWorkflow(MergeQueueQuery)
		if err != nil {
			queryErr = err
			return
		}
		queryErr = val.Get(&got)
	}, 100*time.Millisecond)
	pending := batchEntries(3, domain.MergeSquash, "gc-1", "gc-2", "gc-3", "gc-4")
	f.run(t, MergeQueueInput{Repo: "r", Pending: pending})

	if queryErr != nil {
		t.Fatal(queryErr)
	}
	if got.Current == nil || got.Current.IssueKey != "gc-1" || len(got.Batch) != 3 || len(got.Pending) != 1 || got.Pending[0].IssueKey != "gc-4" {
		t.Fatalf("view = %+v", got)
	}
	for i, e := range got.Batch {
		if want := fmt.Sprintf("gc-%d", i+1); e.IssueKey != want || e.Candidate != cand(want, 1) {
			t.Errorf("batch[%d] = %+v", i, e)
		}
	}
	if len(got.Entries()) != 4 || got.Entries()[3].IssueKey != "gc-4" {
		t.Errorf("entries = %+v", got.Entries())
	}
}

// With merge.batch.wait the queue waits for the batch to fill: three change
// requests that arrive a minute apart are tested together, where without the
// wait the first would go alone.
func TestMergeQueueBatchWaitsForTheBatchToFill(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	first := batchEntry("gc-1", 3, domain.MergeSquash)
	first.BatchWait = 10 * time.Minute
	arrive := func(key string, after time.Duration) {
		e := batchEntry(key, 3, domain.MergeSquash)
		e.BatchWait = 10 * time.Minute
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueEnqueueSignal, e) }, after)
	}
	arrive("gc-2", time.Minute)
	arrive("gc-3", 2*time.Minute)
	var view QueueView
	f.env.RegisterDelayedCallback(func() {
		val, err := f.env.QueryWorkflow(MergeQueueQuery)
		if err == nil {
			_ = val.Get(&view)
		}
	}, 90*time.Second)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{first}})

	if len(f.updates) < 3 || f.updates[0].From != "" || f.updates[1].From != "agent/gc-1/x" || f.updates[2].From != "agent/gc-2/x" {
		t.Errorf("updates = %+v; want one batch of three", f.updates)
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-2", "gc-3"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
	if view.FillingUntil.IsZero() || len(view.Pending) != 2 || view.Current != nil {
		t.Errorf("view while waiting = %+v; want the head and the first arrival waiting for the fill", view)
	}
}

// The wait ends at its time: with only two of three change requests there, the
// batch is those two.
func TestMergeQueueBatchWaitEnds(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	first := batchEntry("gc-1", 3, domain.MergeSquash)
	first.BatchWait = 10 * time.Minute
	second := batchEntry("gc-2", 3, domain.MergeSquash)
	f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueEnqueueSignal, second) }, time.Minute)
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{first}})
	if len(f.updates) < 2 || f.updates[1].From != "agent/gc-1/x" {
		t.Errorf("updates = %+v; want a batch of two", f.updates)
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-2"}) {
		t.Errorf("merged %v", mergedKeys(f))
	}
}

// Without a wait the queue takes what is there: the first change request goes
// alone, as a batch of one, on the base branch.
func TestMergeQueueBatchWithoutWaitTakesWhatIsThere(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(3, domain.MergeSquash, "gc-1")})
	if len(f.updates) != 1 || f.updates[0].From != "" || f.updates[0].Start != "" || len(f.merges) != 1 || f.merges[0].BaseSHA != shaM {
		t.Errorf("updates %+v, merges %+v", f.updates, f.merges)
	}
	if !slices.Equal(f.steps[:1], []string{"enqueue-update#1"}) {
		t.Errorf("steps = %v", f.steps)
	}
}

// The queue continues as new carrying what is pending with what the queue left
// on the branches and the passes, and a batch counts as its size.
func TestMergeQueueBatchCountsTowardContinueAsNew(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	var pending []QueueEntry
	for i := range maxQueueEntriesPerRun + 4 {
		pending = append(pending, batchEntry(fmt.Sprintf("gc-%d", i+1), 3, domain.MergeSquash))
	}
	f.env.ExecuteWorkflow(MergeQueue, MergeQueueInput{Repo: "r", Pending: pending})
	if err := f.env.GetWorkflowError(); err == nil || !strings.Contains(err.Error(), "continue as new") {
		t.Fatalf("error = %v, want continue-as-new", err)
	}
	if len(f.order) < maxQueueEntriesPerRun || len(f.order) > maxQueueEntriesPerRun+2 {
		t.Errorf("answered %d before continuing; want about %d", len(f.order), maxQueueEntriesPerRun)
	}
}

// Review: an issue whose first attempt went round a batch several times and
// whose next attempt comes alone numbers its steps the batch way too, so no
// step of the run repeats (a StepRun is unique per run, step and attempt).
func TestMergeQueueBatchAttemptsDoNotCollideAcrossAttempts(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	first := batchEntry("gc-1", 3, domain.MergeSquash)
	first.Passes, first.BranchSHA = 3, cand("gc-1", 3) // went round three batches
	revert := batchEntry("gc-9", 3, domain.MergeSquash)
	revert.Revert = true // ends the batch, so the next attempt of gc-1 is alone
	next := batchEntry("gc-1", 3, domain.MergeSquash)
	next.Attempt = 2
	f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{first, revert, next}})

	seen := map[string]int{}
	for _, s := range f.steps {
		seen[s]++
	}
	for _, s := range []string{"enqueue-update#4", "enqueue-update#11", "enqueue-merge#4", "enqueue-merge#11"} {
		if seen[s] != 1 {
			t.Errorf("step %s started %d times; steps = %v", s, seen[s], f.steps)
		}
	}
}

// Review: an entry whose branch holds a candidate from an earlier pass, and that
// leaves the queue for any reason but a merge or a moved branch, has its branch
// put back to the commit its issue's gates passed, so its coder never continues
// from other entries' changes.
func TestMergeQueueBatchLeavingEntryPutsItsBranchBack(t *testing.T) {
	conflict := func(_ *QueueEntry, _ *queueFixture, g *fakeGit) {
		g.override = func(req activities.BranchUpdateRequest) (activities.BranchUpdateResult, bool) {
			if req.Mode == "" {
				return activities.BranchUpdateResult{Outcome: activities.BranchConflict, BaseSHA: shaM, Conflicts: []string{"a.go"}}, true
			}
			return activities.BranchUpdateResult{}, false
		}
	}
	state := func(s activities.QueueEntryState) func(*QueueEntry, *queueFixture, *fakeGit) {
		return func(_ *QueueEntry, f *queueFixture, _ *fakeGit) {
			f.state = func(activities.IssueRunInput) activities.QueueEntryState { return s }
		}
	}
	tests := []struct {
		name  string
		setup func(*QueueEntry, *queueFixture, *fakeGit)
		kind  string
		reset bool
	}{
		{"conflict", conflict, QueueOutcomeConflict, true},
		{"busy past the passes", func(e *QueueEntry, _ *queueFixture, _ *fakeGit) { e.Passes = maxBatchPasses }, QueueOutcomeBusy, true},
		{"issue left the queue", state(activities.QueueEntryState{Queued: false, ChangeRequest: domain.ChangeRequestOpen}), QueueOutcomeDequeued, true},
		{"change request closed", state(activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestClosed}), QueueOutcomeClosed, true},
		{"update failed", func(_ *QueueEntry, f *queueFixture, _ *fakeGit) {
			f.updateErr = func(req activities.BranchUpdateRequest) error {
				if req.Mode == "" {
					return errors.New("pod failed")
				}
				return nil
			}
		}, QueueOutcomeError, true},
		{"merged on the provider", state(activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestMerged}), QueueOutcomeMerged, false},
		{"nothing of a pass on the branch", func(e *QueueEntry, f *queueFixture, g *fakeGit) {
			e.Passes, e.BranchSHA = 0, ""
			conflict(e, f, g)
		}, QueueOutcomeConflict, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &fakeGit{}
			e := batchEntry("gc-3", 3, domain.MergeSquash)
			e.Passes, e.BranchSHA = 1, cand("gc-3", 1) // holds gc-1 and the red gc-2
			f := newBatchFixture(t, g)
			tt.setup(&e, f, g)
			f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{e}})

			out := f.outcomes["issue-gc-3"]
			if out.Kind != tt.kind || out.Reset != tt.reset {
				t.Errorf("outcome = %+v, want %s with reset %v", out, tt.kind, tt.reset)
			}
			var resets []activities.BranchUpdateRequest
			for _, u := range f.updates {
				if u.Mode == "reset" {
					resets = append(resets, u)
				}
			}
			switch {
			case !tt.reset && len(resets) != 0:
				t.Errorf("resets = %+v", resets)
			case tt.reset && (len(resets) != 1 || resets[0].HeadSHA != cand("gc-3", 1) || resets[0].Start != "head-gc-3"):
				t.Errorf("resets = %+v; want the branch put back at its head from the candidate it holds", resets)
			case tt.reset && out.HeadSHA != "head-gc-3":
				t.Errorf("outcome head = %s, want the commit its gates passed", out.HeadSHA)
			}
		})
	}
}

// A later entry whose merge is refused had a candidate with the entries before
// it: its branch goes back before it is sent to its coder.
func TestMergeQueueBatchRefusedMergePutsTheBranchBack(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.merge = func(_ int, req activities.QueueMergeRequest) activities.QueueMergeResult {
			if req.Issue.IssueKey == "gc-2" {
				return activities.QueueMergeResult{Outcome: activities.QueueRefused, Reason: "branch protection"}
			}
			return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "merge-" + req.Issue.IssueKey}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(2, domain.MergeSquash, "gc-1", "gc-2")})

	out := f.outcomes["issue-gc-2"]
	if out.Kind != QueueOutcomeRefused || !out.Reset || out.HeadSHA != "head-gc-2" {
		t.Errorf("outcome = %+v", out)
	}
	if !slices.ContainsFunc(f.updates, func(u activities.BranchUpdateRequest) bool {
		return u.Mode == "reset" && u.Issue.IssueKey == "gc-2" && u.HeadSHA == "sync-gc-2" && u.Start == "head-gc-2"
	}) {
		t.Errorf("updates = %+v; want gc-2's synced branch put back", f.updates)
	}
}

// Review: a signal the issue's enqueue Activity sent again (it retried) for an
// entry already pending keeps the queue's copy, which knows what earlier
// batches left on the branch; a newer attempt replaces it.
func TestMergeQueueDuplicateEnqueueKeepsTheQueuesCopy(t *testing.T) {
	for _, attempt := range []int{1, 2} {
		t.Run(fmt.Sprintf("attempt %d", attempt), func(t *testing.T) {
			f := newBatchFixture(t, &fakeGit{})
			first := batchEntry("gc-1", 3, domain.MergeSquash)
			first.BatchWait = 10 * time.Minute // the queue waits, taking in signals
			second := batchEntry("gc-2", 3, domain.MergeSquash)
			second.Passes, second.BranchSHA = 2, cand("gc-2", 1)
			again := batchEntry("gc-2", 3, domain.MergeSquash) // as the Activity sends it
			again.Attempt = attempt
			f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueEnqueueSignal, again) }, time.Minute)
			f.env.RegisterDelayedCallback(func() {
				f.env.SignalWorkflow(MergeQueueEnqueueSignal, batchEntry("gc-3", 3, domain.MergeSquash))
			}, 2*time.Minute)
			f.run(t, MergeQueueInput{Repo: "r", Pending: []QueueEntry{first, second}})

			var build *activities.BranchUpdateRequest
			for _, u := range f.updates {
				if u.Issue.IssueKey == "gc-2" && u.Mode == "" {
					build = &u
					break
				}
			}
			if build == nil {
				t.Fatalf("gc-2 was not built; updates = %+v", f.updates)
			}
			if attempt == 1 && (build.HeadSHA != cand("gc-2", 1) || build.Start != "head-gc-2") {
				t.Errorf("build = %+v; want the queue's copy: from its head, leasing the candidate an earlier pass pushed", *build)
			}
			if attempt == 2 && (build.HeadSHA != "head-gc-2" || build.Start != "") {
				t.Errorf("build = %+v; want the newer attempt's copy, whose branch is at its head", *build)
			}
		})
	}
}

// An inconclusive wait for the repo's CI on a synced commit says nothing of the
// commit: the entry goes round again, as when the base moved, rather than back
// to its coder as an error.
func TestMergeQueueBatchInconclusiveSyncCIGoesAgain(t *testing.T) {
	inconclusive := true
	f := newBatchFixture(t, &fakeGit{}, func(f *queueFixture) {
		f.ci = func(req activities.ProviderChecksRequest) activities.GateOutcome {
			if req.HeadSHA == "sync-gc-2" && inconclusive {
				inconclusive = false
				return activities.GateOutcome{StepRunID: req.StepRunID, Inconclusive: true, Summary: "the provider reported no checks"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
	})
	f.run(t, MergeQueueInput{Repo: "r", Pending: batchEntries(2, domain.MergeSquash, "gc-1", "gc-2")})

	for _, o := range f.sent {
		if !o.out.Merged() {
			t.Errorf("%s: %+v", o.target, o.out)
		}
	}
	if !slices.Equal(mergedKeys(f), []string{"gc-1", "gc-2"}) || inconclusive {
		t.Errorf("merged %v, inconclusive wait still pending %v", mergedKeys(f), inconclusive)
	}
}

// M20 (D244): a batch's candidate is new code, so every queue suite runs on it,
// whichever the entry's run checked.
func TestMergeQueueBatchRunsEverySuiteOnEachCandidate(t *testing.T) {
	f := newBatchFixture(t, &fakeGit{})
	entries := batchEntries(2, domain.MergeSquash, "gc-1", "gc-2")
	for i := range entries {
		entries[i].Gates = suitesEntry(entries[i].Issue.IssueKey, 1).Gates
	}
	f.run(t, MergeQueueInput{Repo: "r", Pending: entries})
	if len(f.gates) != 2 || len(mergedKeys(f)) != 2 {
		t.Fatalf("gates %+v, merged %v", f.gates, mergedKeys(f))
	}
	for _, g := range f.gates {
		if gateSuiteNames(g) != "lint,queue-only,web" {
			t.Errorf("gate on %s ran %s", g.CommitSHA, gateSuiteNames(g))
		}
	}
}
