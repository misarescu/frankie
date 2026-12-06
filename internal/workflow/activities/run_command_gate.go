package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/store"
)

// gateStepID is the M2 workflow's single command gate.
const gateStepID = "checks"

const (
	gateLogTailLines = 200
	gateLogTailBytes = 32 << 10
	// What a loop back shows the agent of each failed command's output.
	feedbackTailBytes = 6 << 10
)

// RunCommandGate is IssueRun's command gate: the platform's commands, as the
// run's single `checks` step.
func (a *Activities) RunCommandGate(ctx context.Context, in IssueRunInput, run StartRunResult, session SessionResult) (GateOutcome, error) {
	runID, err := uuid.Parse(run.RunID)
	if err != nil {
		return GateOutcome{}, temporal.NewNonRetryableApplicationError("bad run id", "input", err)
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: runID, StepID: gateStepID, Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		return GateOutcome{}, err
	}
	return a.commandGate(ctx, in, step, GateRequest{RunID: run.RunID, StepRunID: step.ID.String(), StepID: gateStepID,
		Branch: session.Branch, CommitSHA: session.CommitSHA})
}

// RunGate is one execution of a definition's command gate (Interpret), whose
// StepRun StartStep created.
func (a *Activities) RunGate(ctx context.Context, in IssueRunInput, req GateRequest) (GateOutcome, error) {
	id, err := uuid.Parse(req.StepRunID)
	if err != nil {
		return GateOutcome{}, temporal.NewNonRetryableApplicationError("bad step run id", "input", err)
	}
	step, err := a.Store.GetStepRun(ctx, id)
	if err != nil {
		return GateOutcome{}, err
	}
	return a.commandGate(ctx, in, step, req)
}

