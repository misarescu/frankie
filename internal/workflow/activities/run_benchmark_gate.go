package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/store"
)

// BenchmarkRequest is one execution of a benchmark gate (M21, D272): the suite's
// commands, run Runs times each on the commit under test and on its base.
type BenchmarkRequest struct {
	RunID     string
	StepRunID string
	StepID    string
	Branch    string
	CommitSHA string
	// BaseSHA is the commit the run started from, the change's base.
	BaseSHA  string
	Suite    string
	Commands []string
	// Services are the project's services the suite needs; nil is all of them.
	Services []string
	Runs     int
	// Metric is the metric to compare; empty is the first the suite prints.
	Metric  string
	Better  domain.Better
	MinGain float64
	// Timeout bounds the whole pod; 0 is the platform's gate deadline.
	Timeout time.Duration
}

// benchmarkLogLines is how much of a failing run's output the script prints.
const benchmarkLogLines = 40

// RunBenchmarkGate runs a benchmark gate: one fresh pod at the pushed commit,
// with the base checked out beside it, runs the suite's commands for the base
// and the head alternately, Runs times each, and the control plane compares
// the METRIC samples they printed (invariant 2: the agent's own measurements
// are never evidence). The change is kept when its median beats the base's by
// MinGain percent and a one-sided Mann-Whitney test says it is not noise
// (domain.CompareSamples). It records a benchmark gate result with the samples
// and ends the StepRun. Idempotent: a retry of a finished gate reports what it
// recorded.
func (a *Activities) RunBenchmarkGate(ctx context.Context, in IssueRunInput, req BenchmarkRequest) (GateOutcome, error) {
	id, err := uuid.Parse(req.StepRunID)
	if err != nil {
		return GateOutcome{}, temporal.NewNonRetryableApplicationError("bad step run id", "input", err)
	}
	if len(req.Commands) == 0 || req.Runs < 1 {
		return GateOutcome{}, temporal.NewNonRetryableApplicationError("a benchmark needs the suite's commands and at least one run", "input", nil)
	}
	step, err := a.Store.GetStepRun(ctx, id)
	if err != nil {
		return GateOutcome{}, err
	}
	if step.Status.Terminal() {
		return a.recordedBenchmark(ctx, step)
	}
	if _, err := a.Store.SetStepRunCommit(ctx, id, req.CommitSHA); err != nil {
		return GateOutcome{}, err
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecPending, domain.ExecRunning); err != nil && step.Status != domain.ExecRunning {
		return GateOutcome{}, err
	}

	script := benchmarkScript(sandbox.GateBaseDir, sandbox.GateRepoDir, "/workspace/bench", req.Commands, req.Runs, req.Metric)
	rg, err := a.gateInRepo(ctx, in, step, GateRequest{
		RunID: req.RunID, StepRunID: req.StepRunID, StepID: req.StepID, Commands: []string{script}, Timeout: req.Timeout,
		Branch: req.Branch, CommitSHA: req.CommitSHA, BaseSHA: req.BaseSHA,
		Suites: []SuiteRun{{Name: req.Suite, Repo: in.Repo, Services: req.Services}},
	}, "", true, true)
	if err != nil {
		return GateOutcome{}, err
	}

	d := domain.BenchmarkDetails{Suite: req.Suite, Metric: req.Metric, Better: req.Better, MinGain: req.MinGain, Runs: req.Runs,
		BaseSHA: req.BaseSHA, HeadSHA: req.CommitSHA, Image: rg.details.Image}
	judgeBenchmark(&d, rg.details)

	verdict, status := domain.GateFail, domain.ExecFailed
	if d.Passed() {
		verdict, status = domain.GatePass, domain.ExecSucceeded
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return GateOutcome{}, fmt.Errorf("encode benchmark details: %w", err)
	}
	if _, err := a.Store.RecordGateResult(ctx, store.NewGateResult{StepRunID: id, Type: domain.GateBenchmark, Policy: domain.GateBlocking,
		Verdict: verdict, Details: raw}); err != nil {
		return GateOutcome{}, err
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecRunning, status); err != nil {
		return GateOutcome{}, err
	}
	if rg.pod != "" {
		pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
		if err := pods.Delete(context.WithoutCancel(ctx), rg.pod, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			a.Log.Warn("benchmark pod not deleted", "pod", rg.pod, "error", err)
		}
	}
	return benchmarkOutcome(id.String(), d), nil
}

