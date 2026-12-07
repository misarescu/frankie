package workflow

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// InterpretInput is the issue and everything the run executes, fixed when the
// run starts (invariant 4, FR-WF-1): the definition is never re-read mid-run.
type InterpretInput struct {
	Issue    activities.IssueRunInput
	Snapshot snapshot.Snapshot
}

// The actions the interpreter runs (D39, D88).
const (
	actionOpenChangeRequest = config.ActionOpenChangeRequest
	actionEnqueue           = config.ActionEnqueue
)

// CheckSupported reports the parts of a valid definition this interpreter
// cannot run yet, so a project selecting one fails before its run starts work.
// Everything the definition schema accepts runs now except actions arriving
// with later milestones, which validation already rejects.
func CheckSupported(w config.Workflow) error {
	var errs []error
	for i, s := range w.Steps {
		if s.Kind() == config.StepAction && s.Action != actionOpenChangeRequest && s.Action != actionEnqueue && s.Action != config.ActionAdoptBranch && s.Action != config.ActionVerifyProve && s.Action != config.ActionPlanPropose && s.Action != config.ActionIssueComment {
			errs = append(errs, fmt.Errorf("steps[%d]: action %q is not supported yet", i, s.Action))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("workflow %q: %w", w.Name, err)
	}
	return nil
}

// Interpret is the generic workflow (docs/spec/03-workflows-and-gates.md): it
// runs the snapshotted definition's steps in order. A failed blocking gate
// either fails the run or loops back to an earlier step, at most maxLoops
// times, with what the gate found as the agent's feedback. Agent steps
// continue the issue's agent branch (D36), so git history carries the work
// from one step and one loop to the next. A parallel group runs its branches
// one after another (D42); branches whose role returns a review verdict
// review the last pushed commit, read-only, for the group's agent-verdict gate.
// A group of writers runs them at the same time, each after the first on its
// own branch, merged into the issue's branch once all succeeded (D122).
func Interpret(ctx workflow.Context, in InterpretInput) (IssueRunResult, error) {
	var a *activities.Activities
	var run activities.StartRunResult
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartWorkflowRun, in.Issue, in.Snapshot).Get(ctx, &run); err != nil {
		return IssueRunResult{}, err
	}
	out := IssueRunResult{RunID: run.RunID}
	done := false // ended with its report on the issue and no change request (D271)
	if in.Snapshot.Error != "" {
		out.Reason = in.Snapshot.Error
	} else {
		it := &interpreter{in: in, run: run, attempts: map[string]int{}, loops: map[string]int{}, findings: map[string]domain.BugFindings{}, pushed: map[string][2]string{},
			sideHeads: map[string]string{}}
		it.setupRepos(ctx)
		out.Reason = it.execute(ctx)
		out.Succeeded, out.ChangeRequestURL = out.Reason == "", it.changeRequest
		if it.multi() {
			out.ChangeRequestURL, out.ChangeRequestURLs = it.reviewURL(), it.changeRequestURLs()
		}
		out.Merged = it.merged
		out.Delegated = it.delegated
		done = it.commented && out.ChangeRequestURL == "" && len(out.ChangeRequestURLs) == 0
	}

	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	finish := activities.FinishInput{IssueID: in.Issue.IssueID, RunID: run.RunID, Succeeded: out.Succeeded, Reason: out.Reason,
		Merged: out.Merged && out.Succeeded, Delegated: out.Delegated && out.Succeeded,
		Done: done && out.Succeeded}
	if err := workflow.ExecuteActivity(cleanup, a.FinishRun, finish).Get(cleanup, nil); err != nil {
		return out, err
	}
	return out, nil
}

// interpreter is one run's progress through its definition. Its maps are only
// indexed, never ranged over, so execution stays deterministic.
type interpreter struct {
	a        *activities.Activities // nil; names the Activities
	in       InterpretInput
	run      activities.StartRunResult
	attempts map[string]int // step ID -> executions so far
	loops    map[string]int // gate step ID -> loops back taken
	// feedback is what the gate that last looped back found, for the next agent step.
	feedback string
	// session is the last agent step's result: the commit gates check.
	session       activities.SessionResult
	changeRequest string
	// only is the branch a loop back targets: the next parallel group runs
	// just that branch, then the run continues after the group.
	only string
	// guarded is set once the forced protected-changes check ran, before the
	// change request was enqueued (D88); the run then does not check again.
	guarded bool
	// merged is set when the merge queue merged the change request (D88).
	merged bool
	// findings are what investigating steps found, by step ID (D94).
	findings map[string]domain.BugFindings
	// pushed is the commit range each agent step's last execution pushed, by
	// step ID, for preserve gates (D95).
	pushed map[string][2]string
	// sideHeads is the head of each side writer's own branch, by step ID
	// (D122): where its next execution's pushed range starts.
	sideHeads map[string]string
	// back is the failed gate that last sent the change back, until an agent
	// pushes again; dispute is set when the agents it went to changed nothing
	// (D128).
	back    *sentBack
	dispute *dispute
	// repos are the run's repositories when the issue spans several (M15,
	// D175), in the project's declared order; empty for a single repository,
	// whose state is the fields above. Then session is the primary's and
	// changeRequest is the primary's.
	repos []*repoRun
	// lastPush is the agent step whose session pushed last, in a multi-repository
	// run: the step a must-fail gate judges (D95, D175).
	lastPush string
	// checked is where the run's command gates passed each suite (M20, D244).
	checked activities.CheckedSuites
	// breakdown is what a delegating run's lead step returned, for its
	// plan.propose action (D274); delegated is set once that was recorded.
	breakdown string
	delegated bool
	// report is the last investigating step's report as Markdown (D271), which
	// the issue.comment action posts; commented is set once it has.
	report    string
	commented bool
	// answer is what a step of a role that may answer returned when it pushed
	// nothing on its first pass; answered is set then (D285).
	answer   string
	answered bool
}

