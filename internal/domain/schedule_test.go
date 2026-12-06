package domain

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// schedFixture: epic e (requested) > story s > {a, b}, and e > c.
// b waits for a; c waits for a. Another root task o is not requested.
type schedFixture struct {
	byKey map[string]*SchedIssue
	order []string
	deps  []Dependency
}

func newSchedFixture() *schedFixture {
	f := &schedFixture{byKey: map[string]*SchedIssue{}}
	add := func(key string, typ IssueType, parent string) {
		is := &SchedIssue{ID: uuid.New(), Key: key, Type: typ, Status: IssueReady, Number: len(f.order) + 1}
		if parent != "" {
			is.ParentID = &f.byKey[parent].ID
		}
		f.byKey[key] = is
		f.order = append(f.order, key)
	}
	add("e", IssueEpic, "")
	add("s", IssueStory, "e")
	add("a", IssueTask, "s")
	add("b", IssueTask, "s")
	add("c", IssueTask, "e")
	add("o", IssueTask, "")
	f.byKey["e"].Requested = true
	f.dep("b", "a")
	f.dep("c", "a")
	return f
}

func (f *schedFixture) dep(from, to string) {
	f.deps = append(f.deps, Dependency{IssueID: f.byKey[from].ID, DependsOnID: f.byKey[to].ID})
}

func (f *schedFixture) plan(limit int) SchedulePlan {
	issues := make([]SchedIssue, len(f.order))
	for i, k := range f.order {
		issues[i] = *f.byKey[k]
	}
	return PlanSchedule(issues, f.deps, limit)
}

func startKeys(p SchedulePlan) string {
	var keys []string
	for _, is := range p.Start {
		keys = append(keys, is.Key)
	}
	return strings.Join(keys, ",")
}

func waitReason(p SchedulePlan, key string) string {
	for _, w := range p.Waiting {
		if w.Key == key {
			return w.Reason
		}
	}
	return ""
}

// M5 done-when: starting an epic runs its tasks in dependency order, and in
// parallel where independent, within the concurrency limit.
func TestPlanScheduleRunsAnEpicInDependencyOrder(t *testing.T) {
	f := newSchedFixture()

	// Only a can start: b and c wait for it; the epic and story never run; o was not asked for.
	p := f.plan(2)
	if got := startKeys(p); got != "a" {
		t.Fatalf("start = %q, want a", got)
	}
	if r := waitReason(p, "b"); r != "waits for a" {
		t.Errorf("b waits because %q", r)
	}
	if waitReason(p, "o") != "" || waitReason(p, "e") != "" || waitReason(p, "s") != "" {
		t.Errorf("waiting = %+v; unrequested issues and parents are not listed", p.Waiting)
	}

	// a runs, then waits for a person to merge: b and c still wait.
	f.byKey["a"].Status, f.byKey["a"].Busy = IssueRunning, true
	if got := startKeys(f.plan(2)); got != "" {
		t.Fatalf("start while a runs = %q", got)
	}
	f.byKey["a"].Status, f.byKey["a"].Busy = IssueAwaitingHuman, false
	if got := startKeys(f.plan(2)); got != "" {
		t.Fatalf("start before a is merged = %q", got)
	}

	// a merged: b and c are independent and both start with two slots.
	f.byKey["a"].Status = IssueMerged
	if got := startKeys(f.plan(2)); got != "b,c" {
		t.Fatalf("start with 2 slots = %q, want b,c", got)
	}
	// With one slot (the concrete profile) they go one at a time, by number.
	p = f.plan(1)
	if got := startKeys(p); got != "b" {
		t.Fatalf("start with 1 slot = %q, want b", got)
	}
	if r := waitReason(p, "c"); !strings.Contains(r, "no free slot") {
		t.Errorf("c waits because %q", r)
	}
}

func TestPlanScheduleCountsBusySlots(t *testing.T) {
	f := newSchedFixture()
	f.byKey["a"].Status = IssueMerged
	f.byKey["o"].Busy, f.byKey["o"].Status = true, IssueRunning // some other issue's run holds a slot
	if got := startKeys(f.plan(2)); got != "b" {
		t.Fatalf("start = %q, want only b", got)
	}
	if got := startKeys(f.plan(1)); got != "" {
		t.Fatalf("start = %q, want nothing: the slot is taken", got)
	}
}

// Priority first, then number.
func TestPlanScheduleOrder(t *testing.T) {
	f := newSchedFixture()
	f.byKey["a"].Status = IssueMerged
	f.byKey["c"].Priority = 5
	if got := startKeys(f.plan(1)); got != "c" {
		t.Fatalf("start = %q, want the higher priority c", got)
	}
}