// recordedBenchmark rebuilds the outcome of a gate an earlier attempt finished.
func (a *Activities) recordedBenchmark(ctx context.Context, step domain.StepRun) (GateOutcome, error) {
	results, err := a.Store.ListGateResultsForRun(ctx, step.RunID)
	if err != nil {
		return GateOutcome{}, err
	}
	for _, r := range results {
		if r.StepRunID != step.ID {
			continue
		}
		var d domain.BenchmarkDetails
		if err := json.Unmarshal(r.Details, &d); err != nil {
			return GateOutcome{}, fmt.Errorf("decode benchmark details: %w", err)
		}
		return benchmarkOutcome(step.ID.String(), d), nil
	}
	return GateOutcome{}, fmt.Errorf("gate step %s is %s but has no result", step.ID, step.Status)
}

// benchFailure is a run of the suite that exited non-zero, as the script reported it.
type benchFailure struct {
	side string // base or head
	run  int
	exit int
	tail string
}

// benchLog is what the benchmark script printed.
type benchLog struct {
	base, head []float64
	metric     string
	unit       string
	failure    *benchFailure
}

// parseBenchmarkLog reads the lines benchmarkScript prints: `SAMPLE <side> <n>
// METRIC <name> <value> [unit]` for each run, and `FAIL <side> <n> <exit>`
// followed by the end of the output for a run that failed. Anything else (the
// pod's own noise) is ignored.
func parseBenchmarkLog(log string) benchLog {
	var out benchLog
	lines := strings.Split(log, "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		switch {
		case len(f) > 4 && f[0] == "SAMPLE":
			m, ok := domain.ParseMetricLine(strings.Join(f[3:], " "))
			if !ok {
				continue
			}
			switch f[1] {
			case "base":
				out.base = append(out.base, m.Value)
			case "head":
				out.head = append(out.head, m.Value)
			default:
				continue
			}
			out.metric, out.unit = cmp.Or(out.metric, m.Name), cmp.Or(out.unit, m.Unit)
		case len(f) == 4 && f[0] == "FAIL" && out.failure == nil:
			n, _ := strconv.Atoi(f[2])
			code, _ := strconv.Atoi(f[3])
			out.failure = &benchFailure{side: f[1], run: n, exit: code, tail: strings.TrimSpace(strings.Join(lines[i+1:], "\n"))}
		}
	}
	return out
}

// judgeBenchmark fills d from what the pod's command gate found: why the
// comparison could not be made, or the verdict of the samples.
func judgeBenchmark(d *domain.BenchmarkDetails, g domain.CommandGateDetails) {
	if g.Error != "" {
		d.Error = g.Error
		return
	}
	if len(g.Commands) != 1 || g.Commands[0].ExitCode == nil {
		d.Error = "the benchmark did not run"
		return
	}
	c := g.Commands[0]
	log := parseBenchmarkLog(c.LogTail)
	d.Base, d.Head = log.base, log.head
	d.Metric, d.Unit = cmp.Or(log.metric, d.Metric), log.unit
	switch {
	case log.failure != nil:
		f := log.failure
		d.LogTail = f.tail
		d.Error = fmt.Sprintf("the suite %s exited %d on the %s, run %d", d.Suite, f.exit, f.side, f.run)
		// A suite that fails on the base says nothing about the change.
		d.Inconclusive = f.side == "base"
		return
	case *c.ExitCode != 0:
		d.LogTail = c.LogTail
		d.Error = fmt.Sprintf("the benchmark exited %d (%s)", *c.ExitCode, cmp.Or(c.Reason, "no reason given"))
		return
	case len(d.Base) != d.Runs:
		d.Error = fmt.Sprintf("the suite %s printed the metric %s in %d of %d runs on the base", d.Suite, cmp.Or(d.Metric, "(none)"), len(d.Base), d.Runs)
		d.Inconclusive = true
		return
	case len(d.Head) != d.Runs:
		d.Error = fmt.Sprintf("the suite %s printed the metric %s in %d of %d runs on the change", d.Suite, d.Metric, len(d.Head), d.Runs)
		return
	}
	d.BenchmarkVerdict = domain.CompareSamples(d.Base, d.Head, d.Better, d.MinGain)
}

// benchmarkOutcome is the gate's verdict as the workflow needs it, with the
// numbers in the summary and in the coder's feedback.
func benchmarkOutcome(stepRunID string, d domain.BenchmarkDetails) GateOutcome {
	out := GateOutcome{StepRunID: stepRunID, Passed: d.Passed(), Inconclusive: d.Inconclusive}
	if d.Error != "" {
		out.Summary = d.Error
		if !d.Inconclusive {
			out.Feedback = benchmarkErrorFeedback(d)
		}
		return out
	}
	out.Summary = fmt.Sprintf("%s: %s (base median %s, change median %s over %d runs each)", d.Suite, d.Reason,
		formatSample(d.BaseMedian, d.Unit), formatSample(d.HeadMedian, d.Unit), d.Runs)
	if !d.Keep {
		out.Feedback = benchmarkMissFeedback(d)
	}
	return out
}