// execute runs the steps and returns why the run failed, or "" on success.
func (it *interpreter) execute(ctx workflow.Context) string {
	steps := it.in.Snapshot.Workflow.Steps
	for pc := 0; pc < len(steps); {
		s := steps[pc]
		next, reason := pc+1, ""
		if s.When != nil && !it.holds(*s.When) {
			// The step does not apply to this run, e.g. a reproducing test
			// for a bug no test can show (D94).
			pc = next
			continue
		}
		switch s.Kind() {
		case config.StepAgent:
			switch it.in.Snapshot.Roles[s.Agent.RoleName()].OutputContract {
			case config.ContractBugFindings:
				reason = it.investigate(ctx, s)
			case config.ContractIssueBreakdown:
				reason = it.lead(ctx, s)
			case config.ContractInvestigationReport:
				reason = it.investigateReport(ctx, s)
			default:
				if reason = it.agent(ctx, s); reason == "" && it.answered {
					if why := it.postAnswer(ctx, s); why != "" {
						return fmt.Sprintf("step %s: %s", s.ID, why)
					}
					return ""
				}
				if reason == "" && it.dispute != nil {
					next, reason = it.escalateDispute(ctx)
				}
			}
		case config.StepGate:
			next, reason = it.gate(ctx, pc, s)
		case config.StepAction:
			if s.Action == actionEnqueue {
				// A person decides before the change merges: on a protected
				// change (the forced gate comes before the queue, not after
				// the last step), and where the project asks for it (D92).
				if workflow.GetVersion(ctx, "merge-approval", workflow.DefaultVersion, 1) >= 1 {
					n, why, proceed := it.beforeMerge(ctx, pc, s)
					if !proceed {
						if why != "" {
							return why
						}
						pc = n
						continue
					}
				} else if why := it.guardChanges(ctx); why != "" {
					return why
				}
				it.guarded = true
				next, reason = it.enqueue(ctx, pc, s)
				break
			}
			if s.Action == config.ActionVerifyProve {
				next, reason = it.prove(ctx, pc, s)
				break
			}
			if s.Action == config.ActionPlanPropose {
				reason = it.propose(ctx, s)
				break
			}
			reason = it.action(ctx, s)
		case config.StepParallel:
			only := it.only
			it.only = ""
			next, reason = it.parallel(ctx, pc, s, only)
		default:
			reason = fmt.Sprintf("%s steps are not supported yet", s.Kind())
		}
		if reason != "" {
			return fmt.Sprintf("step %s: %s", s.ID, reason)
		}
		pc = next
	}
	if it.guarded {
		return ""
	}
	return it.guardChanges(ctx)
}

// startStep creates the StepRun of the step's next execution.
func (it *interpreter) startStep(ctx workflow.Context, id string, kind domain.StepKind) (string, error) {
	it.attempts[id]++
	var stepRunID string
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.StartStep,
		activities.StepStart{RunID: it.run.RunID, StepID: id, Kind: kind, Attempt: it.attempts[id]}).Get(ctx, &stepRunID)
	return stepRunID, err
}

// finishStep ends a step's execution even when the workflow is being canceled.
func (it *interpreter) finishStep(ctx workflow.Context, stepRunID string, succeeded bool) {
	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	_ = workflow.ExecuteActivity(cleanup, it.a.FinishStep, activities.StepEnd{StepRunID: stepRunID, Succeeded: succeeded}).Get(cleanup, nil)
}

// noChanges fails a coding agent step that pushed nothing.
const noChanges = "agent session made no changes"

// agent runs one execution of a coding agent step, which must push. One that
// a failed gate sent back may instead change nothing, disputing the failure
// (D128): it then succeeds, and the caller escalates.
func (it *interpreter) agent(ctx workflow.Context, s config.Step) string {
	return it.agentMayBeEmpty(ctx, s, false)
}

// agentMayBeEmpty is agent for a step that may also push nothing and succeed,
// a side writer with nothing to add on a pass that is not a loop back (M20,
// D255): it records nothing, as there is nothing to hand on.
func (it *interpreter) agentMayBeEmpty(ctx workflow.Context, s config.Step, mayBeEmpty bool) string {
	session, stepRunID, reason := it.agentSession(ctx, s)
	if stepRunID == "" {
		return reason
	}
	disputes := false
	pushed := session.Pushed
	if it.multi() {
		pushed = pushedAny(session)
	}
	empty := false
	if reason == "" && !pushed {
		if it.mayAnswer(ctx, s) {
			it.answer, it.answered = session.Result, true
			empty = true
		} else if mayBeEmpty {
			empty = true
		} else if disputes = it.canDispute(ctx); !disputes {
			reason = noChanges
		}
	}
	it.finishStep(ctx, stepRunID, reason == "")
	switch {
	case empty:
	case disputes:
		it.dispute = &dispute{reports: []agentReport{{step: s.ID, role: s.Agent.RoleName(), text: session.Result}}}
	case reason == "" && it.multi():
		it.recordPushes(s.ID, session)
		it.session, it.feedback, it.back = session, "", nil
	case reason == "":
		from := cmp.Or(it.session.CommitSHA, it.in.Snapshot.BaseSHA, it.in.Issue.BaseBranch)
		it.pushed[s.ID] = [2]string{from, session.CommitSHA}
		it.session, it.feedback, it.back = session, "", nil
	}
	return reason
}