// A dependency on, or of, a parent applies to everything under it.
func TestPlanScheduleInheritedDependencies(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["o"].Requested = true
	f.dep("s", "o") // the story waits for o: so do a and b
	f.dep("o", "c") // o waits for c, a task directly under the epic

	if got := startKeys(f.plan(5)); got != "c" {
		t.Fatalf("start = %q, want c only", got)
	}
	f.byKey["c"].Status = IssueMerged
	if got := startKeys(f.plan(5)); got != "o" {
		t.Fatalf("start = %q, want o", got)
	}
	f.byKey["o"].Status = IssueMerged
	if got := startKeys(f.plan(5)); got != "a,b" {
		t.Fatalf("start = %q, want a,b", got)
	}
}

// A parent is done once its children are; canceled children do not hold it back.
func TestPlanScheduleWaitsForWholeParents(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["o"].Requested = true
	f.dep("o", "s")
	f.byKey["a"].Status = IssueMerged
	f.byKey["e"].Requested = false
	if r := waitReason(f.plan(5), "o"); r != "waits for s" {
		t.Fatalf("o waits because %q, want s (b is not merged)", r)
	}
	f.byKey["b"].Status = IssueCanceled
	if got := startKeys(f.plan(5)); got != "o" {
		t.Fatalf("start = %q, want o once s's other child is canceled", got)
	}
}

// Requested issues that are not ready wait with the reason; finished ones are left out.
func TestPlanScheduleNotReady(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["a"].Status = IssueRefining
	f.byKey["b"].Status = IssueFailed
	f.byKey["c"].Status = IssueMerged
	p := f.plan(5)
	if startKeys(p) != "" {
		t.Fatalf("start = %q", startKeys(p))
	}
	if r := waitReason(p, "a"); r != "the refiner is writing its spec" {
		t.Errorf("a waits because %q", r)
	}
	if r := waitReason(p, "b"); !strings.Contains(r, "retry") {
		t.Errorf("b waits because %q", r)
	}
	if waitReason(p, "c") != "" {
		t.Error("a merged issue is not waiting")
	}
}

func TestRunnable(t *testing.T) {
	for _, typ := range []IssueType{IssueEpic, IssueStory, IssueTask, IssueGeneric, IssueBug} {
		if Runnable(SchedIssue{Type: typ}, true) {
			t.Errorf("a parent of type %s runs: parents only group their children", typ)
		}
		if !Runnable(SchedIssue{Type: typ}, false) {
			t.Errorf("a leaf of type %s does not run: structure decides, not the type label (D214)", typ)
		}
	}
}

// D64, D66: a requested draft becomes ready when its spec needs no approval; one
// that needs approval is refined first, taking a slot but waiting for no
// dependency; a refined spec waits for a person; a rejection holds the draft.
func TestPlanScheduleSpecApproval(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	for _, k := range []string{"a", "b", "c", "o"} {
		f.byKey[k].Status = IssueDraft
	}
	f.byKey["b"].NeedsApproval = true
	f.byKey["c"].NeedsApproval, f.byKey["c"].SpecRejected = true, true
	f.byKey["o"].NeedsApproval = true // not requested: nobody asked to refine it
	f.dep("b", "o")                   // the refiner does not wait for it

	keys := func(is []SchedIssue) string {
		var out []string
		for _, x := range is {
			out = append(out, x.Key)
		}
		return strings.Join(out, ",")
	}
	p := f.plan(5)
	if keys(p.MakeReady) != "a" || startKeys(p) != "a" {
		t.Errorf("make ready %q, start %q; want a for both", keys(p.MakeReady), startKeys(p))
	}
	if keys(p.Refine) != "b" || len(p.AwaitingApproval) != 0 {
		t.Errorf("refine %q, awaiting %q; want b refined despite its dependency", keys(p.Refine), keys(p.AwaitingApproval))
	}
	if r := waitReason(p, "c"); !strings.Contains(r, "rejected") {
		t.Errorf("c waits because %q", r)
	}
	// One slot: refining b and starting a compete, by number.
	if p := f.plan(1); startKeys(p) != "a" || len(p.Refine) != 0 || !strings.Contains(waitReason(p, "b"), "no free slot") {
		t.Errorf("one slot: start %q, refine %q, b waits %q", startKeys(p), keys(p.Refine), waitReason(p, "b"))
	}

	// The refiner returned a spec: it waits for a person.
	f.byKey["b"].Status, f.byKey["b"].HasProposal = IssueRefining, true
	p = f.plan(5)
	if keys(p.AwaitingApproval) != "b" || waitReason(p, "b") != "spec waits for approval" || len(p.Refine) != 0 {
		t.Errorf("awaiting %q (%q), refine %q", keys(p.AwaitingApproval), waitReason(p, "b"), keys(p.Refine))
	}

	// A draft made ready still waits for its dependencies before it starts.
	f.dep("a", "o")
	p = f.plan(5)
	if keys(p.MakeReady) != "a" || startKeys(p) != "" || waitReason(p, "a") != "waits for o" {
		t.Errorf("make ready %q, start %q, a waits %q", keys(p.MakeReady), startKeys(p), waitReason(p, "a"))
	}
}