// commandGate re-runs the gate commands from the pushed commit in a fresh pod
// (invariant 2: the agent's own report is never evidence) and records the
// verdict. The verdict comes from the exit codes the kubelet recorded for each
// command's container, never from the pod's output. Idempotent: the pod and
// result are keyed by the step run, and a retry adopts what exists.
//
// A gate across several repositories (req.Repos, M15, D175) runs each
// repository in a pod of its own, in that repository's own toolchain image,
// all at the same time, and records one verdict over all of them.
func (a *Activities) commandGate(ctx context.Context, in IssueRunInput, step domain.StepRun, req GateRequest) (GateOutcome, error) {
	out := GateOutcome{StepRunID: step.ID.String()}
	if step.Status.Terminal() {
		// An earlier attempt finished the gate; report what it recorded.
		return a.recordedOutcome(ctx, step.RunID, step)
	}
	repos := req.Repos
	if len(repos) == 0 {
		repos = []GateRepo{{Repo: in.Repo, BaseBranch: in.BaseBranch, Branch: req.Branch, CommitSHA: req.CommitSHA}}
	}
	if _, err := a.Store.SetStepRunCommit(ctx, step.ID, a.recordedCommit(in, repos)); err != nil {
		return out, err
	}
	if _, err := a.Store.TransitionStepRun(ctx, step.ID, domain.ExecPending, domain.ExecRunning); err != nil && step.Status != domain.ExecRunning {
		return out, err
	}

	// A gate that runs suites (M20, D243) runs a repository's pod only when one
	// of its suites is not skipped.
	suiteGate := len(req.Suites) > 0
	runs := make([]repoGate, len(repos))
	errs := make([]error, len(repos))
	hasPod := make([]bool, len(repos)) // a pod runs in repos[i]
	var wg sync.WaitGroup
	for i, r := range repos {
		rin := in
		suffix := ""
		if len(req.Repos) > 0 {
			rin = in.ForRepo(RepoRef{FullName: r.Repo, BaseBranch: r.BaseBranch})
			suffix = fmt.Sprintf("-r%d", i) // a pod name is lowercase; the repository is in its labels and the step run
		}
		rreq := req
		rreq.Branch, rreq.CommitSHA, rreq.Repos = r.Branch, r.CommitSHA, nil
		if suiteGate {
			if rreq.Suites = suitesIn(req.Suites, r.Repo); len(rreq.Suites) == 0 {
				continue
			}
		}
		hasPod[i] = true
		// Services are the primary's: a member contributes only its toolchain (D175).
		services := len(req.Repos) == 0 || r.Repo == in.Repos[primaryRepo(in)].FullName
		wg.Add(1)
		go func() {
			defer wg.Done()
			if suiteGate {
				a.setSuiteStatuses(ctx, r.Repo, r.CommitSHA, req.RunID, pendingSuites(rreq.Suites))
			}
			runs[i], errs[i] = a.gateInRepo(ctx, rin, step, rreq, suffix, services, i == 0)
			if suiteGate && errs[i] == nil {
				a.setSuiteStatuses(ctx, r.Repo, r.CommitSHA, req.RunID, suiteResults(rreq.Suites, runs[i].details))
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return out, err
	}

	var details domain.CommandGateDetails
	if len(req.Repos) > 0 {
		var ran []GateRepo
		var found []repoGate
		for i, r := range repos {
			if hasPod[i] {
				ran, found = append(ran, r), append(found, runs[i])
			}
		}
		details = joinGateDetails(ran, found)
	} else {
		details = runs[0].details
	}
	details.ExpectFail = req.ExpectFail
	if suiteGate {
		details.Suites = suiteResults(req.Suites, details)
		// Suites no pod ran are skipped; say so on each repository's commit.
		for _, r := range repos {
			var skipped []domain.SuiteResult
			for _, s := range req.Suites {
				if s.Repo == r.Repo && s.Skip != "" {
					skipped = append(skipped, suiteVerdict(s, details))
				}
			}
			a.setSuiteStatuses(ctx, r.Repo, r.CommitSHA, req.RunID, skipped)
		}
	}
	out, err := a.finishGate(ctx, step, details)
	if err != nil {
		return out, err
	}
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	for _, r := range runs {
		if r.pod == "" {
			continue
		}
		if err := pods.Delete(context.WithoutCancel(ctx), r.pod, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			a.Log.Warn("gate pod not deleted", "pod", r.pod, "error", err)
		}
	}
	return out, nil
}

// recordedCommit is the commit the gate's StepRun records: the primary's, else
// the first repository's.
func (a *Activities) recordedCommit(in IssueRunInput, repos []GateRepo) string {
	if len(in.Repos) > 1 {
		for _, r := range repos {
			if r.Repo == in.Repos[primaryRepo(in)].FullName {
				return r.CommitSHA
			}
		}
	}
	return repos[0].CommitSHA
}

// repoGate is what one repository's pod of a command gate found, and the pod
// to delete once the verdict is recorded.
type repoGate struct {
	details domain.CommandGateDetails
	pod     string
}

// gateInRepo runs the gate's commands in one repository at req.CommitSHA, in
// the toolchain image that commit declares. A commit that breaks its own
// declarations fails the gate, in details; only what the gate cannot judge is
// an error, which the Activity's retry runs again.
func (a *Activities) gateInRepo(ctx context.Context, in IssueRunInput, step domain.StepRun, req GateRequest, podSuffix string, withServices, recordPod bool) (repoGate, error) {
	// The gate runs in the toolchain the commit itself declares.
	image, err := a.toolchainImage(ctx, in, req.CommitSHA, a.progressFor(ctx, step.RunID, step.ID))
	if errors.Is(err, errInvalidProjectConfig) {
		// The commit under test broke its own toolchain or dependency
		// declaration: the gate fails, and a loop back can fix it.
		return repoGate{details: domain.CommandGateDetails{Error: err.Error()}}, nil
	}
	if err != nil {
		return repoGate{}, fmt.Errorf("toolchain image for %s: %w", req.CommitSHA, err)
	}
	image = cmp.Or(image, a.Agent.RunnerImage)
	commands := req.Commands
	var owners []string // the suite of each command, for a gate that runs suites
	if len(req.Suites) > 0 && len(req.Commands) == 0 {
		commands, owners = suiteCommands(req.Suites)
	}
	if len(commands) == 0 {
		commands = a.Gate.Commands
	}
	if len(commands) == 0 {
		commands = DefaultGateCommands
	}
	deadline := cmp.Or(SuiteDeadline(req.Suites), req.Timeout, a.Gate.Deadline)
	// Services also come from the commit under test; a broken declaration
	// there fails the gate, it is the agent's change.
	var services []sandbox.Service
	if withServices {
		services, err = a.projectServices(ctx, in.Repo, req.CommitSHA)
		if errors.Is(err, errInvalidProjectConfig) {
			return repoGate{details: domain.CommandGateDetails{Image: image, Error: err.Error()}}, nil
		}
		if err != nil {
			return repoGate{}, err
		}
		if names, all := suiteServices(req.Suites); len(req.Suites) > 0 && !all {
			// Only the services the suites name (M20, D243).
			services = slices.DeleteFunc(services, func(s sandbox.Service) bool { return !slices.Contains(names, s.Name) })
		}
	}
	token, err := a.Signer.Issue(gitproxy.Grant{Repo: in.Repo, IssueKey: in.IssueKey, StepRunID: step.ID.String(), ReadOnly: true},
		deadline+10*time.Minute)
	if err != nil {
		return repoGate{}, err
	}
	// Egress comes from the base branch's config, as the run started, not
	// from the commit under test (D80).
	proxy, err := a.egressProxyURL(in, deadline+10*time.Minute)
	if err != nil {
		return repoGate{}, err
	}
	pod, err := sandbox.GatePod(sandbox.GatePodSpec{
		Name: repoStepPodName(in.IssueKey, req.StepID, podSuffix, step.ID.String()), Namespace: a.Agent.Namespace, Image: image,
		RuntimeClassName: a.Agent.RuntimeClass, ServiceAccountName: a.Agent.ServiceAccount,
		RunID: req.RunID, StepRunID: step.ID.String(), IssueKey: in.IssueKey,
		Limits: a.Gate.Limits, CPURequest: a.Gate.CPURequest, WorkspaceSize: a.Gate.WorkspaceSize, Deadline: deadline,
		EgressProxyURL: proxy, NoProxy: a.Agent.NoProxy, NodeSelector: a.Agent.NodeSelector, Tolerations: a.Agent.Tolerations, GuestMemoryHeadroom: a.Agent.GuestMemoryHeadroom,
		CloneURL: strings.TrimSuffix(a.Agent.GitProxyURL, "/") + "/git/" + in.Repo + ".git", Token: token,
		Branch: req.Branch, CommitSHA: req.CommitSHA, BaseSHA: req.BaseSHA, Commands: commands, Services: services, Env: a.Agent.Env,
	})
	if err != nil {
		return repoGate{}, temporal.NewNonRetryableApplicationError("invalid gate pod spec", "config", err)
	}

	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return repoGate{}, fmt.Errorf("create gate pod: %w", err)
	}
	if recordPod {
		if _, err := a.Store.SetStepRunPod(ctx, step.ID, pod.Name); err != nil {
			return repoGate{}, err
		}
	}
	finished, err := a.waitForGatePod(ctx, pod.Name)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			// Nothing retries a canceled gate (a batch cancels the later candidates'
			// gates when one is red, D206), so its pod must not run on.
			if derr := pods.Delete(context.WithoutCancel(ctx), pod.Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				a.Log.Warn("canceled gate pod not deleted", "pod", pod.Name, "error", derr)
			}
		}
		return repoGate{}, err
	}
	details := a.gateDetails(ctx, finished, image, commands)
	if owners != nil {
		for i := range details.Commands {
			details.Commands[i].Suite = owners[i]
		}
	}
	return repoGate{details: details, pod: pod.Name}, nil
}

