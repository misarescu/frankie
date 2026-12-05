package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// suiteDefinition is a definition whose command gate selects suites by phase.
const suiteDefinition = `
name: suites
version: 1
steps:
  - id: implement
    agent: {role: coder, model: anthropic/claude-opus-5-5}
    timeout: 45m
  - id: checks
    gate: {type: command, suites: {phase: run}, onFail: {goto: implement, maxLoops: 2}}
  - id: open
    action: change-request.open
`

// suitesSnapshot is the suites definition on a snapshot that carries the
// project's suites (M20, D215).
func suitesSnapshot(t *testing.T, suites ...config.Suite) snapshot.Snapshot {
	t.Helper()
	s := loopSnapshot(t, suiteDefinition)
	s.Suites = suites
	return s
}

var projectSuites = []config.Suite{
	{Name: "backend", Run: []string{"go test ./..."}, Paths: []string{"**/*.go"}, Timeout: config.Duration(10 * time.Minute)},
	{Name: "lint", Run: []string{"mise run lint"}},
	{Name: "queue-only", Run: []string{"slow"}, Phases: []string{config.PhaseQueue}},
	{Name: "web", Run: []string{"bun test"}, Paths: []string{"web/**"}},
}

func suiteNames(runs []activities.SuiteRun) string {
	var out []string
	for _, r := range runs {
		n := r.Name
		if r.Skip != "" {
			n += "(skipped)"
		}
		out = append(out, n)
	}
	return strings.Join(out, " ")
}

// M20 (D243): a gate that selects suites sends the suites of its phase, filtered
// by the change's paths, to RunGate; the change is compared from the run's base
// to the pushed head.
func TestInterpretSuiteGateSelectsAndFilters(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.filter = func(req activities.SuiteFilterRequest) []activities.SuiteRun {
			var out []activities.SuiteRun
			for _, s := range req.Repos[0].Suites {
				r := activities.SuiteRun{Name: s.Name, Repo: req.Repos[0].Repo, Commands: s.Run, Timeout: time.Duration(s.Timeout)}
				if s.Name == "web" {
					r.Skip = activities.SkipNoMatchingPaths
				}
				out = append(out, r)
			}
			return out
		}
	})
	if out := f.run(t, suitesSnapshot(t, projectSuites...)); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.suiteFilters) != 1 || len(f.suiteFilters[0].Repos) != 1 {
		t.Fatalf("filter requests = %+v", f.suiteFilters)
	}
	scope := f.suiteFilters[0].Repos[0]
	if scope.Repo != testInput.Repo || scope.BaseSHA != "base" || scope.HeadSHA != "sha1" {
		t.Errorf("scope = %+v, want the issue's repository, from the snapshot's base to the pushed head", scope)
	}
	var selected []string
	for _, s := range scope.Suites {
		selected = append(selected, s.Name)
	}
	if !slices.Equal(selected, []string{"backend", "lint", "web"}) {
		t.Errorf("selected = %v, want the run phase's suites, not the queue's", selected)
	}
	if len(f.gates) != 1 {
		t.Fatalf("gates = %+v", f.gates)
	}
	g := f.gates[0]
	if suiteNames(g.Suites) != "backend lint web(skipped)" || len(g.Commands) != 0 || g.Suites[0].Timeout != 10*time.Minute || g.Suites[2].Skip == "" {
		t.Errorf("gate request = %+v", g)
	}
}

// A gate whose suites the change skipped entirely still runs the gate step, so
// the skipped suites are recorded; the gate passes.
func TestInterpretSuiteGateWithEverySuiteSkippedStillRuns(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.filter = func(req activities.SuiteFilterRequest) []activities.SuiteRun {
			var out []activities.SuiteRun
			for _, s := range req.Repos[0].Suites {
				out = append(out, activities.SuiteRun{Name: s.Name, Repo: req.Repos[0].Repo, Commands: s.Run, Skip: activities.SkipNoMatchingPaths})
			}
			return out
		}
	})
	if out := f.run(t, suitesSnapshot(t, projectSuites[0], projectSuites[3])); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 open/1" {
		t.Errorf("steps = %s: the gate step runs and is recorded", got)
	}
	if len(f.gates) != 1 || suiteNames(f.gates[0].Suites) != "backend(skipped) web(skipped)" {
		t.Errorf("gates = %+v", f.gates)
	}
}