// depMode adds a dependency of a given mode to the fixture.
func (f *schedFixture) depMode(from, to string, mode DependencyMode) {
	f.deps = append(f.deps, Dependency{IssueID: f.byKey[from].ID, DependsOnID: f.byKey[to].ID, Mode: mode})
}

// D191, D199: a `together` dependency never holds the start. The two sub-issues
// run side by side and merge as one change set once both are green.
func TestPlanScheduleStartsTogetherMembersAtOnce(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.depMode("b", "a", DependencyTogether)
	p := f.plan(5)
	if got := startKeys(p); got != "a,b,c" {
		t.Fatalf("start = %q, want a,b,c: b does not wait for a", got)
	}
	if r := waitReason(p, "b"); r != "" {
		t.Errorf("b waits because %q", r)
	}
	// Still no more than the slots allow.
	if got := startKeys(f.plan(2)); got != "a,b" {
		t.Fatalf("start with two slots = %q, want a,b", got)
	}
}

// D191, D199: a `released` dependency waits for the release, not for the merge.
// The merge counts as the release only where no release will carry the change.
func TestPlanScheduleWaitsForTheReleaseOfAReleasedDependency(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.depMode("b", "a", DependencyReleased)

	for _, c := range []struct {
		name    string
		status  IssueStatus
		notNeed bool
		starts  bool
	}{
		{"ready", IssueReady, false, false},
		{"running", IssueRunning, false, false},
		{"merged", IssueMerged, false, false},
		{"merged, no release needed", IssueMerged, true, true},
		{"released", IssueReleased, false, true},
		{"done without a change (M21, D271)", IssueDone, false, true},
		{"not merged, no release needed", IssueQueued, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.byKey["a"].Status, f.byKey["a"].ReleaseNotNeeded = c.status, c.notNeed
			p := f.plan(5)
			started := strings.Contains(","+startKeys(p)+",", ",b,")
			if started != c.starts {
				t.Fatalf("b started = %v, want %v (plan %+v)", started, c.starts, p)
			}
			if !c.starts {
				if r := waitReason(p, "b"); r != "waits for a to be released" {
					t.Errorf("b waits because %q", r)
				}
			}
		})
	}
}

// A mode applies to a dependency on a parent as to one on a leaf, and a parent is
// released once its children are.
func TestPlanScheduleAppliesModesToWholeParents(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["o"].Requested = true
	f.depMode("o", "s", DependencyReleased) // o waits for the release of the story s = {a, b}
	f.byKey["a"].Status, f.byKey["b"].Status = IssueReleased, IssueMerged
	if r := waitReason(f.plan(5), "o"); r != "waits for s to be released" {
		t.Fatalf("o waits because %q, want the story s: b is merged, not released", r)
	}
	f.byKey["b"].Status = IssueReleased
	if got := startKeys(f.plan(5)); !strings.Contains(","+got+",", ",o,") {
		t.Fatalf("start = %q, want o once both children are released", got)
	}
}

// The three modes mix on one issue: it waits for what blocks it and for the
// release, and not for its partner.
func TestPlanScheduleMixesModes(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["o"].Requested = true
	f.depMode("b", "a", DependencyReleased)
	f.depMode("b", "c", DependencyTogether)
	f.depMode("b", "o", DependencyBlocks)
	f.byKey["o"].Status = IssueMerged
	f.byKey["a"].Status = IssueMerged
	if r := waitReason(f.plan(5), "b"); r != "waits for a to be released" {
		t.Fatalf("b waits because %q, want a's release (c, its partner, is not waited for)", r)
	}
	f.byKey["a"].Status = IssueReleased
	if got := startKeys(f.plan(5)); !strings.Contains(","+got+",", ",b,") {
		t.Fatalf("start = %q, want b", got)
	}
}

// D226: a stopped issue does not start again under its requested epic until
// someone starts it; the others still do.
func TestPlanScheduleLeavesAStoppedIssue(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["a"].Stopped = true
	p := f.plan(5)
	if got := startKeys(p); got != "b,c" {
		t.Fatalf("start = %q, want b,c", got)
	}
	if r := waitReason(p, "a"); !strings.Contains(r, "stopped") {
		t.Errorf("a waits because %q", r)
	}
}

// M21 (D274): an issue whose plan waits for a decision is a parent waiting for
// its sub-issues; it is not started again, though its start request stands.
func TestPlanScheduleLeavesAnIssueWhosePlanWaits(t *testing.T) {
	f := newSchedFixture()
	f.deps = nil
	f.byKey["a"].PlanWaiting = true
	p := f.plan(5)
	if got := startKeys(p); got != "b,c" {
		t.Fatalf("start = %q, want b,c", got)
	}
	if r := waitReason(p, "a"); !strings.Contains(r, "plan waits") {
		t.Errorf("a waits because %q", r)
	}
}

