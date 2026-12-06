package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

const perfDefinition = `
name: perf-test
version: 1
steps:
  - id: implement
    agent: {role: coder}
  - id: benchmark
    gate: {type: benchmark, suite: bench, runs: 8, metric: latency, better: lower, minGain: 3%, timeout: 40m, onFail: {goto: implement, maxLoops: 2}}
  - id: open
    action: change-request.open
`

func perfSnapshot(t *testing.T, suites ...config.Suite) snapshot.Snapshot {
	t.Helper()
	w, err := config.ParseWorkflow([]byte(perfDefinition))
	if err != nil {
		t.Fatal(err)
	}
	if len(suites) == 0 {
		suites = []config.Suite{{Name: "bench", Run: []string{"mise run bench", "echo done"}, Phases: []string{}, Services: []string{"postgres"}}}
	}
	return snapshot.Snapshot{Workflow: w, BaseSHA: "base", Suites: suites, Roles: map[string]config.Role{"coder": {Name: "coder", Version: 1, SystemPrompt: "code"}}}
}

// M21 (D272): the benchmark gate measures the last pushed commit against the
// commit the run started from, with the gate's settings and the suite's
// commands, and a pass goes on.
func TestInterpretBenchmarkGateM21(t *testing.T) {
	f := newInterpretFixture(t)
	out := f.run(t, perfSnapshot(t))
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 benchmark/1 open/1" {
		t.Errorf("steps = %s", got)
	}
	if len(f.benchmarked) != 1 {
		t.Fatalf("benchmark requests = %+v", f.benchmarked)
	}
	want := activities.BenchmarkRequest{RunID: testRun.RunID, StepRunID: "sr-benchmark-1", StepID: "benchmark", Branch: testRun.Branch, CommitSHA: "sha1", BaseSHA: "base",
		Suite: "bench", Commands: []string{"mise run bench", "echo done"}, Services: []string{"postgres"}, Runs: 8, Metric: "latency", Better: "lower", MinGain: 3, Timeout: 40 * time.Minute}
	got := f.benchmarked[0]
	if got.RunID != want.RunID || got.StepRunID != want.StepRunID || got.Branch != want.Branch || got.CommitSHA != want.CommitSHA || got.BaseSHA != want.BaseSHA ||
		got.Suite != want.Suite || strings.Join(got.Commands, "|") != strings.Join(want.Commands, "|") || strings.Join(got.Services, "|") != "postgres" ||
		got.Runs != want.Runs || got.Metric != want.Metric || got.Better != want.Better || got.MinGain != want.MinGain || got.Timeout != want.Timeout {
		t.Errorf("request = %+v\nwant     %+v", got, want)
	}
}

// A change that does not beat the base goes back to the coder with the numbers;
// a better one on the second try goes on. When the loops run out, the gate
// escalates like any other (here: the run fails for want of a person).
func TestInterpretBenchmarkGateLoopsBackM21(t *testing.T) {
	f := newInterpretFixture(t)
	f.benchmark = func(req activities.BenchmarkRequest) activities.GateOutcome {
		if req.CommitSHA == "sha1" {
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "bench: gain 1.00% is below the minimum 3.00%",
				Feedback: "Base samples: [100]. Your samples: [99]. Gain 1.00%."}
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "bench: gain 9.00% is past noise"}
	}
	out := f.run(t, perfSnapshot(t))
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 benchmark/1 implement/2 benchmark/2 open/1" {
		t.Errorf("steps = %s", got)
	}
	if fb := f.sessions[1].Step.Feedback; !strings.Contains(fb, "`benchmark` check failed") || !strings.Contains(fb, "gain 1.00% is below the minimum") || !strings.Contains(fb, "Base samples: [100]") {
		t.Errorf("the coder's feedback = %q", fb)
	}
	if f.benchmarked[1].CommitSHA != "sha2" || f.benchmarked[1].BaseSHA != "base" {
		t.Errorf("the second request = %+v: it measures the new commit against the same base", f.benchmarked[1])
	}
}

// A suite that cannot be compared (the base is broken) is not the coder's fault:
// the run fails instead of looping.
func TestInterpretBenchmarkGateInconclusiveM21(t *testing.T) {
	f := newInterpretFixture(t)
	f.benchmark = func(req activities.BenchmarkRequest) activities.GateOutcome {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "the suite bench exited 2 on the base, run 1", Inconclusive: true}
	}
	out := f.run(t, perfSnapshot(t))
	if out.Succeeded || !strings.Contains(out.Reason, "gate inconclusive: the suite bench exited 2 on the base") {
		t.Errorf("result = %+v", out)
	}
	if len(f.sessions) != 1 {
		t.Errorf("sessions = %d, want no loop back", len(f.sessions))
	}
}

// A suite the snapshot lacks, or a snapshot with no base commit, fails the run
// before a pod is started. (A gate before any push cannot be reached: an agent
// step that pushes nothing fails the run first.)
func TestInterpretBenchmarkGateRefusalsM21(t *testing.T) {
	t.Run("a suite the project lacks", func(t *testing.T) {
		f := newInterpretFixture(t)
		out := f.run(t, perfSnapshot(t, config.Suite{Name: "lint", Run: []string{"x"}}))
		if out.Succeeded || !strings.Contains(out.Reason, "bench") || len(f.benchmarked) != 0 {
			t.Errorf("result = %+v, requests = %+v", out, f.benchmarked)
		}
	})
	t.Run("a snapshot with no base commit", func(t *testing.T) {
		f := newInterpretFixture(t)
		snap := perfSnapshot(t)
		snap.BaseSHA = ""
		out := f.run(t, snap)
		if out.Succeeded || !strings.Contains(out.Reason, "no base commit") || len(f.benchmarked) != 0 {
			t.Errorf("result = %+v, requests = %+v", out, f.benchmarked)
		}
	})
}

// With no timeout of its own the gate takes the suite's for every run of both sides.
func TestInterpretBenchmarkGateTimeoutFromTheSuiteM21(t *testing.T) {
	f := newInterpretFixture(t)
	snap := perfSnapshot(t, config.Suite{Name: "bench", Run: []string{"x"}, Timeout: config.Duration(5 * time.Minute)})
	snap.Workflow.Steps[1].Gate.Timeout = 0
	f.run(t, snap)
	if len(f.benchmarked) != 1 || f.benchmarked[0].Timeout != 5*time.Minute*16 {
		t.Errorf("requests = %+v, want a timeout of 16 runs of 5m", f.benchmarked)
	}
}