// joinGateDetails is the one result of a gate across several repositories:
// every repository's commands, each naming its repository, and why any could
// not run.
func joinGateDetails(repos []GateRepo, runs []repoGate) domain.CommandGateDetails {
	var d domain.CommandGateDetails
	for i, r := range repos {
		g := runs[i].details
		if i == 0 {
			d.Image = g.Image
		}
		d.Images = append(d.Images, domain.RepoImage{Repo: r.Repo, Image: g.Image})
		if g.Error != "" {
			d.Error += r.Repo + ": " + g.Error + "\n"
		}
		for _, c := range g.Commands {
			c.Repo = r.Repo
			d.Commands = append(d.Commands, c)
		}
	}
	d.Error = strings.TrimRight(d.Error, "\n")
	return d
}

// finishGate records the verdict and ends the gate's StepRun.
func (a *Activities) finishGate(ctx context.Context, step domain.StepRun, details domain.CommandGateDetails) (GateOutcome, error) {
	out := GateOutcome{StepRunID: step.ID.String()}
	verdict, status := domain.GateFail, domain.ExecFailed
	if details.Passed() {
		verdict, status = domain.GatePass, domain.ExecSucceeded
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return out, fmt.Errorf("encode gate details: %w", err)
	}
	if _, err := a.Store.RecordGateResult(ctx, store.NewGateResult{StepRunID: step.ID, Type: domain.GateCommand,
		Policy: domain.GateBlocking, Verdict: verdict, Details: raw}); err != nil {
		return out, err
	}
	if _, err := a.Store.TransitionStepRun(ctx, step.ID, domain.ExecRunning, status); err != nil {
		return out, err
	}
	out.Passed, out.Summary, out.Feedback = details.Passed(), summarize(details), feedback(details)
	return out, nil
}