func triageKeys(p SchedulePlan) string {
	var keys []string
	for _, is := range p.Triage {
		keys = append(keys, is.Key)
	}
	return strings.Join(keys, ",")
}

// M21 (D270): an issue that would start and needs triage goes to the Triage
// list instead, taking a slot; one with a decision, a label that names its
// workflow or a project without triage starts as before.
func TestPlanScheduleTriage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		labelled     bool
		state        TriageState
		start, tri   string
		waits        string
		slotsForSome int
	}{
		{name: "off", mode: TriageOff, start: "a", slotsForSome: 5},
		{name: "mode never synced", mode: "", start: "a", slotsForSome: 5},
		{name: "auto", mode: TriageAuto, tri: "a", slotsForSome: 5},
		{name: "confirm", mode: TriageConfirm, tri: "a", slotsForSome: 5},
		{name: "a label skips triage", mode: TriageConfirm, labelled: true, start: "a", slotsForSome: 5},
		{name: "a picked workflow starts", mode: TriageAuto, state: TriagePicked, start: "a", slotsForSome: 5},
		{name: "a confirmed one starts", mode: TriageConfirm, state: TriageConfirmed, start: "a", slotsForSome: 5},
		{name: "an overridden one starts", mode: TriageConfirm, state: TriageOverridden, start: "a", slotsForSome: 5},
		{name: "a failed triage starts the issue", mode: TriageAuto, state: TriageFailed, start: "a", slotsForSome: 5},
		{name: "a decision stays when the mode is turned off", mode: TriageOff, state: TriagePicked, start: "a", slotsForSome: 5},
		{name: "awaiting a person", mode: TriageConfirm, state: TriageAwaiting, waits: "confirm", slotsForSome: 5},
		{name: "running", mode: TriageAuto, state: TriageRunning, waits: "triage", slotsForSome: 5},
		{name: "no free slot", mode: TriageAuto, waits: "no free slot", slotsForSome: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSchedFixture()
			f.deps = nil
			a := f.byKey["a"]
			a.TriageMode, a.TriageLabelled, a.TriageState = tc.mode, tc.labelled, tc.state
			p := f.plan(tc.slotsForSome)
			// b and c have no triage: they start whenever a slot is free.
			wantStart := tc.start
			if tc.slotsForSome > 0 {
				wantStart = strings.TrimPrefix(wantStart+",b,c", ",")
			} else {
				wantStart = ""
			}
			if got := startKeys(p); got != wantStart {
				t.Errorf("start = %q, want %q", got, wantStart)
			}
			if got := triageKeys(p); got != tc.tri {
				t.Errorf("triage = %q, want %q", got, tc.tri)
			}
			if tc.waits != "" && !strings.Contains(waitReason(p, "a"), tc.waits) {
				t.Errorf("a waits because %q, want it to mention %q", waitReason(p, "a"), tc.waits)
			}
		})
	}
}

// M21 (D270): triage waits for the issue's dependencies like a start does, and
// a running triage holds its slot.
func TestPlanScheduleTriageWaitsForDependenciesAndHoldsASlot(t *testing.T) {
	f := newSchedFixture()
	f.byKey["b"].TriageMode = TriageAuto // b waits for a
	p := f.plan(5)
	if got := triageKeys(p); got != "" || waitReason(p, "b") != "waits for a" {
		t.Errorf("triage = %q, b waits %q: a dependent is triaged once it can start", got, waitReason(p, "b"))
	}
	f = newSchedFixture()
	f.deps = nil
	f.byKey["a"].TriageMode, f.byKey["a"].TriageState, f.byKey["a"].Busy = TriageAuto, TriageRunning, true
	p = f.plan(2)
	if got := startKeys(p); got != "b" {
		t.Errorf("start = %q: the running triage holds one of two slots", got)
	}
}

// M21 (D271): an issue done without a change is finished for a `blocks`
// dependency, and a finished issue is never started again.
func TestPlanScheduleTreatsDoneAsFinished(t *testing.T) {
	f := newSchedFixture()
	f.byKey["a"].Status = IssueDone
	if got := startKeys(f.plan(2)); got != "b,c" {
		t.Fatalf("start after a is done = %q, want b,c", got)
	}
	f = newSchedFixture()
	f.byKey["e"].Requested, f.byKey["o"].Requested = false, true
	f.byKey["o"].Status = IssueDone
	if p := f.plan(2); startKeys(p) != "" || waitReason(p, "o") != "" {
		t.Fatalf("a done issue was planned: %+v", p)
	}
}