// preserveGate checks that none of the files the gate's step changed have
// changed since (D95), e.g. that a fix left the reproducing test alone; a
// failure applies the gate's onFail like any gate.
func (it *interpreter) preserveGate(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if workflow.GetVersion(ctx, "bug-gates", workflow.DefaultVersion, 1) < 1 {
		return 0, "this run cannot check a preserve gate"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepGate)
	if err != nil {
		return 0, err.Error()
	}
	r := it.pushed[s.Gate.Step]
	req := activities.PreserveRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, Step: s.Gate.Step, From: r[0], To: r[1], Head: it.session.CommitSHA,
	}
	if it.multi() {
		req = activities.PreserveRequest{RunID: it.run.RunID, StepRunID: stepRunID, Step: s.Gate.Step, Head: it.session.CommitSHA,
			Repos: it.preserveRepos(s.Gate.Step)}
	}
	var outcome activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.CheckPreserved, it.in.Issue, req).Get(ctx, &outcome)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "gate could not run: " + err.Error()
	}
	return it.judge(ctx, pc, s, outcome)
}

// investigate runs one execution of an investigating step (D94): the agent
// reads the code without changing it and its final message must be valid
// bug findings, which later steps and the change request get, and which
// `when` conditions read.
func (it *interpreter) investigate(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "bug-findings", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot investigate"
	}
	session, stepRunID, reason := it.agentSession(ctx, s)
	if stepRunID == "" {
		return reason
	}
	if reason != "" {
		it.finishStep(ctx, stepRunID, false)
		return reason
	}
	var res activities.FindingsResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.RecordFindings, activities.FindingsRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, Result: session.Result,
	}).Get(ctx, &res)
	it.finishStep(ctx, stepRunID, err == nil && res.Error == "")
	switch {
	case err != nil:
		return "recording the findings failed: " + err.Error()
	case res.Error != "":
		return "the investigation returned no valid findings: " + res.Error
	}
	it.findings[s.ID] = res.Findings
	it.run.Findings = res.Findings.Markdown()
	it.feedback = ""
	return ""
}

// lead runs the lead step of a delegating workflow (D274): the agent reads the
// code without changing it, as an investigating step does, and its final
// message must be an issue breakdown, which the plan.propose step after it
// records. The issue is checked first, so a bug or a project whose git host
// keeps no relations is refused before the agent spends anything.
func (it *interpreter) lead(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "plan-propose", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot delegate"
	}
	var refusal string
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.CheckDelegation, it.in.Issue).Get(ctx, &refusal); err != nil {
		return "checking that the issue can be delegated failed: " + err.Error()
	}
	if refusal != "" {
		return refusal
	}
	session, stepRunID, reason := it.agentSession(ctx, s)
	if stepRunID == "" {
		return reason
	}
	it.finishStep(ctx, stepRunID, reason == "")
	if reason == "" {
		it.breakdown, it.feedback = session.Result, ""
	}
	return reason
}

// propose is the plan.propose action (D274): it records the lead's breakdown as
// the issue's plan, written at once or waiting for a person as the project's
// planApproval says, and the run ends with the issue delegated.
func (it *interpreter) propose(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "plan-propose", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot delegate"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return err.Error()
	}
	var reason string
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.ProposePlan, activities.ProposeRequest{
		IssueID: it.in.Issue.IssueID, RunID: it.run.RunID, StepRunID: stepRunID, Result: it.breakdown,
	}).Get(ctx, &reason)
	it.finishStep(ctx, stepRunID, err == nil && reason == "")
	switch {
	case err != nil:
		return "recording the plan failed: " + err.Error()
	case reason != "":
		return reason
	}
	it.delegated = true
	return ""
}

// investigateReport runs one execution of an investigating step that answers
// with a report (M21, D271): the agent reads the code without changing it and
// its final message must be a valid investigation report, which the
// issue.comment action posts on the issue.
func (it *interpreter) investigateReport(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "investigation-report", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot investigate"
	}
	session, stepRunID, reason := it.agentSession(ctx, s)
	if stepRunID == "" {
		return reason
	}
	if reason != "" {
		it.finishStep(ctx, stepRunID, false)
		return reason
	}
	var res activities.ReportResult
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.RecordReport, activities.ReportRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, Result: session.Result,
	}).Get(ctx, &res)
	it.finishStep(ctx, stepRunID, err == nil && res.Error == "")
	switch {
	case err != nil:
		return "recording the report failed: " + err.Error()
	case res.Error != "":
		return "the investigation returned no valid report: " + res.Error
	}
	it.report = res.Markdown
	it.feedback = ""
	return ""
}

// comment posts the run's report on the issue's tracker issue (the issue.comment
// action, D271): an investigation's report, else what a bug investigation found.
// A run that ends after it with no change request leaves the issue done.
func (it *interpreter) comment(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "issue-comment", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot comment on an issue"
	}
	body := cmp.Or(it.report, it.run.Findings)
	if body == "" {
		return "no step has returned a report to post"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return err.Error()
	}
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.CommentOnIssue, it.in.Issue,
		activities.CommentRequest{RunID: it.run.RunID, StepRunID: stepRunID, Body: body}).Get(ctx, nil)
	it.finishStep(ctx, stepRunID, err == nil)
	if err != nil {
		return "commenting on the issue failed: " + err.Error()
	}
	it.commented = true
	return ""
}