// A snapshot taken before suites existed has none: the gate runs the commands
// every gate ran then, and nothing asks for the change's paths.
func TestInterpretSuiteGateOnASnapshotWithoutSuitesRunsTheLegacyCommands(t *testing.T) {
	f := newInterpretFixture(t)
	if out := f.run(t, loopSnapshot(t, suiteDefinition)); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.suiteFilters) != 0 || len(f.gates) != 1 || len(f.gates[0].Suites) != 0 || len(f.gates[0].Commands) != 0 {
		t.Errorf("filters %+v, gates %+v: want the gate to carry no suites, for the activity's default commands", f.suiteFilters, f.gates)
	}
}

// A gate that cannot select what it names fails the run before it starts.
func TestInterpretSuiteGateFailsWhenItSelectsNothing(t *testing.T) {
	for _, tt := range []struct {
		name   string
		def    string
		suites []config.Suite
		want   string
	}{
		{"no suite in the phase", suiteDefinition, []config.Suite{{Name: "slow", Run: []string{"x"}, Phases: []string{config.PhaseQueue}}}, "selects no suite"},
		{"a name the project lacks", strings.Replace(suiteDefinition, "{phase: run}", "{names: [lint, ghost]}", 1), []config.Suite{{Name: "lint", Run: []string{"x"}}}, "ghost"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newInterpretFixture(t)
			snap := loopSnapshot(t, tt.def)
			snap.Suites = tt.suites
			out := f.run(t, snap)
			if out.Succeeded || !strings.Contains(out.Reason, tt.want) || len(f.gates) != 0 || len(f.suiteFilters) != 0 {
				t.Errorf("result %+v, gates %d", out, len(f.gates))
			}
		})
	}
}

// Across several repositories each suite runs in its own repository, the
// primary's by default; the change is compared in each repository from its own
// base, and a suite whose repositories the run did not change is skipped.
func TestInterpretSuiteGateAcrossRepositories(t *testing.T) {
	f := newMultiFixture(t)
	snap := multiSnapshot(t)
	w, err := config.ParseWorkflow([]byte(suiteDefinition))
	if err != nil {
		t.Fatal(err)
	}
	snap.Workflow = w
	snap.Suites = []config.Suite{
		{Name: "api", Run: []string{"go test ./..."}},
		{Name: "both", Run: []string{"t"}, Repos: []string{primaryRepoName, mobileRepoName}},
		{Name: "mobile", Run: []string{"yarn test"}, Repos: []string{mobileRepoName}},
		{Name: "other", Run: []string{"x"}, Repos: []string{"misarescu/Elsewhere"}},
	}
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.suiteFilters) != 1 {
		t.Fatalf("filter requests = %+v", f.suiteFilters)
	}
	var got []string
	for _, r := range f.suiteFilters[0].Repos {
		var names []string
		for _, s := range r.Suites {
			names = append(names, s.Name)
		}
		got = append(got, r.Repo+" "+r.BaseSHA+"..."+r.HeadSHA+" "+strings.Join(names, ","))
	}
	want := []string{primaryRepoName + " base...r0-sha1 api,both", mobileRepoName + " " + mobileSHA + "...r1-sha1 both,mobile"}
	if !slices.Equal(got, want) {
		t.Errorf("scopes = %v\nwant     %v", got, want)
	}
	g := f.gates[0]
	var runs []string
	for _, r := range g.Suites {
		runs = append(runs, r.Name+"@"+r.Repo)
	}
	if !slices.Equal(runs, []string{"api@" + primaryRepoName, "both@" + primaryRepoName, "both@" + mobileRepoName, "mobile@" + mobileRepoName, "other@misarescu/Elsewhere"}) {
		t.Errorf("suite runs = %v", runs)
	}
	last := g.Suites[len(g.Suites)-1]
	if last.Skip != activities.SkipUnchangedRepos {
		t.Errorf("a suite for a repository the run did not change = %+v, want it skipped", last)
	}
}

// suiteMergeDefinition is suiteDefinition ending in the merge queue.
const suiteMergeDefinition = suiteDefinition + `  - id: merge
    action: merge-queue.enqueue
`

func queueSuiteSummary(gate activities.QueueGate) string {
	var out []string
	for _, s := range gate.Suites {
		out = append(out, s.Name+"@"+s.Repo+"="+s.CheckedSHA)
	}
	return strings.Join(out, " ")
}

// suitesSnapshot2 is suitesSnapshot for a definition other than suiteDefinition.
func suitesSnapshot2(t *testing.T, def string, suites ...config.Suite) snapshot.Snapshot {
	t.Helper()
	s := loopSnapshot(t, def)
	s.Suites = suites
	return s
}