// recordedOutcome rebuilds the outcome of a gate an earlier attempt finished.
func (a *Activities) recordedOutcome(ctx context.Context, runID uuid.UUID, step domain.StepRun) (GateOutcome, error) {
	results, err := a.Store.ListGateResultsForRun(ctx, runID)
	if err != nil {
		return GateOutcome{}, err
	}
	for _, r := range results {
		if r.StepRunID != step.ID {
			continue
		}
		var d domain.CommandGateDetails
		if err := json.Unmarshal(r.Details, &d); err != nil {
			return GateOutcome{}, fmt.Errorf("decode gate details: %w", err)
		}
		return GateOutcome{StepRunID: step.ID.String(), Passed: r.Verdict == domain.GatePass, Summary: summarize(d), Feedback: feedback(d)}, nil
	}
	return GateOutcome{}, fmt.Errorf("gate step %s is %s but has no result", step.ID, step.Status)
}

// waitForGatePod waits until the pod has run to completion.
func (a *Activities) waitForGatePod(ctx context.Context, name string) (*corev1.Pod, error) {
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	for {
		p, err := pods.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get gate pod: %w", err)
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			return p, nil
		}
		for _, s := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			if w := s.State.Waiting; w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull" || w.Reason == "CreateContainerConfigError") {
				return nil, temporal.NewNonRetryableApplicationError(w.Reason+": "+w.Message, "pod", nil)
			}
		}
		activity.RecordHeartbeat(ctx, p.Status.Phase)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// gateDetails reads each command's exit code from the pod status and the tail of
// its log. Logs are for humans and later agents; they never decide the verdict.
func (a *Activities) gateDetails(ctx context.Context, p *corev1.Pod, image string, commands []string) domain.CommandGateDetails {
	d := domain.CommandGateDetails{Image: image}
	status := map[string]corev1.ContainerStatus{}
	for _, s := range p.Status.InitContainerStatuses {
		status[s.Name] = s
	}
	if c, ok := status[sandbox.GateCloneContainer]; !ok || c.State.Terminated == nil || c.State.Terminated.ExitCode != 0 {
		d.Error = "checking out the commit failed: " + a.logTail(ctx, p.Name, sandbox.GateCloneContainer)
	}
	if p.Status.Reason == "DeadlineExceeded" {
		d.Error = cmp.Or(d.Error, "the gate pod exceeded its deadline")
	}
	for i, cmd := range commands {
		name := sandbox.GateCommandContainer(i)
		r := domain.CommandResult{Command: cmd}
		if s, ok := status[name]; ok && s.State.Terminated != nil {
			code := int(s.State.Terminated.ExitCode)
			r.ExitCode, r.Reason = &code, s.State.Terminated.Reason
			r.LogTail = a.logTail(ctx, p.Name, name)
		} else {
			r.Reason = "not run"
		}
		d.Commands = append(d.Commands, r)
	}
	return d
}

func (a *Activities) logTail(ctx context.Context, pod, container string) string {
	raw, err := a.Kube.CoreV1().Pods(a.Agent.Namespace).GetLogs(pod, &corev1.PodLogOptions{
		Container: container, TailLines: ptr(int64(gateLogTailLines)), LimitBytes: ptr(int64(gateLogTailBytes)),
	}).Do(ctx).Raw()
	if err != nil {
		return "(log unavailable: " + err.Error() + ")"
	}
	return string(raw)
}