// testsUnchangedGate fails the change when it modified, renamed or deleted a
// test file the base already had (M21, D271); a failure applies the gate's
// onFail like any gate, with the paths as the coder's feedback.
func (it *interpreter) testsUnchangedGate(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if workflow.GetVersion(ctx, "tests-unchanged", workflow.DefaultVersion, 1) < 1 {
		return 0, "this run cannot check a tests-unchanged gate"
	}
	if it.session.CommitSHA == "" || (it.multi() && !it.anyPending()) {
		return 0, "no agent step has pushed a commit to check"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepGate)
	if err != nil {
		return 0, err.Error()
	}
	req := activities.TestsUnchangedRequest{RunID: it.run.RunID, StepRunID: stepRunID,
		BaseSHA: cmp.Or(it.in.Snapshot.BaseSHA, it.in.Issue.BaseBranch), HeadSHA: it.session.CommitSHA}
	if it.multi() {
		req = activities.TestsUnchangedRequest{RunID: it.run.RunID, StepRunID: stepRunID, Repos: it.guardRepos()}
	}
	var outcome activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.CheckTestsUnchanged, it.in.Issue, req).Get(ctx, &outcome)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "gate could not run: " + err.Error()
	}
	return it.judge(ctx, pc, s, outcome)
}

// holds reports whether a step's condition is met by what the step it reads
// found; a step that has not run meets none.
func (it *interpreter) holds(w config.When) bool {
	f, ok := it.findings[w.Step]
	if !ok {
		return false
	}
	v, ok := f.Field(w.Field)
	return ok && w.Holds(v)
}

// reviewer runs one execution of a reviewing agent step on the last pushed
// commit; its final message is the verdict.
func (it *interpreter) reviewer(ctx workflow.Context, s config.Step) (activities.Review, string) {
	if it.session.CommitSHA == "" || (it.multi() && !it.anyPending()) {
		return activities.Review{}, "no agent step has pushed a commit to review"
	}
	session, stepRunID, reason := it.agentSession(ctx, s)
	if stepRunID == "" {
		return activities.Review{}, reason
	}
	it.finishStep(ctx, stepRunID, reason == "")
	return activities.Review{StepID: s.ID, Role: s.Agent.RoleName(), StepRunID: stepRunID, CommitSHA: session.CommitSHA,
		Result: session.Result}, reason
}

// agentSession starts the step's StepRun and runs its session in a pod. It
// returns why the session failed, if it did, and leaves ending the StepRun to
// the caller; an empty stepRunID means no StepRun was created.
func (it *interpreter) agentSession(ctx workflow.Context, s config.Step) (activities.SessionResult, string, string) {
	return it.agentSessionOn(ctx, s, it.run.Branch, nil, nil)
}

// agentSessionOn runs one agent step's session on branch. With a router, the
// session is one of several running at once and reads the signals routed to
// it; alongside are the roles of the others (D122).
func (it *interpreter) agentSessionOn(ctx workflow.Context, s config.Step, branch string, router *signalRouter, alongside []string) (activities.SessionResult, string, string) {
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAgent)
	if err != nil {
		return activities.SessionResult{}, "", err.Error()
	}
	var box *sessionInbox
	if router != nil {
		box = router.inbox(ctx, stepRunID)
	}
	role := it.in.Snapshot.Roles[s.Agent.RoleName()]
	step := &activities.AgentStep{StepID: s.ID, Role: role.Name, RoleVersion: role.Version, SystemPrompt: role.SystemPrompt,
		Model: config.GatewayModel(cmp.Or(s.Agent.Model, role.DefaultModel)), Harness: s.Agent.Harness, BudgetUSD: s.BudgetUSD, IssueBudgetUSD: it.in.Snapshot.IssueBudgetUSD, Timeout: time.Duration(s.Timeout),
		Inputs: s.Inputs, AllowedTools: role.AllowedTools, Contract: role.OutputContract, Alongside: alongside}
	if sz, ok := it.in.Snapshot.RoleSizes[role.Name]; ok {
		step.Size = &sz
	}
	if slices.Contains(s.Inputs, "feedback") && step.Contract != config.ContractReviewVerdict {
		step.Feedback = it.feedback
	}
	if slices.Contains(s.Inputs, "findings") && step.Contract != config.ContractBugFindings {
		step.Findings = it.run.Findings
	}
	if it.multi() {
		step.Heads, step.Merged = it.heads(), it.mergedRepos()
	}
	run := activities.StartRunResult{RunID: it.run.RunID, StepRunID: stepRunID, Branch: branch, Step: step}

	// A build the step waits for is recorded on the step (D93); runs from
	// before that resolve the image without a step to record on.
	if it.multi() {
		// One image holding every repository's toolchain (D164).
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, toolchainOptions), it.a.EnsureReposStepImage, it.in.Issue, it.run.RunID, stepRunID, branch).Get(ctx, &run.ToolchainImage)
	} else if workflow.GetVersion(ctx, "image-build-events", workflow.DefaultVersion, 1) >= 1 {
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, toolchainOptions), it.a.EnsureStepImage, it.in.Issue, it.run.RunID, stepRunID).Get(ctx, &run.ToolchainImage)
	} else {
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, toolchainOptions), it.a.EnsureToolchainImage, it.in.Issue).Get(ctx, &run.ToolchainImage)
	}
	if err != nil {
		err = fmt.Errorf("toolchain image: %w", err)
	}
	var pod activities.AgentPod
	if err == nil {
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, launchOptions), it.a.LaunchAgentPod, it.in.Issue, run).Get(ctx, &pod)
	}
	var session activities.SessionResult
	var aborted *StepIntervention
	if err == nil {
		opts := sessionOptions
		if step.Timeout > 0 {
			opts.StartToCloseTimeout = step.Timeout + 30*time.Minute
		}
		// People may steer or abort the session while it runs (D52); runs
		// recorded before that only waited for it.
		supervised := workflow.GetVersion(ctx, "step-interventions", workflow.DefaultVersion, 1) >= 1
		// The agent may ask a person (D55) only where the workflow relays
		// the answers: in a supervised session of a run recorded since then.
		step.AskHuman = supervised && workflow.GetVersion(ctx, "step-answers", workflow.DefaultVersion, 1) >= 1
		// A role that opens follow-up issues (D177) offers the tool to the
		// session; the control plane writes what the agent opens, so the
		// workflow relays nothing. Runs recorded before it never have it.
		step.OpenIssue = role.OpenIssue && workflow.GetVersion(ctx, "open-issue", workflow.DefaultVersion, 1) >= 1
		running := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), it.a.RunAgentSession, it.in.Issue, run, pod)
		if supervised {
			aborted, err = it.awaitSession(ctx, stepRunID, pod, running, step.AskHuman, &session, box)
		} else {
			err = running.Get(ctx, &session)
		}
	}
	if pod.Name != "" {
		cleanup, _ := workflow.NewDisconnectedContext(ctx)
		cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
		_ = workflow.ExecuteActivity(cleanup, it.a.DeleteAgentPod, pod.Name).Get(cleanup, nil)
	}

	switch {
	case aborted != nil:
		return session, stepRunID, abortReason(aborted)
	case err != nil:
		return session, stepRunID, "agent step failed: " + err.Error()
	case session.Status != "succeeded":
		return session, stepRunID, "agent session " + session.Status + ": " + session.Reason
	}
	return session, stepRunID, ""
}