// M20 (D244): the merge queue gets every queue-phase suite, each with the head
// the run's gate passed it at; a suite the gate skipped for its paths, or that
// only runs in the queue, has none.
func TestInterpretEnqueueHandsTheQueueSuites(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.filter = func(req activities.SuiteFilterRequest) []activities.SuiteRun {
			var out []activities.SuiteRun
			for _, s := range req.Repos[0].Suites {
				run := activities.SuiteRun{Name: s.Name, Repo: req.Repos[0].Repo, Commands: s.Run, Timeout: time.Duration(s.Timeout)}
				if s.Name == "web" {
					run.Skip = activities.SkipNoMatchingPaths
				}
				out = append(out, run)
			}
			return out
		}
	})
	if out := f.run(t, suitesSnapshot2(t, suiteMergeDefinition, projectSuites...)); !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.enqueued) != 1 || len(f.enqueued[0].Gates) != 1 {
		t.Fatalf("enqueued = %+v", f.enqueued)
	}
	g := f.enqueued[0].Gates[0]
	repo := testInput.Repo
	want := "backend@" + repo + "=sha1 lint@" + repo + "=sha1 queue-only@" + repo + "= web@" + repo + "="
	if got := queueSuiteSummary(g); got != want || len(g.Commands) != 0 {
		t.Errorf("queue gate suites = %s\nwant %s (commands %v)", got, want, g.Commands)
	}
	if g.Suites[0].Timeout != 10*time.Minute || !slices.Equal(g.Suites[0].Commands, []string{"go test ./..."}) {
		t.Errorf("queue suite = %+v", g.Suites[0])
	}
}

// The head a suite is recorded at is the one of the gate that passed it: a
// gate that failed and looped back records nothing, the next pass its head.
func TestInterpretQueueSuitesAreCheckedAtTheLastPassingHead(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: req.CommitSHA != "sha1", Summary: "x"}
		}
	})
	if out := f.run(t, suitesSnapshot2(t, suiteMergeDefinition, projectSuites[1])); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := queueSuiteSummary(f.enqueued[0].Gates[0]); got != "lint@"+testInput.Repo+"=sha2" {
		t.Errorf("queue suites = %s, want lint checked at the second head", got)
	}
}

// A gate that selects by tag hands the queue those of its suites that are in the
// queue phase, and a gate none of whose suites is has no queue gate.
func TestInterpretQueueSuitesOfATagGate(t *testing.T) {
	def := strings.Replace(suiteMergeDefinition, "{phase: run}", "{tags: [test]}", 1)
	suites := []config.Suite{
		{Name: "unit", Run: []string{"go test"}, Tags: []string{"test"}},
		{Name: "slow", Run: []string{"go test -tags slow"}, Tags: []string{"test"}, Phases: []string{config.PhaseRun}},
		{Name: "lint", Run: []string{"mise run lint"}, Tags: []string{"lint"}},
	}
	f := newInterpretFixture(t)
	if out := f.run(t, suitesSnapshot2(t, def, suites...)); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := queueSuiteSummary(f.enqueued[0].Gates[0]); got != "unit@"+testInput.Repo+"=sha1" {
		t.Errorf("queue suites = %s", got)
	}

	f = newInterpretFixture(t)
	if out := f.run(t, suitesSnapshot2(t, def, suites[1])); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.enqueued[0].Gates) != 0 {
		t.Errorf("queue gates = %+v, want none: the gate's suite does not run in the queue", f.enqueued[0].Gates)
	}
}

// Across several repositories the queue of each gets the suites of its own,
// checked at the head its repository's gate passed them at.
func TestInterpretQueueSuitesAcrossRepositories(t *testing.T) {
	f := newMultiFixture(t)
	snap := multiSnapshot(t)
	snap.Suites = []config.Suite{
		{Name: "api", Run: []string{"go test ./..."}},
		{Name: "mobile", Run: []string{"yarn test"}, Repos: []string{mobileRepoName}},
	}
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if len(f.enqueued) != 2 {
		t.Fatalf("enqueued = %+v", f.enqueued)
	}
	want := "api@" + primaryRepoName + "=r0-sha1 mobile@" + mobileRepoName + "=r1-sha1"
	for _, e := range f.enqueued {
		if got := queueSuiteSummary(e.Gates[0]); got != want {
			t.Errorf("queue suites = %s\nwant %s", got, want)
		}
	}
}