func benchmarkErrorFeedback(d domain.BenchmarkDetails) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The benchmark could not compare your change with its base: %s.\n", d.Error)
	if d.LogTail != "" {
		fmt.Fprintf(&b, "The end of the output:\n```\n%s\n```\n", strings.TrimRight(tail(d.LogTail, feedbackTailBytes), "\n"))
	}
	return b.String()
}

func benchmarkMissFeedback(d domain.BenchmarkDetails) string {
	direction := "lower"
	if d.Better == domain.BetterHigher {
		direction = "higher"
	}
	return fmt.Sprintf("The suite `%s` measured `%s` (%s is better) %d times on the base commit and %d times on yours, taking turns, "+
		"and your change was not kept: %s.\n"+
		"Base samples: %s (median %s).\nYour samples: %s (median %s).\n"+
		"Gain %.2f%% of the base's median (at least %.2f%% is needed); one-sided Mann-Whitney U p = %.4f (it must be below %.2f).\n"+
		"Find where the time goes with a measurement before you change anything, change one thing at a time, and keep only changes that move this metric. "+
		"If the base is already as good as this approach can make it, change nothing and say why in your final message.\n",
		d.Suite, cmp.Or(d.Metric, "the metric"), direction, d.Runs, d.Runs, d.Reason,
		formatSamples(d.Base, d.Unit), formatSample(d.BaseMedian, d.Unit), formatSamples(d.Head, d.Unit), formatSample(d.HeadMedian, d.Unit),
		d.Gain, d.MinGain, d.P, domain.BenchmarkAlpha)
}

func formatSample(v float64, unit string) string {
	return strings.TrimSpace(strconv.FormatFloat(v, 'g', 6, 64) + " " + unit)
}

func formatSamples(vs []float64, unit string) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = strconv.FormatFloat(v, 'g', 6, 64)
	}
	return "[" + strings.Join(parts, ", ") + "]" + strings.TrimRight(" "+unit, " ")
}

// shellQuote quotes s as one word for a POSIX shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// benchmarkScript is the one command of a benchmark gate's pod: for run 1..runs
// it runs the suite's commands in baseDir and in headDir, in alternating order
// so neither side always goes first, keeps each run's output in outDir and
// prints only `SAMPLE <side> <run> METRIC <name> <value> [unit]` for the
// metric, or `FAIL <side> <run> <exit>` and the end of the output of a run that
// failed (and stops). The metric is metric, or the first one the first run
// prints.
func benchmarkScript(baseDir, headDir, outDir string, commands []string, runs int, metric string) string {
	quoted := make([]string, len(commands))
	for i, c := range commands {
		quoted[i] = "sh -c " + shellQuote(c)
	}
	return strings.Join([]string{
		"set -u",
		"METRIC=" + shellQuote(metric),
		"OUT=" + shellQuote(outDir),
		`mkdir -p "$OUT"`,
		"run_one() {",
		`  side=$1; dir=$2; n=$3`,
		`  log="$OUT/$side-$n.log"`,
		`  ( cd "$dir" && ` + strings.Join(quoted, " && ") + ` ) >"$log" 2>&1`,
		`  rc=$?`,
		`  if [ "$rc" -ne 0 ]; then`,
		`    echo "FAIL $side $n $rc"`,
		fmt.Sprintf(`    tail -n %d "$log"`, benchmarkLogLines),
		`    exit 1`,
		`  fi`,
		`  if [ -z "$METRIC" ]; then`,
		`    METRIC=$(awk '$1 == "METRIC" && NF >= 3 { print $2; exit }' "$log")`,
		`  fi`,
		`  awk -v m="$METRIC" -v s="$side" -v n="$n" 'BEGIN { done = 0 } $1 == "METRIC" && $2 == m && !done { print "SAMPLE " s " " n " " $0; done = 1 }' "$log"`,
		"}",
		"n=1",
		fmt.Sprintf(`while [ "$n" -le %d ]; do`, runs),
		`  if [ $((n % 2)) -eq 1 ]; then`,
		"    run_one base " + shellQuote(baseDir) + ` "$n"; run_one head ` + shellQuote(headDir) + ` "$n"`,
		"  else",
		"    run_one head " + shellQuote(headDir) + ` "$n"; run_one base ` + shellQuote(baseDir) + ` "$n"`,
		"  fi",
		`  n=$((n + 1))`,
		"done",
		"",
	}, "\n")
}