// parallel runs a group's branches one after another (D42), or only the branch
// a loop back targets, then judges the group's gate. A group of writers runs
// them at the same time instead (D122).
func (it *interpreter) parallel(ctx workflow.Context, pc int, s config.Step, only string) (int, string) {
	// Writers on side branches work in one repository; across several, the
	// writers of a group run one after another on the issue's branch.
	if it.writerCount(s) > 1 && !it.multi() && workflow.GetVersion(ctx, "concurrent-writers", workflow.DefaultVersion, 1) >= 1 {
		return it.writers(ctx, pc, s, only)
	}
	var reviews []activities.Review
	writers := it.writerCount(s)
	seenWriter := false
	for _, b := range s.Parallel {
		if only != "" && b.ID != only {
			continue
		}
		if it.in.Snapshot.Roles[b.Agent.RoleName()].OutputContract != "" {
			r, reason := it.reviewer(ctx, b)
			if reason != "" {
				return 0, fmt.Sprintf("branch %s: %s", b.ID, reason)
			}
			reviews = append(reviews, r)
			continue
		}
		// A writer after the first with nothing to add succeeds, as in a group
		// run at the same time (M20, D255).
		side := seenWriter && only == "" && it.back == nil && writers > 1 &&
			workflow.GetVersion(ctx, "side-writer-no-changes-seq", workflow.DefaultVersion, 1) >= 1
		seenWriter = true
		if reason := it.agentMayBeEmpty(ctx, b, side); reason != "" {
			return 0, fmt.Sprintf("branch %s: %s", b.ID, reason)
		}
		if it.dispute != nil {
			return it.escalateDispute(ctx)
		}
	}
	if only != "" || s.Gate == nil {
		return pc + 1, ""
	}
	if s.Gate.Type != domain.GateAgentVerdict {
		return it.gate(ctx, pc, s)
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepGate)
	if err != nil {
		return 0, err.Error()
	}
	var outcome activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.RunVerdictGate, activities.VerdictGateRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, StepID: s.ID, Require: string(s.Gate.Require), Policy: s.Gate.Policy,
		CommitSHA: it.session.CommitSHA, Reviews: reviews,
	}).Get(ctx, &outcome)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "gate could not run: " + err.Error()
	}
	return it.judge(ctx, pc, s, outcome)
}