// summarize is the one-line reason a run reports, e.g. "mise run test exited 1".
func summarize(d domain.CommandGateDetails) string {
	if d.Error != "" {
		return strings.SplitN(d.Error, "\n", 2)[0]
	}
	if d.ExpectFail {
		return summarizeExpectFail(d)
	}
	var failed []string
	for _, c := range d.Commands {
		switch {
		case c.ExitCode == nil:
			failed = append(failed, inRepo(c.Repo, inSuite(c.Suite, c.Command+" did not run")))
		case *c.ExitCode != 0:
			failed = append(failed, inRepo(c.Repo, inSuite(c.Suite, fmt.Sprintf("%s exited %d", c.Command, *c.ExitCode))))
		}
	}
	if len(failed) == 0 {
		if len(d.Commands) == 0 && d.Passed() {
			return "every suite was skipped: " + skippedWhy(d.Suites)
		}
		return "all checks passed"
	}
	return strings.Join(failed, "; ")
}

// summarizeExpectFail is the reason for a gate that expects failure: which
// command failed as it should, or that nothing did.
func summarizeExpectFail(d domain.CommandGateDetails) string {
	if d.NoSuiteRan() {
		return "the change touched no suite's paths, so nothing ran: " + skippedWhy(d.Suites)
	}
	for _, c := range d.Commands {
		if c.ExitCode != nil && *c.ExitCode != 0 {
			return fmt.Sprintf("%s failed as expected (exit %d)", c.Command, *c.ExitCode)
		}
	}
	return "every command passed, but this gate expects them to fail"
}

// feedback is what an agent sent back by a failed gate needs: which commands
// failed and how their output ended. Empty when the gate passed.
func feedback(d domain.CommandGateDetails) string {
	if d.Passed() {
		return ""
	}
	if d.ExpectFail && d.NoSuiteRan() {
		return fmt.Sprintf("Your commit touched no suite's paths, so no test ran (%s), and a gate that expects a failing test cannot tell whether the bug is shown. "+
			"Put the reproducing test where a suite that runs tests covers it, so that it runs and fails because of the bug.\n", skippedWhy(d.Suites))
	}
	if d.ExpectFail && d.Error == "" {
		var cmds []string
		for _, c := range d.Commands {
			cmds = append(cmds, "`"+c.Command+"`")
		}
		return fmt.Sprintf("%s passed on your commit, but the bug is not fixed yet, so a test that shows it must fail. "+
			"Write or correct the test so that it fails because of the bug (not because it does not compile), and change no code under test.\n",
			strings.Join(cmds, ", "))
	}
	var b strings.Builder
	if d.Error != "" {
		fmt.Fprintf(&b, "The checks could not run: %s\n", tail(d.Error, feedbackTailBytes))
	}
	for _, c := range d.Commands {
		if c.ExitCode == nil || *c.ExitCode == 0 {
			continue
		}
		where := ""
		if c.Repo != "" {
			where = "In " + c.Repo + ", "
		}
		if c.Suite != "" {
			where += "suite `" + c.Suite + "`: "
		}
		fmt.Fprintf(&b, "%s`%s` exited %d. The end of its output:\n```\n%s\n```\n", where, c.Command, *c.ExitCode, strings.TrimRight(tail(c.LogTail, feedbackTailBytes), "\n"))
	}
	return b.String()
}

// tail keeps the last n bytes of s, cut at a line start when there is one.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return s
}

func ptr[T any](v T) *T { return &v }

// inSuite prefixes text with the suite a command of a gate that runs suites
// belongs to, so a summary names the suite that failed.
func inSuite(suite, text string) string {
	if suite == "" {
		return text
	}
	return suite + ": " + text
}

// skippedWhy lists the suites a gate skipped with the reason of each.
func skippedWhy(suites []domain.SuiteResult) string {
	parts := make([]string, 0, len(suites))
	for _, s := range suites {
		parts = append(parts, s.Name+" ("+s.Reason+")")
	}
	return strings.Join(parts, ", ")
}

// inRepo prefixes text with the repository a command of a gate across several
// repositories ran in; a single-repository gate's commands name none.
func inRepo(repo, text string) string {
	if repo == "" {
		return text
	}
	return repo + ": " + text
}
