package workflow

import (
	"cmp"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// benchmarkGate keeps the change only if the gate's suite shows a gain past
// noise, on the last pushed commit against the commit the run started from
// (M21, D272). A gate before any push is refused, as a command gate is.
func (it *interpreter) benchmarkGate(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if workflow.GetVersion(ctx, "benchmark-gate", workflow.DefaultVersion, 1) < 1 {
		return 0, "this run cannot check a benchmark gate"
	}
	g := s.Gate
	if it.session.CommitSHA == "" || (it.multi() && !it.anyPending()) {
		return 0, "no agent step has pushed a commit to check"
	}
	suite, ok := config.SuiteByName(it.in.Snapshot.Suites, g.Suite)
	if !ok {
		return 0, "the gate names the suite " + g.Suite + ", which the project does not declare"
	}
	branch, head, base := it.session.Branch, it.session.CommitSHA, it.in.Snapshot.BaseSHA
	if it.multi() {
		// The suite belongs to the project: it is measured in its primary
		// repository, and there is nothing to measure when that is unchanged.
		repos := it.primaryOnly(it.gateRepos(false))
		if len(repos) == 0 {
			return pc + 1, ""
		}
		branch, head, base = it.run.Branch, repos[0].CommitSHA, it.repos[it.in.Issue.PrimaryIndex()].baseSHA
	}
	if base == "" {
		return 0, "the run has no base commit to compare with"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepGate)
	if err != nil {
		return 0, err.Error()
	}
	// The pod's bound: the gate's, else the suite's own for every run of both
	// sides; with neither the platform's gate deadline applies.
	timeout := time.Duration(g.Timeout)
	if timeout == 0 && suite.Timeout > 0 {
		timeout = time.Duration(suite.Timeout) * time.Duration(2*g.Runs)
	}
	opts := gateOptions
	if timeout > 0 {
		// The gate may first build the commit's toolchain and dependency images.
		opts.StartToCloseTimeout = timeout + 120*time.Minute
	}
	req := activities.BenchmarkRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, StepID: s.ID, Branch: branch, CommitSHA: head, BaseSHA: base,
		Suite: suite.Name, Commands: suite.Run, Services: suite.Services, Runs: g.Runs, Metric: g.Metric,
		Better: cmp.Or(g.Better, domain.BetterLower), MinGain: float64(g.MinGain), Timeout: timeout,
	}
	var outcome activities.GateOutcome
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), it.a.RunBenchmarkGate, it.in.Issue, req).Get(ctx, &outcome); err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "gate could not run: " + err.Error()
	}
	return it.judge(ctx, pc, s, outcome)
}