func (it *interpreter) gate(ctx workflow.Context, pc int, s config.Step) (int, string) {
	g := s.Gate
	switch g.Type {
	case domain.GateHuman:
		return it.humanGate(ctx, pc, s)
	case domain.GatePreserve:
		return it.preserveGate(ctx, pc, s)
	case domain.GatePreview:
		return it.previewGate(ctx, pc, s)
	case domain.GateTestsUnchanged:
		return it.testsUnchangedGate(ctx, pc, s)
	case domain.GateBenchmark:
		return it.benchmarkGate(ctx, pc, s)
	case domain.GateCommand:
	default:
		return 0, fmt.Sprintf("%s gates are not supported here", g.Type)
	}
	if it.session.CommitSHA == "" || (it.multi() && !it.anyPending()) {
		return 0, "no agent step has pushed a commit to check"
	}
	var repos []activities.GateRepo
	if it.multi() {
		// Each changed repository is checked in its own image (invariant 2).
		repos = it.gateRepos(g.Expect == config.ExpectFail)
		if g.Repos == config.GateReposPrimary && workflow.GetVersion(ctx, "primary-gates", workflow.DefaultVersion, 1) >= 1 {
			// A gate of the project as a whole checks its primary repository
			// alone, and has nothing to check when the change is elsewhere (D184).
			if repos = it.primaryOnly(repos); len(repos) == 0 {
				return pc + 1, ""
			}
		}
	}
	suites, why := it.suiteRuns(ctx, g, repos)
	if why != "" {
		return 0, why
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepGate)
	if err != nil {
		return 0, err.Error()
	}
	opts := gateOptions
	timeout := time.Duration(g.Timeout)
	if d := activities.SuiteDeadline(suites); d > 0 {
		timeout = d // the suites' own timeouts, summed
	}
	if timeout > 0 {
		// The gate may first build the commit's toolchain and dependency images.
		opts.StartToCloseTimeout = timeout + 120*time.Minute
	}
	req := activities.GateRequest{
		RunID: it.run.RunID, StepRunID: stepRunID, StepID: s.ID, Commands: g.Run, Timeout: time.Duration(g.Timeout),
		Branch: it.session.Branch, CommitSHA: it.session.CommitSHA, ExpectFail: g.Expect == config.ExpectFail,
	}
	req.Repos, req.Suites = repos, suites
	var outcome activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), it.a.RunGate, it.in.Issue, req).Get(ctx, &outcome)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "gate could not run: " + err.Error()
	}
	if outcome.Passed {
		it.recordChecked(s.ID, suites, repos)
	}
	return it.judge(ctx, pc, s, outcome)
}

// judge continues after a passed or advisory gate, fails the run on an
// inconclusive one, and applies onFail to a failed blocking one.
func (it *interpreter) judge(ctx workflow.Context, pc int, s config.Step, outcome activities.GateOutcome) (int, string) {
	switch {
	case outcome.Passed || s.Gate.Policy == domain.GateAdvisory:
		return pc + 1, ""
	case outcome.Inconclusive:
		return 0, "gate inconclusive: " + outcome.Summary
	}
	return it.onFail(ctx, pc, s, outcome)
}

// onFail applies a failed blocking gate's onFail: fail the run, escalate to a
// person, or loop back. A loop that has used up maxLoops escalates (FR-WF-4).
func (it *interpreter) onFail(ctx workflow.Context, pc int, s config.Step, outcome activities.GateOutcome) (int, string) {
	failed := "gate failed: " + outcome.Summary
	o := s.Gate.OnFail
	switch {
	case o != nil && o.Action == config.OnFailEscalate:
		return it.escalate(ctx, pc, s, outcome.Summary)
	case o == nil || o.Action != config.OnFailGoto:
		return 0, failed
	}
	if it.loops[s.ID] >= o.MaxLoops {
		exhausted := fmt.Sprintf("%s (looped back to %s %d times, the limit)", outcome.Summary, o.Goto, it.loops[s.ID])
		// Runs recorded before escalation existed failed here.
		if workflow.GetVersion(ctx, "escalate-exhausted-loops", workflow.DefaultVersion, 1) >= 1 {
			return it.escalate(ctx, pc, s, exhausted)
		}
		return 0, "gate failed: " + exhausted
	}
	target, branch := it.locate(o.Goto)
	if target < 0 {
		return 0, fmt.Sprintf("onFail goes to %q, which is not a step", o.Goto)
	}
	it.loops[s.ID]++
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.RecordLoop, it.run.RunID, s.ID, it.loops[s.ID]).Get(ctx, nil); err != nil {
		return 0, "recording the loop failed: " + err.Error()
	}
	it.feedback = fmt.Sprintf("The `%s` check failed on your last commit: %s\n\n%s", s.ID, outcome.Summary, outcome.Feedback)
	it.back = &sentBack{pc: pc, step: s, summary: outcome.Summary, feedback: outcome.Feedback}
	it.only = branch
	return target, ""
}

// locate finds a step by ID: its top-level index, and the branch ID when the
// step is a branch of a parallel group. -1 when there is no such step.
func (it *interpreter) locate(id string) (int, string) {
	for i, s := range it.in.Snapshot.Workflow.Steps {
		if s.ID == id {
			return i, ""
		}
		for _, b := range s.Parallel {
			if b.ID == id {
				return i, id
			}
		}
	}
	return -1, ""
}

func (it *interpreter) action(ctx workflow.Context, s config.Step) string {
	switch s.Action {
	case actionOpenChangeRequest:
	case config.ActionAdoptBranch:
		return it.adopt(ctx, s)
	case config.ActionIssueComment:
		return it.comment(ctx, s)
	default:
		return fmt.Sprintf("action %q is not supported yet", s.Action)
	}
	if it.multi() {
		if !it.anyChanged() {
			return "no agent step has pushed a change to open a change request for"
		}
	} else if !it.session.Pushed {
		return "no agent step has pushed a change to open a change request for"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return err.Error()
	}
	if it.multi() {
		err = it.openChangeRequests(ctx)
	} else {
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.OpenChangeRequest, it.in.Issue, it.run, it.session).Get(ctx, &it.changeRequest)
	}
	it.finishStep(ctx, stepRunID, err == nil)
	if err != nil {
		return "opening the change request failed: " + err.Error()
	}
	return ""
}

// adopt makes the branch the control plane wrote for the run its work (D169):
// a config change has no agent step, but the gates, the protected-path check
// and the merge queue judge the commit an agent step would have pushed.
func (it *interpreter) adopt(ctx workflow.Context, s config.Step) string {
	if workflow.GetVersion(ctx, "config-change", workflow.DefaultVersion, 1) < 1 {
		return "this run cannot adopt a branch"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return err.Error()
	}
	var session activities.SessionResult
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.AdoptBranch, it.in.Issue, it.run).Get(ctx, &session)
	it.finishStep(ctx, stepRunID, err == nil)
	if err != nil {
		return "adopting the branch failed: " + err.Error()
	}
	from := cmp.Or(it.in.Snapshot.BaseSHA, it.in.Issue.BaseBranch)
	it.pushed[s.ID] = [2]string{from, session.CommitSHA}
	if it.multi() {
		// The branch is the primary's (config lives there, D175).
		primary := it.repos[it.in.Issue.PrimaryIndex()]
		primary.pushed[s.ID], primary.head = [2]string{primary.startFrom(), session.CommitSHA}, session.CommitSHA
	}
	it.session, it.feedback, it.back = session, "", nil
	return ""
}

// queueOutcomeTimeout bounds the wait for the merge queue's outcome.
const queueOutcomeTimeout = 7 * 24 * time.Hour

// enqueue puts the run's change request on its repo's merge queue and waits
// for the queue's outcome (D88): the run succeeds once the change request
// merged. A conflict or a failed check after the update loops back to the
// coder when the step's onFail says so (D89); anything else fails the run.
func (it *interpreter) enqueue(ctx workflow.Context, pc int, s config.Step) (int, string) {
	if workflow.GetVersion(ctx, "merge-queue", workflow.DefaultVersion, 1) < 1 {
		return 0, "this run cannot enqueue its change request"
	}
	if it.multi() {
		return it.enqueueRepos(ctx, pc, s)
	}
	if it.in.Issue.Joint != nil && workflow.GetVersion(ctx, "joint-change-set", workflow.DefaultVersion, 1) >= 1 {
		// A member of a change set across issues merges with the others (D199).
		return it.enqueueJoint(ctx, pc, s)
	}
	if it.changeRequest == "" {
		return 0, "no change request was opened to enqueue"
	}
	stepRunID, err := it.startStep(ctx, s.ID, domain.StepAction)
	if err != nil {
		return 0, err.Error()
	}
	attempt := it.attempts[s.ID]
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.EnqueueChangeRequest, activities.EnqueueRequest{
		Issue: it.in.Issue, RunID: it.run.RunID, StepRunID: stepRunID, WorkflowID: workflow.GetInfo(ctx).WorkflowExecution.ID,
		StepID: s.ID, Attempt: attempt, Branch: it.session.Branch, HeadSHA: it.session.CommitSHA,
		Gates: it.queueGates(ctx), Method: cmp.Or(it.in.Snapshot.MergeMethod, domain.MergeSquash),
		CILogs: it.in.Snapshot.CILogs, BatchSize: it.in.Snapshot.MergeBatchSize, BatchWait: it.in.Snapshot.MergeBatchWait,
	}).Get(ctx, nil)
	if err != nil {
		it.finishStep(ctx, stepRunID, false)
		return 0, "enqueueing the change request failed: " + err.Error()
	}

	out, why := it.awaitQueue(ctx, s.ID, attempt)
	it.finishStep(ctx, stepRunID, why == "" && out.Merged())
	switch {
	case why != "":
		return 0, why
	case out.Merged():
		it.merged = true
		return pc + 1, ""
	}
	failed := fmt.Sprintf("merge queue: %s: %s", out.Kind, out.Reason)
	if (out.Kind != QueueOutcomeConflict && out.Kind != QueueOutcomeRed) ||
		workflow.GetVersion(ctx, "merge-queue-loop", workflow.DefaultVersion, 1) < 1 {
		return 0, failed
	}
	// The queue's update may have moved the branch (a merge of the base, or
	// a rebase); the coder continues from the branch head either way.
	return it.loopBack(ctx, s, failed, queueFeedback(it.in.Issue.BaseBranch, out), true)
}

// loopBack sends the change back to the coder when the enqueue step's onFail
// loops and has loops left (D89, D92), with feedback; otherwise the run fails
// with failed. leaveQueue moves the issue out of the queue first.
func (it *interpreter) loopBack(ctx workflow.Context, s config.Step, failed, feedback string, leaveQueue bool) (int, string) {
	return it.sendBackTo(ctx, s.ID, s.OnFail, failed, feedback, leaveQueue)
}

// sendBackTo loops back from step id as o says, when it has loops left.
func (it *interpreter) sendBackTo(ctx workflow.Context, id string, o *config.OnFail, failed, feedback string, leaveQueue bool) (int, string) {
	if o == nil || o.Action != config.OnFailGoto {
		return 0, failed
	}
	if it.loops[id] >= o.MaxLoops {
		return 0, fmt.Sprintf("%s (sent back to %s %d times, the limit)", failed, o.Goto, it.loops[id])
	}
	target, branch := it.locate(o.Goto)
	if target < 0 {
		return 0, fmt.Sprintf("onFail goes to %q, which is not a step", o.Goto)
	}
	it.loops[id]++
	short := workflow.WithActivityOptions(ctx, shortOptions)
	if err := workflow.ExecuteActivity(short, it.a.RecordLoop, it.run.RunID, id, it.loops[id]).Get(ctx, nil); err != nil {
		return 0, "recording the loop failed: " + err.Error()
	}
	if leaveQueue {
		if err := workflow.ExecuteActivity(short, it.a.LeaveQueue, it.in.Issue.IssueID).Get(ctx, nil); err != nil {
			return 0, "leaving the queue failed: " + err.Error()
		}
	}
	it.feedback, it.back = feedback, nil
	it.only = branch
	return target, ""
}

// queueFeedback tells the coder why the merge queue sent the change back.
func queueFeedback(base string, out QueueOutcome) string {
	if out.Kind == QueueOutcomeConflict {
		return fmt.Sprintf("The merge queue could not merge your change: your branch conflicts with `%[1]s` in %[2]s.\n\n"+
			"Fetch and merge `%[1]s` into your branch (`git fetch origin %[1]s && git merge origin/%[1]s`), resolve every conflict and push. "+
			"Where both sides added something, such as interface methods, struct fields, imports, routes or registrations, keep both. "+
			"Run the checks before you push.\n\nWhat each side changed since your branch forked:\n\n%[3]s",
			base, "`"+strings.Join(out.Conflicts, "`, `")+"`", out.Feedback)
	}
	if out.Reset {
		// The queue tested the change together with the ones queued before it and
		// put the branch back where the run left it (D206).
		return fmt.Sprintf("The merge queue tested your change on `%[1]s` together with the change requests queued before it, and a check failed on the result: %[2]s\n\n"+
			"Your branch is back at %[3]s, without those changes; they merge or wait without your change. Fetch and merge `%[1]s` into your branch "+
			"(`git fetch origin %[1]s && git merge origin/%[1]s`), fix the failure, run the checks and push. "+
			"The failure may come from how your change combines with theirs.\n\n%[4]s", base, out.Reason, out.HeadSHA, out.Feedback)
	}
	return fmt.Sprintf("The merge queue brought your branch up to date with `%s` (your branch is now at %s) and a check failed on the result: %s\n\n"+
		"Your branch already contains the update; fix the failure and push.\n\n%s", base, out.HeadSHA, out.Reason, out.Feedback)
}

// awaitQueue waits for the queue's outcome for this execution of the step,
// ignoring outcomes for earlier ones.
func (it *interpreter) awaitQueue(ctx workflow.Context, stepID string, attempt int) (QueueOutcome, string) {
	ch := workflow.GetSignalChannel(ctx, MergeQueueOutcomeSignal)
	timer := workflow.NewTimer(ctx, queueOutcomeTimeout)
	for {
		var out QueueOutcome
		received, expired := false, false
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(ch, func(c workflow.ReceiveChannel, _ bool) { c.Receive(ctx, &out); received = true })
		sel.AddFuture(timer, func(workflow.Future) { expired = true })
		sel.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		sel.Select(ctx)
		switch {
		case ctx.Err() != nil:
			return QueueOutcome{}, "canceled while queued"
		case expired:
			return QueueOutcome{}, fmt.Sprintf("the merge queue gave no outcome within %s", queueOutcomeTimeout)
		case received && out.StepID == stepID && out.Attempt == attempt:
			return out, ""
		}
	}
}

// queueGates are the definition's blocking command gates, which the queue
// re-runs on a commit its update changed (FR-MQ-2). A gate that selects suites
// hands it the queue-phase suites, with where this run's gates passed them
// (M20, D244).
func (it *interpreter) queueGates(ctx workflow.Context) []QueueGate {
	var primary string
	if it.multi() {
		primary = it.in.Issue.Repo
	}
	var sel *activities.SuiteSelection
	if it.in.Snapshot.Suites != nil && workflow.GetVersion(ctx, "queue-suites", workflow.DefaultVersion, 1) >= 1 {
		sel = &activities.SuiteSelection{Suites: it.in.Snapshot.Suites, Repo: it.in.Issue.Repo, Checked: it.checked}
	}
	return activities.QueueGatesOf(it.in.Snapshot.Workflow, primary, sel)
}

// recordChecked remembers the commit each suite of a passed gate passed at, in
// each repository (repos nil: the run's one), for the merge queue to skip
// what it already ran on the head it checks (M20, D244). A suite the gate
// skipped is forgotten: the queue runs it unfiltered.
func (it *interpreter) recordChecked(step string, suites []activities.SuiteRun, repos []activities.GateRepo) {
	if len(suites) == 0 {
		return
	}
	if it.checked == nil {
		it.checked = activities.CheckedSuites{}
	}
	for _, s := range suites {
		key := it.checked.Key(step, s.Name, s.Repo)
		delete(it.checked, key)
		if s.Skip != "" {
			continue
		}
		if repos == nil {
			it.checked[key] = it.session.CommitSHA
			continue
		}
		for _, r := range repos {
			if r.Repo == s.Repo {
				it.checked[key] = r.CommitSHA
			}
		}
	}
}

// mayAnswer reports whether an agent step that pushed nothing ends the run with
// its answer instead of failing (D285): its role says it may, it is the run's
// first pass of the step, and nothing was pushed before it.
func (it *interpreter) mayAnswer(ctx workflow.Context, s config.Step) bool {
	return it.in.Snapshot.Roles[s.Agent.RoleName()].MayAnswer && it.back == nil && it.attempts[s.ID] == 1 &&
		len(it.pushed) == 0 && workflow.GetVersion(ctx, "answer-only", workflow.DefaultVersion, 1) >= 1
}

// postAnswer ends a run whose agent had nothing to change: the answer is
// posted on the issue as the issue.comment action does, and no change request,
// gate or merge follows, so the issue ends done (D285, D271).
func (it *interpreter) postAnswer(ctx workflow.Context, s config.Step) string {
	it.report = it.answer
	if strings.TrimSpace(it.report) == "" {
		it.report = "The agent changed nothing and gave no answer."
	}
	return it.comment(ctx, s)
}
