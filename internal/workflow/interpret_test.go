package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/guard"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

// loopDefinition is a definition the M3 interpreter runs end to end.
const loopDefinition = `
name: fast
version: 2
steps:
  - id: implement
    agent: {role: coder, model: anthropic/claude-opus-5-5}
    timeout: 45m
  - id: checks
    gate: {type: command, run: ["mise run test"], onFail: {goto: implement, maxLoops: 2}}
  - id: style
    gate: {type: command, run: ["mise run lint"], policy: advisory}
  - id: open
    action: change-request.open
`

func loopSnapshot(t *testing.T, def string) snapshot.Snapshot {
	t.Helper()
	w, err := config.ParseWorkflow([]byte(def))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, Roles: rs, Source: ".factory/workflows/fast.yaml", BaseSHA: "base"}
}

// interpretFixture records what the interpreter asked its Activities to do.
type interpretFixture struct {
	env      *testsuite.TestWorkflowEnvironment
	steps    []activities.StepStart
	ended    map[string]bool // step run ID -> succeeded
	sessions []activities.StartRunResult
	gates    []activities.GateRequest
	loops    []string
	finished *activities.FinishInput
	// gate decides each gate's outcome; nil passes everything.
	gate func(req activities.GateRequest) activities.GateOutcome
	// push decides whether the n-th agent session pushes (default true).
	push func(n int) bool
	head string // the branch head after the last push
	// verdict decides an agent-verdict gate; nil passes.
	verdict  func(req activities.VerdictGateRequest) activities.GateOutcome
	verdicts []activities.VerdictGateRequest
	guarded  []activities.GuardRequest
	// protect decides what the change inspection finds; nil finds nothing.
	protect  func(req activities.GuardRequest) guard.Report
	opened   []activities.HumanGateRequest
	closed   []activities.HumanGateClose
	extended []string
	// sessionTime is how long each agent session takes; sessionStatus how it
	// ends (default succeeded).
	sessionTime   time.Duration
	sessionStatus string
	interventions []activities.Intervention
	// enqueued records the enqueue requests; queue answers each with an
	// outcome signal an hour later (nil: merged). stale, when set, is
	// signaled first, for an earlier execution of the step.
	enqueued []activities.EnqueueRequest
	queue    func(req activities.EnqueueRequest) QueueOutcome
	stale    *QueueOutcome
	// submitted records the change sets handed to the coordinator (D179); set
	// decides a set's outcome (nil: from queue, member by member).
	submitted []activities.SubmitSetRequest
	set       func(req activities.SubmitSetRequest) ChangeSetOutcome
	// submitErr fails handing a set over; releasedSets are the sets the run
	// then ended itself; staleSet, when set, is a set outcome of an earlier run
	// of the issue, signaled first, for the same step and attempt.
	submitErr    error
	releasedSets []activities.ReleaseSetRequest
	staleSet     *ChangeSetOutcome
	left         int // LeaveQueue calls
	// closedCR records CloseChangeRequest comments.
	closedCR []string
	// findings is what an investigating session answers; findingsFor, when
	// set, answers per investigation (from 1).
	findings    string
	findingsFor func(n int) string
	// report is what an investigating session of a role returning an
	// investigation report answers (nil: a valid one); comments records what
	// issue.comment posted and commentErr fails it (M21, D271).
	report     *string
	comments   []activities.CommentRequest
	commentErr error
	// testsChecked records the tests-unchanged gate's requests; testsChanged
	// decides them (nil passes).
	testsChecked []activities.TestsUnchangedRequest
	testsChanged func(req activities.TestsUnchangedRequest) activities.GateOutcome
	// preserved records preserve gate requests; preserve decides them (nil passes).
	preserved []activities.PreserveRequest
	preserve  func(req activities.PreserveRequest) activities.GateOutcome
	// benchmarked records benchmark gate requests (M21, D272); benchmark decides them (nil passes).
	benchmarked []activities.BenchmarkRequest
	benchmark   func(req activities.BenchmarkRequest) activities.GateOutcome
	// mu guards what Activities record: a group of writers runs them at
	// the same time (D122).
	mu sync.Mutex
	// mainSessions counts the sessions on the issue's branch, which name
	// their commits sha<n>; a side writer's commit is side-<step run>.
	mainSessions int
	// statusFor, when set, says how a session ends ("" succeeds).
	statusFor func(run activities.StartRunResult) string
	// updates records branch updates; update decides them (nil: updated
	// to merged-<n>).
	updates []activities.BranchUpdateRequest
	update  func(req activities.BranchUpdateRequest) activities.BranchUpdateResult
	// ci decides the provider checks a preview gate waits for (nil passes).
	// previewOps records the preview Activities called, as op@head;
	// previews the details each preview gate recorded. noRoom, notReady and
	// verifyPreview decide the preview (nil or empty: it runs and passes).
	ci            func(req activities.ProviderChecksRequest) activities.GateOutcome
	previewOps    []string
	previews      []domain.PreviewDetails
	noRoom        string
	notReady      string
	verifyPreview func(req activities.PreviewRequest) activities.Verification
	removeFails   bool
	// unchanged, when set, says which sessions push nothing; they end with a
	// report naming their step run.
	unchanged func(run activities.StartRunResult) bool
	// adopted records the branches AdoptBranch took (D169).
	adopted []string
	// input, when set, is the issue the run is for instead of testInput; an
	// issue across several repositories (M15, D175) then has its sessions
	// report each repository, which pushes unless pushRepo says it does not
	// (n counts the sessions on the issue's branch, repo is the index).
	input    *activities.IssueRunInput
	pushRepo func(n, repo int) bool
	// opens records the issues change requests were opened for, by URL.
	opens []activities.IssueRunInput
	// parts records the parts of a change set across issues the run handed over
	// (D199); joint decides each one's outcome (nil: the set merged).
	parts   []activities.JointPartRequest
	joint   func(req activities.JointPartRequest) ChangeSetOutcome
	partErr error
	// images records the branches the several-repository image was asked for.
	images []string
	// suiteFilters records the requests to choose the suites a change calls
	// for (M20, D243); filter decides them (nil: every suite runs).
	suiteFilters []activities.SuiteFilterRequest
	filter       func(req activities.SuiteFilterRequest) []activities.SuiteRun
	// A delegating run (M21, D274): refusal is what CheckDelegation answers
	// (empty: the issue may be delegated), breakdown what the lead session
	// returns, proposeReason what ProposePlan answers; proposed records what it
	// was asked to record.
	refusal       string
	breakdown     string
	proposeReason string
	proposed      []activities.ProposeRequest
}

func newInterpretFixture(t *testing.T, opts ...func(*interpretFixture)) *interpretFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &interpretFixture{env: s.NewTestWorkflowEnvironment(), ended: map[string]bool{}}
	for _, o := range opts {
		o(f)
	}
	in := testInput
	if f.input != nil {
		in = *f.input
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.StartWorkflowRun, mock.Anything, in, mock.Anything).Return(
		activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil)
	f.env.OnActivity(a.StartStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepStart) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.steps = append(f.steps, in)
		return fmt.Sprintf("sr-%s-%d", in.StepID, in.Attempt), nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ended[in.StepRunID] = in.Succeeded
		return nil
	})
	f.env.OnActivity(a.EnsureToolchainImage, mock.Anything, in).Return(toolchainRef, nil)
	f.env.OnActivity(a.EnsureStepImage, mock.Anything, in, testRun.RunID, mock.Anything).Return(toolchainRef, nil)
	f.env.OnActivity(a.LaunchAgentPod, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
		return activities.AgentPod{Name: "pod-" + run.StepRunID, IP: "10.0.0.1"}, nil
	})
	f.env.OnActivity(a.RunAgentSession, mock.Anything, in, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sessions = append(f.sessions, run)
		if f.statusFor != nil {
			if st := f.statusFor(run); st != "" {
				return activities.SessionResult{Status: st, Reason: "stopped"}, nil
			}
		}
		if f.sessionStatus != "" {
			return activities.SessionResult{Status: f.sessionStatus, Reason: "stopped"}, nil
		}
		if f.unchanged != nil && f.unchanged(run) {
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: f.head, Result: "Nothing to change: report of " + run.StepRunID}, nil
		}
		if run.Branch != testRun.Branch { // a side writer (D122)
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: "side-" + run.StepRunID, Pushed: true}, nil
		}
		f.mainSessions++
		n := f.mainSessions
		if run.Step.Contract == config.ContractIssueBreakdown && f.breakdown != "" { // a lead reads and pushes nothing
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, Result: f.breakdown}, nil
		}
		if run.Step.Contract == config.ContractInvestigationReport { // an investigator reads and pushes nothing
			result := testReport
			if f.report != nil {
				result = *f.report
			}
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, Result: result}, nil
		}
		if run.Step.Contract == config.ContractBugFindings { // an investigator reads and pushes nothing
			result := f.findings
			if f.findingsFor != nil {
				investigations := 0
				for _, s := range f.sessions {
					if s.Step.Contract == config.ContractBugFindings {
						investigations++
					}
				}
				result = f.findingsFor(investigations)
			}
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, Result: result}, nil
		}
		if run.Step.Contract != "" { // a reviewer checks out the head and pushes nothing
			return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: f.head,
				Result: `{"verdict":"pass","findings":[]}`}, nil
		}
		if len(in.Repos) > 1 {
			// Each repository's commit is r<repo>-sha<n>; the primary's is the top level's.
			res := activities.SessionResult{Status: "succeeded", Branch: run.Branch}
			for i, r := range in.Repos {
				pushed := f.pushRepo == nil || f.pushRepo(n, i)
				sha := run.Step.Heads[i]
				if pushed {
					sha = fmt.Sprintf("r%d-sha%d", i, n)
				}
				if sha == "" {
					sha = fmt.Sprintf("r%d-base", i)
				}
				res.Repos = append(res.Repos, activities.RepoSessionResult{Repo: r.FullName, Branch: run.Branch, CommitSHA: sha, Pushed: pushed})
			}
			p := res.Repos[in.PrimaryIndex()]
			res.CommitSHA, res.Pushed, f.head = p.CommitSHA, p.Pushed, p.CommitSHA
			return res, nil
		}
		pushed := f.push == nil || f.push(n)
		if pushed {
			f.head = fmt.Sprintf("sha%d", n)
		}
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: fmt.Sprintf("sha%d", n), Pushed: pushed}, nil
	}).After(f.sessionTime)
	f.env.OnActivity(a.UpdateBranch, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.updates = append(f.updates, req)
		if f.update != nil {
			return f.update(req), nil
		}
		f.head = fmt.Sprintf("merged-%d", len(f.updates))
		return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: f.head}, nil
	})
	f.env.OnActivity(a.InterveneSession, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.AgentPod, in activities.Intervention) (bool, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.interventions = append(f.interventions, in)
		return true, nil
	})
	f.env.OnActivity(a.RunVerdictGate, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.VerdictGateRequest) (activities.GateOutcome, error) {
		f.verdicts = append(f.verdicts, req)
		if f.verdict != nil {
			return f.verdict(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "code-reviewer: pass"}, nil
	})
	f.env.OnActivity(a.DeleteAgentPod, mock.Anything, mock.Anything).Return(nil)
	f.env.OnActivity(a.AdoptBranch, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.SessionResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.adopted = append(f.adopted, run.Branch)
		f.head = "cfg1"
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: "cfg1", Pushed: true}, nil
	})
	f.env.OnActivity(a.RunGate, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.GateRequest) (activities.GateOutcome, error) {
		f.gates = append(f.gates, req)
		if f.gate != nil {
			return f.gate(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "all checks passed"}, nil
	})
	f.env.OnActivity(a.FilterSuites, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.SuiteFilterRequest) ([]activities.SuiteRun, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.suiteFilters = append(f.suiteFilters, req)
		if f.filter != nil {
			return f.filter(req), nil
		}
		var out []activities.SuiteRun
		for _, r := range req.Repos {
			for _, s := range r.Suites {
				out = append(out, activities.SuiteRun{Name: s.Name, Repo: r.Repo, Commands: s.Run, Timeout: time.Duration(s.Timeout), Services: s.Services})
			}
		}
		return out, nil
	})
	f.env.OnActivity(a.RecordLoop, mock.Anything, testRun.RunID, mock.Anything, mock.Anything).Return(func(_ context.Context, _, gate string, loops int) error {
		f.loops = append(f.loops, fmt.Sprintf("%s=%d", gate, loops))
		return nil
	})
	f.env.OnActivity(a.DetectProtectedChanges, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.GuardRequest) (guard.Report, error) {
		f.guarded = append(f.guarded, req)
		if f.protect != nil {
			return f.protect(req), nil
		}
		return guard.Report{}, nil
	})
	f.env.OnActivity(a.OpenHumanGate, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.HumanGateRequest) error {
		f.opened = append(f.opened, req)
		return nil
	})
	f.env.OnActivity(a.CloseHumanGate, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.HumanGateClose) error {
		f.closed = append(f.closed, in)
		return nil
	})
	f.env.OnActivity(a.ExtendHumanGate, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, id string, _ time.Time) error {
		f.extended = append(f.extended, id)
		return nil
	})
	f.env.OnActivity(a.EnsureReposStepImage, mock.Anything, in, testRun.RunID, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, _, _, branch string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.images = append(f.images, branch)
		return toolchainRef, nil
	})
	f.env.OnActivity(a.OpenChangeRequest, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, issue activities.IssueRunInput, _ activities.StartRunResult, _ activities.SessionResult) (string, error) {
		f.opens = append(f.opens, issue)
		if len(in.Repos) > 1 {
			return fmt.Sprintf("https://github.com/%s/pull/9", issue.Repo), nil
		}
		return "https://github.com/acme/app/pull/9", nil
	})
	f.env.OnActivity(a.EnqueueChangeRequest, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.EnqueueRequest) error {
		f.enqueued = append(f.enqueued, req)
		out := QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
		if f.queue != nil {
			out = f.queue(req)
		}
		out.StepID, out.Attempt = req.StepID, req.Attempt
		if f.stale != nil {
			stale := *f.stale
			f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueOutcomeSignal, stale) }, 30*time.Minute)
		}
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(MergeQueueOutcomeSignal, out) }, time.Hour)
		return nil
	})
	// A change set (D179): each member is answered as an enqueue request is, and
	// the set as the coordinator would answer it: every member merged, or the
	// first that did not leaves the others unmerged. set, when given, decides.
	f.env.OnActivity(a.ReleaseChangeSet, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseSetRequest) error {
		f.releasedSets = append(f.releasedSets, req)
		return nil
	})
	f.env.OnActivity(a.SubmitChangeSet, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.SubmitSetRequest) (string, error) {
		f.submitted = append(f.submitted, req)
		if f.submitErr != nil {
			return "", f.submitErr
		}
		first := req.Members[0]
		setID := fmt.Sprintf("set-%d", len(f.submitted))
		out := activities.ChangeSetOutcome{SetID: setID, StepID: first.StepID, Attempt: first.Attempt, Kind: activities.SetOutcomeMerged}
		var failed *QueueOutcome
		for _, m := range req.Members {
			er := activities.EnqueueRequest{Issue: m.Issue, RunID: req.RunID, StepRunID: m.StepRunID, WorkflowID: req.WorkflowID, StepID: m.StepID,
				Attempt: m.Attempt, Branch: m.Branch, HeadSHA: m.HeadSHA, Gates: req.Gates, Method: req.Method, CILogs: req.CILogs}
			f.enqueued = append(f.enqueued, er)
			q := QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
			if f.queue != nil {
				q = f.queue(er)
			}
			if !q.Merged() && failed == nil {
				failed = &q
				out.Repo = m.Issue.Repo
			}
			out.Members = append(out.Members, activities.MemberResult{Repo: m.Issue.Repo, Dir: m.Dir, Merged: q.Merged(), MergeSHA: q.MergeSHA})
		}
		if failed != nil {
			out.Kind, out.Reason, out.Feedback, out.Conflicts, out.HeadSHA = failed.Kind, failed.Reason, failed.Feedback, failed.Conflicts, failed.HeadSHA
			for i := range out.Members {
				out.Members[i].Merged = false
			}
		}
		if f.set != nil {
			out = f.set(req)
			out.SetID, out.StepID, out.Attempt = setID, first.StepID, first.Attempt
		}
		if f.staleSet != nil {
			stale := *f.staleSet
			f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetOutcomeSignal, stale) }, 30*time.Minute)
		}
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetOutcomeSignal, out) }, time.Hour)
		return setID, nil
	})
	// A part of a change set across issues (D199): the coordinator answers it as
	// the run's own outcome, under the run, step and attempt it was handed over
	// at; joint, when given, decides (nil: merged).
	f.env.OnActivity(a.SubmitJointPart, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.JointPartRequest) error {
		f.parts = append(f.parts, req)
		if f.partErr != nil {
			return temporal.NewNonRetryableApplicationError(f.partErr.Error(), "test", nil)
		}
		out := ChangeSetOutcome{Kind: activities.SetOutcomeMerged}
		if f.joint != nil {
			out = f.joint(req)
		}
		out.SetID, out.RunID, out.StepID, out.Attempt = "set-"+req.StepID, req.RunID, req.StepID, req.Attempt
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetOutcomeSignal, out) }, time.Hour)
		return nil
	})
	f.env.OnActivity(a.RecordFindings, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.FindingsRequest) (activities.FindingsResult, error) {
		found, err := domain.ParseBugFindings([]byte(req.Result))
		if err != nil {
			return activities.FindingsResult{Error: err.Error()}, nil
		}
		return activities.FindingsResult{Findings: found}, nil
	})
	f.env.OnActivity(a.CheckDelegation, mock.Anything, in).Return(func(context.Context, activities.IssueRunInput) (string, error) {
		return f.refusal, nil
	})
	f.env.OnActivity(a.ProposePlan, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ProposeRequest) (string, error) {
		f.proposed = append(f.proposed, req)
		return f.proposeReason, nil
	})
	f.env.OnActivity(a.RecordReport, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReportRequest) (activities.ReportResult, error) {
		r, err := domain.ParseInvestigationReport([]byte(req.Result))
		if err != nil {
			return activities.ReportResult{Error: err.Error()}, nil
		}
		return activities.ReportResult{Markdown: r.Markdown()}, nil
	})
	f.env.OnActivity(a.CommentOnIssue, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.CommentRequest) error {
		f.comments = append(f.comments, req)
		if f.commentErr != nil {
			return temporal.NewNonRetryableApplicationError(f.commentErr.Error(), "test", nil)
		}
		return nil
	})
	f.env.OnActivity(a.CheckTestsUnchanged, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.TestsUnchangedRequest) (activities.GateOutcome, error) {
		f.testsChecked = append(f.testsChecked, req)
		if f.testsChanged != nil {
			return f.testsChanged(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "no existing test file changed"}, nil
	})
	f.env.OnActivity(a.CheckPreserved, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.PreserveRequest) (activities.GateOutcome, error) {
		f.preserved = append(f.preserved, req)
		if f.preserve != nil {
			return f.preserve(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}, nil
	})
	f.env.OnActivity(a.RunBenchmarkGate, mock.Anything, in, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, req activities.BenchmarkRequest) (activities.GateOutcome, error) {
		f.benchmarked = append(f.benchmarked, req)
		if f.benchmark != nil {
			return f.benchmark(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}, nil
	})
	f.env.OnActivity(a.CloseChangeRequest, mock.Anything, in, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, _, comment string) error {
		f.closedCR = append(f.closedCR, comment)
		return nil
	})
	f.env.OnActivity(a.LeaveQueue, mock.Anything, in.IssueID).Return(func(context.Context, string) error {
		f.left++
		return nil
	})
	f.env.OnActivity(a.AwaitProviderChecks, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ProviderChecksRequest) (activities.GateOutcome, error) {
		f.previewOps = append(f.previewOps, "ci@"+req.HeadSHA)
		if f.ci != nil {
			return f.ci(req), nil
		}
		return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "the repo's CI passed (2 checks)"}, nil
	})
	f.env.OnActivity(a.PublishPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) (activities.PreviewPublished, error) {
		f.previewOps = append(f.previewOps, "publish@"+req.HeadSHA)
		if f.noRoom != "" {
			return activities.PreviewPublished{ChangeRequest: 9, NoRoom: f.noRoom}, nil
		}
		return activities.PreviewPublished{ChangeRequest: 9, State: json.RawMessage(`{"commit":"c1"}`)}, nil
	})
	f.env.OnActivity(a.AwaitPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) (activities.StageStatus, error) {
		f.previewOps = append(f.previewOps, "await@"+req.HeadSHA)
		if f.notReady != "" {
			return activities.StageStatus{Reason: f.notReady}, nil
		}
		return activities.StageStatus{Ready: true}, nil
	})
	f.env.OnActivity(a.VerifyPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) (activities.Verification, error) {
		f.previewOps = append(f.previewOps, "verify@"+req.HeadSHA)
		if f.verifyPreview != nil {
			return f.verifyPreview(req), nil
		}
		return activities.Verification{Passed: true, Summary: "219 tests passed"}, nil
	})
	f.env.OnActivity(a.RemovePreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) error {
		f.previewOps = append(f.previewOps, "remove@"+req.HeadSHA)
		if f.removeFails {
			return temporal.NewNonRetryableApplicationError("github: 502", "test", nil)
		}
		return nil
	})
	f.env.OnActivity(a.FinishPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, res activities.PreviewResult) (activities.GateOutcome, error) {
		f.previews = append(f.previews, res.Details)
		return activities.PreviewOutcome(res.StepRunID, res.Details), nil
	})
	f.env.OnActivity(a.FinishRun, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.FinishInput) error {
		f.finished = &in
		return nil
	})
	return f
}

func (f *interpretFixture) run(t *testing.T, snap snapshot.Snapshot) IssueRunResult {
	t.Helper()
	issue := testInput
	if f.input != nil {
		issue = *f.input
	}
	f.env.ExecuteWorkflow(Interpret, InterpretInput{Issue: issue, Snapshot: snap})
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var out IssueRunResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	if f.finished == nil || f.finished.Succeeded != out.Succeeded || f.finished.Reason != out.Reason || f.finished.StepRunID != "" {
		t.Fatalf("FinishRun = %+v, result %+v", f.finished, out)
	}
	return out
}

func (f *interpretFixture) stepIDs() string {
	var ids []string
	for _, s := range f.steps {
		ids = append(ids, fmt.Sprintf("%s/%d", s.StepID, s.Attempt))
	}
	return strings.Join(ids, " ")
}

func TestInterpretRunsTheDefinition(t *testing.T) {
	f := newInterpretFixture(t)
	out := f.run(t, loopSnapshot(t, loopDefinition))
	if !out.Succeeded || out.ChangeRequestURL != "https://github.com/acme/app/pull/9" {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 style/1 open/1" {
		t.Errorf("steps = %s", got)
	}
	if !f.ended["sr-implement-1"] || !f.ended["sr-open-1"] {
		t.Errorf("ended = %v", f.ended)
	}

	t.Run("agent step gets its role, model and timeout from the snapshot", func(t *testing.T) {
		s := f.sessions[0]
		if s.Step == nil || s.Step.StepID != "implement" || s.Step.Role != "coder" || s.Step.Model != "claude-opus-5-5" ||
			s.Step.Timeout.Minutes() != 45 || !strings.Contains(s.Step.SystemPrompt, "coding agent") || s.ToolchainImage != toolchainRef {
			t.Errorf("session run = %+v step %+v", s, s.Step)
		}
	})
	t.Run("gates check the pushed commit with the definition's commands", func(t *testing.T) {
		if len(f.gates) != 2 || f.gates[0].CommitSHA != "sha1" || f.gates[0].Commands[0] != "mise run test" || f.gates[1].StepID != "style" {
			t.Errorf("gates = %+v", f.gates)
		}
	})
}

// M3 acceptance: a failed gate loops back to implement with what it found.
func TestInterpretLoopsBackWithFeedback(t *testing.T) {
	f := newInterpretFixture(t)
	f.gate = func(req activities.GateRequest) activities.GateOutcome {
		if req.StepID == "checks" && req.CommitSHA == "sha1" {
			return activities.GateOutcome{Summary: "mise run test exited 1", Feedback: "`mise run test` exited 1.\n--- FAIL: TestSearch"}
		}
		return activities.GateOutcome{Passed: true}
	}
	out := f.run(t, loopSnapshot(t, loopDefinition))
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 implement/2 checks/2 style/1 open/1" {
		t.Errorf("steps = %s", got)
	}
	if len(f.loops) != 1 || f.loops[0] != "checks=1" {
		t.Errorf("loops recorded = %v", f.loops)
	}
	if fb := f.sessions[0].Step.Feedback; fb != "" {
		t.Errorf("first attempt got feedback %q", fb)
	}
	if fb := f.sessions[1].Step.Feedback; !strings.Contains(fb, "`checks` check failed") || !strings.Contains(fb, "TestSearch") {
		t.Errorf("second attempt feedback = %q", fb)
	}
	if f.gates[1].CommitSHA != "sha2" {
		t.Errorf("the second gate checked %s, want the new commit", f.gates[1].CommitSHA)
	}
}

// FR-WF-4: a loop that used up maxLoops escalates to a human; nobody deciding
// within the default timeout fails the run.
func TestInterpretEscalatesAtMaxLoops(t *testing.T) {
	f := newInterpretFixture(t)
	f.gate = func(req activities.GateRequest) activities.GateOutcome {
		return activities.GateOutcome{Passed: req.StepID != "checks", Summary: "mise run test exited 1"}
	}
	out := f.run(t, loopSnapshot(t, loopDefinition))
	if out.Succeeded || out.Reason != "step checks: gate failed: mise run test exited 1 (looped back to implement 2 times, the limit); "+
		"escalated to a human, no human decision within 72h0m0s" {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 implement/2 checks/2 implement/3 checks/3 checks-escalation/1" {
		t.Errorf("steps = %s", got)
	}
	if len(f.opened) != 1 || !strings.Contains(f.opened[0].Reason, "Approve to accept the change anyway") || f.opened[0].CommitSHA != "sha3" ||
		len(f.closed) != 1 || f.closed[0].Status != domain.ApprovalTimedOut {
		t.Errorf("opened %+v, closed %+v", f.opened, f.closed)
	}
	if strings.Join(f.loops, ",") != "checks=1,checks=2" {
		t.Errorf("loops = %v", f.loops)
	}
}

func TestInterpretFailures(t *testing.T) {
	t.Run("a failing gate with onFail fail ends the run", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.gate = func(activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{Summary: "mise run test exited 2"}
		}
		out := f.run(t, loopSnapshot(t, strings.Replace(loopDefinition, "onFail: {goto: implement, maxLoops: 2}", "onFail: fail", 1)))
		if out.Succeeded || out.Reason != "step checks: gate failed: mise run test exited 2" || f.stepIDs() != "implement/1 checks/1" {
			t.Fatalf("result = %+v, steps %s", out, f.stepIDs())
		}
	})
	t.Run("an agent that pushes nothing fails before any gate", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.push = func(int) bool { return false }
		out := f.run(t, loopSnapshot(t, loopDefinition))
		if out.Succeeded || out.Reason != "step implement: agent session made no changes" || len(f.gates) != 0 || f.ended["sr-implement-1"] {
			t.Fatalf("result = %+v, gates %v", out, f.gates)
		}
	})
	t.Run("an invalid configuration fails the run without steps", func(t *testing.T) {
		f := newInterpretFixture(t)
		const problem = "snapshot: invalid project configuration: workflow \"nope\" is neither in .factory/workflows nor built in"
		out := f.run(t, snapshot.Snapshot{Error: problem})
		if out.Succeeded || out.Reason != problem || len(f.steps) != 0 {
			t.Fatalf("result = %+v, steps %s", out, f.stepIDs())
		}
	})
}

func TestCheckSupported(t *testing.T) {
	if err := CheckSupported(loopSnapshot(t, loopDefinition).Workflow); err != nil {
		t.Fatalf("loop definition: %v", err)
	}
	def, err := workflows.Get(workflows.Default)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSupported(def); err != nil {
		t.Errorf("default-build: %v", err)
	}
	escalating := loopSnapshot(t, strings.Replace(loopDefinition, "onFail: {goto: implement, maxLoops: 2}", "onFail: escalate", 1))
	human := loopSnapshot(t, strings.Replace(loopDefinition, "  - id: open\n", "  - id: approve\n    gate: {type: human}\n  - id: open\n", 1))
	for _, w := range []config.Workflow{escalating.Workflow, human.Workflow} {
		if err := CheckSupported(w); err != nil {
			t.Errorf("%s: %v", w.Name, err)
		}
	}
	unsupported := config.Workflow{Name: "x", Steps: []config.Step{{ID: "ship", Action: "release.create"}}}
	if err := CheckSupported(unsupported); err == nil {
		t.Error("an unimplemented action is supported")
	}
	// M7 (D126): the interpreter runs preview gates.
	preview := config.Workflow{Name: "p", Steps: []config.Step{{ID: "preview", Gate: &config.Gate{Type: domain.GatePreview}}}}
	if err := CheckSupported(preview); err != nil {
		t.Errorf("preview gate: %v", err)
	}
}

// interpretHistories are recorded histories of Interpret (record_test.go), oldest
// first. Each must keep replaying (invariant 3, FR-WF-6); a failure means a
// change broke determinism and needs workflow.GetVersion.
var interpretHistories = []struct{ file, what string }{
	{"testdata/interpret_loop_then_success.json", "M3: command gate fails, loop back to implement, change request"},
	{"testdata/interpret_loops_exhausted.json", "M3: command gate fails until maxLoops is used up"},
	{"testdata/interpret_default_build_review_loop.json", "M3: default-build, reviewer fails, loop back to implement"},
	{"testdata/interpret_human_gate_approved.json", "M3: human gate after the change request, approved by signal"},
	{"testdata/interpret_loops_exhausted_escalated.json", "M3: escalate-exhausted-loops version, escalation approved"},
	{"testdata/interpret_protected_changes_approved.json", "M3: protected-changes version, forced human gate approved"},
	{"testdata/interpret_steer_then_abort.json", "M4: step-interventions version, a steer then an abort fail the run"},
	{"testdata/interpret_question_answered.json", "M4: step-answers version, a question answered by signal"},
	{"testdata/interpret_default_build_merged.json", "M6: merge-queue version, protected change approved, then merged by the queue"},
	{"testdata/interpret_queue_conflict_then_merged.json", "M6: merge-queue-loop version, a conflict sent back to the coder, then merged"},
	{"testdata/interpret_merge_approval_changes_requested.json", "M6: merge-approval version, changes requested, then approved and merged"},
	{"testdata/interpret_image_build_events.json", "M6: image-build-events version, agent steps resolve their image as themselves"},
	{"testdata/interpret_investigate_testable.json", "M6: bug-findings version, a testable bug is investigated, reproduced and fixed"},
	{"testdata/interpret_bug_testable.json", "M6: bug-gates version, a test that must fail, then a fix that keeps it"},
	{"testdata/interpret_concurrent_writers.json", "M7: concurrent-writers version, two writers at once, the side branch merged, a loop back to the coder"},
	{"testdata/interpret_preview_gate.json", "M7: preview-gate version, a head fails its suite in a preview, the next passes and merges"},
	{"testdata/interpret_disputed_tests.json", "M7: disputed-changes version, the coder sent back changes nothing, the test writer fixes its tests"},
	{"testdata/interpret_side_writer_no_changes.json", "M20: side-writer-no-changes version, the side writer has nothing to add on the first pass and the run goes on to its gates"},
	{"testdata/interpret_side_writer_no_changes_multi_repo.json", "M20: side-writer-no-changes-seq version, across two repositories the side writer has nothing to add on the first pass and the run goes on to its gates"},
	{"testdata/interpret_multi_repo.json", "M15: multi-repo version, a change in both repositories of a project, each gated in its own image, approved as protected and merged through each repository's queue"},
	{"testdata/interpret_multi_repo_primary_gate.json", "M15: primary-gates version, the project's e2e gate runs in the primary alone while the checks run in both repositories"},
	{"testdata/interpret_multi_repo_change_set.json", "M15: change-sets version, the two change requests handed to the project's coordinator as one set and merged together"},
	{"testdata/interpret_multi_repo_change_set_reverted.json", "M15: change-sets version, a set whose merge failed after the first member merged was reverted, sent back to the coder, and merged the second time"},
	{"testdata/interpret_config_change.json", "M14: config-change version, a branch the control plane wrote is checked, approved as a protected change and merged"},
	{"testdata/interpret_sub_issue_repository.json", "M15.1: a sub-issue runs in its own repository alone, its change request merged through that repository's queue"},
	{"testdata/interpret_joint_change_set.json", "M15.1: a member of a change set across issues is released once for another member failing, takes its place again, and merges with the set"},
	{"testdata/interpret_open_issue.json", "M15: open-issue version, a coder whose role opens follow-up issues runs with the tool"},
	{"testdata/interpret_suite_gates.json", "M20: suite-gates version, a command gate selects the project's suites by phase, one skipped for its paths, the first run fails and the loop back fixes it"},
	{"testdata/interpret_queue_suites.json", "M20: queue-suites version, the gate's suites recorded with where they passed (web skipped for its paths) and handed to the merge queue, which merges"},
	{"testdata/interpret_verify_map.json", "M20: verify-prove version, a map written by the mapper is proved by a Verify run as a child workflow on the branch, approved as a protected change and merged"},
	{"testdata/interpret_verify_map_loop.json", "M20: verify-prove version, the first proof finds no journey that passed, the map goes back to the mapper and the second proof passes"},
	{"testdata/interpret_delegate.json", "M21: plan-propose version, the delegate workflow's lead returns a breakdown, plan.propose records it and the run ends delegated"},
	{"testdata/interpret_investigate_report.json", "M21: investigation-report and issue-comment versions, an investigator reports, the report is posted on the issue and the run ends with no change request"},
	{"testdata/interpret_verify_map_current.json", "D284: answer-only version, a mapper that finds the map current pushes nothing, its answer is posted on the issue and the run ends with no change request"},
	{"testdata/interpret_refactor_tests_unchanged.json", "M21: tests-unchanged version, a refactoring that rewrote an existing test goes back to the coder, then passes and merges"},
	{"testdata/interpret_benchmark_gate.json", "M21: benchmark-gate version, the first commit shows no gain over the base and goes back to the coder, the second is kept"},
}

func TestInterpretReplaysRecordedHistories(t *testing.T) {
	for _, h := range interpretHistories {
		t.Run(h.what, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(Interpret)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, h.file); err != nil {
				t.Fatalf("replay %s: %v", h.file, err)
			}
		})
	}
}

func defaultBuildSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	return builtInSnapshot(t, workflows.Default)
}

// builtInSnapshot is the snapshot of a run of a built-in workflow.
func builtInSnapshot(t *testing.T, name string) snapshot.Snapshot {
	t.Helper()
	w, err := workflows.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base"}
}

// M3 acceptance: default-build runs end to end, the reviewer reading the
// commit the checks passed.
func TestInterpretDefaultBuild(t *testing.T) {
	f := newInterpretFixture(t)
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 code-reviewer/1 review/1 open-change-request/1 merge/1" {
		t.Errorf("steps = %s", got)
	}
	if !out.Merged || f.finished == nil || !f.finished.Merged || !f.ended["sr-merge-1"] {
		t.Errorf("result %+v, finished %+v: the queue merged, so the issue is merged", out, f.finished)
	}
	rev := f.sessions[1].Step
	if rev.StepID != "code-reviewer" || rev.Contract != "review-verdict" || !slices.Contains(rev.AllowedTools, "bash:readonly") || rev.Feedback != "" {
		t.Errorf("reviewer step = %+v", rev)
	}
	if coder := f.sessions[0].Step; coder.Contract != "" || len(coder.AllowedTools) != 0 {
		t.Errorf("coder step = %+v", coder)
	}
	if len(f.verdicts) != 1 {
		t.Fatalf("verdict gates = %d", len(f.verdicts))
	}
	v := f.verdicts[0]
	if v.StepID != "review" || v.Require != "all" || v.CommitSHA != "sha1" || len(v.Reviews) != 1 ||
		v.Reviews[0].CommitSHA != "sha1" || !strings.Contains(v.Reviews[0].Result, `"verdict":"pass"`) {
		t.Errorf("verdict request = %+v", v)
	}
	if !f.ended["sr-code-reviewer-1"] {
		t.Errorf("reviewer step not ended as succeeded: %v", f.ended)
	}
	if len(f.guarded) != 1 || len(f.opened) != 0 {
		t.Errorf("a clean change is inspected once and needs no human: guarded %+v, opened %+v", f.guarded, f.opened)
	}
}

// D177: a step is offered the open-issue tool when its role opts in, and only
// then; the built-in coder and code-reviewer do, the other roles do not.
func TestInterpretOffersOpenIssueToRolesThatOptIn(t *testing.T) {
	f := newInterpretFixture(t)
	snap := defaultBuildSnapshot(t)
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	if coder, reviewer := f.sessions[0].Step, f.sessions[1].Step; !coder.OpenIssue || !reviewer.OpenIssue {
		t.Errorf("coder %+v, reviewer %+v: want both offered open-issue", coder, reviewer)
	}

	off := newInterpretFixture(t)
	for name, r := range snap.Roles {
		r.OpenIssue = false
		snap.Roles[name] = r
	}
	if out := off.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	for _, s := range off.sessions {
		if s.Step.OpenIssue {
			t.Errorf("step %s was offered open-issue by a role that does not opt in", s.Step.StepID)
		}
	}
}

// M21 (D276): a step carries the pod size its run's snapshot holds for its
// role, and a snapshot without sizes (every run before M21) gives none, so
// recorded histories replay with the same activity inputs.
func TestInterpretCarriesTheRoleSizeOfTheSnapshot_M21(t *testing.T) {
	snap := defaultBuildSnapshot(t)
	snap.RoleSizes = map[string]sizing.Size{"coder": {CPURequest: "300m", CPULimit: "1", Memory: "1536Mi"}}
	f := newInterpretFixture(t)
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	coder, reviewer := f.sessions[0].Step, f.sessions[1].Step
	if coder.Size == nil || *coder.Size != snap.RoleSizes["coder"] {
		t.Errorf("coder size = %+v, want the snapshot's", coder.Size)
	}
	if reviewer.Size != nil {
		t.Errorf("reviewer size = %+v, want none: the project sized only the coder", reviewer.Size)
	}

	plain := newInterpretFixture(t)
	if out := plain.run(t, defaultBuildSnapshot(t)); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	for _, s := range plain.sessions {
		if s.Step.Size != nil {
			t.Errorf("step %s has size %+v in a snapshot without sizes", s.Step.StepID, s.Step.Size)
		}
	}
}

// D177: the roles that must not open issues.
func TestBuiltInRolesOpenIssues(t *testing.T) {
	for _, tt := range []struct {
		role string
		want bool
	}{{"coder", true}, {"code-reviewer", true}, {"refiner", false}, {"bug-investigator", false}, {"bug-reproducer", false},
		{"bug-reviewer", false}, {"e2e-test-writer", false}, {"release-agent", false}, {"flag-cleanup", false}} {
		r, err := roles.Get(tt.role)
		if err != nil {
			t.Fatal(err)
		}
		if r.OpenIssue != tt.want {
			t.Errorf("%s opens issues = %v, want %v", tt.role, r.OpenIssue, tt.want)
		}
	}
}

// M3 acceptance: a reviewer-triggered loop back to implement.
func TestInterpretReviewLoopsBackToImplement(t *testing.T) {
	f := newInterpretFixture(t)
	f.verdict = func(req activities.VerdictGateRequest) activities.GateOutcome {
		if req.CommitSHA == "sha1" {
			return activities.GateOutcome{Summary: "code-reviewer: fail (1 blocker)",
				Feedback: "Review by code-reviewer:\n- [blocker] internal/server/version.go:12: the encode error is dropped\n"}
		}
		return activities.GateOutcome{Passed: true}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	want := "implement/1 checks/1 code-reviewer/1 review/1 implement/2 checks/2 code-reviewer/2 review/2 open-change-request/1 merge/1"
	if got := f.stepIDs(); got != want {
		t.Errorf("steps = %s\nwant    %s", got, want)
	}
	if strings.Join(f.loops, ",") != "review=1" {
		t.Errorf("loops = %v", f.loops)
	}
	second := f.sessions[2].Step
	if second.StepID != "implement" || !strings.Contains(second.Feedback, "`review` check failed") || !strings.Contains(second.Feedback, "encode error is dropped") {
		t.Errorf("second implement step = %+v", second)
	}
	if f.verdicts[1].CommitSHA != "sha3" {
		t.Errorf("second review judged %s, want the new commit", f.verdicts[1].CommitSHA)
	}
}

func TestInterpretInconclusiveReviewFailsTheRun(t *testing.T) {
	f := newInterpretFixture(t)
	f.verdict = func(activities.VerdictGateRequest) activities.GateOutcome {
		return activities.GateOutcome{Inconclusive: true, Summary: "code-reviewer returned no valid verdict (the final message holds no JSON verdict)"}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if out.Succeeded || !strings.HasPrefix(out.Reason, "step review: gate inconclusive: code-reviewer returned no valid verdict") || len(f.loops) != 0 {
		t.Fatalf("result = %+v, loops %v", out, f.loops)
	}
}

// D53: every agent session gets the snapshot's issue budget.
func TestAgentStepsCarryTheIssueBudget(t *testing.T) {
	f := newInterpretFixture(t)
	snap := loopSnapshot(t, loopDefinition)
	snap.IssueBudgetUSD = 7.5
	if out := f.run(t, snap); !out.Succeeded {
		t.Fatalf("result = %+v", out)
	}
	for _, s := range f.sessions {
		if s.Step.IssueBudgetUSD != 7.5 {
			t.Errorf("session %s: issue budget %v", s.Step.StepID, s.Step.IssueBudgetUSD)
		}
	}
}

// M6 (D88): the run enqueues the commit its gates passed, with the
// definition's blocking command gates and the project's merge method, and
// waits for its own outcome; anything but a merge fails the run.
func TestInterpretEnqueue(t *testing.T) {
	t.Run("what the queue gets", func(t *testing.T) {
		f := newInterpretFixture(t)
		snap := defaultBuildSnapshot(t)
		snap.MergeMethod = domain.MergeRebase
		snap.CILogs = domain.CILogLimits{Checks: 1, Lines: 200} // M7 (D120)
		if out := f.run(t, snap); !out.Succeeded || !out.Merged {
			t.Fatalf("result = %+v", out)
		}
		req := f.enqueued[0]
		if req.StepID != "merge" || req.Attempt != 1 || req.HeadSHA != "sha1" || req.Branch != testRun.Branch || req.Method != domain.MergeRebase ||
			req.CILogs != snap.CILogs || req.StepRunID != "sr-merge-1" || req.RunID != testRun.RunID || req.WorkflowID == "" {
			t.Errorf("enqueue = %+v", req)
		}
		if len(req.Gates) != 1 || req.Gates[0].StepID != "checks" || strings.Join(req.Gates[0].Commands, ";") != "mise run lint;mise run test" {
			t.Errorf("gates = %+v; want the blocking command gate only", req.Gates)
		}
	})
	t.Run("squash unless the snapshot says otherwise", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.run(t, defaultBuildSnapshot(t))
		if f.enqueued[0].Method != domain.MergeSquash {
			t.Errorf("method = %q", f.enqueued[0].Method)
		}
	})
	t.Run("a stale outcome is ignored", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.stale = &QueueOutcome{StepID: "merge", Attempt: 0, Kind: QueueOutcomeConflict, Reason: "old"}
		if out := f.run(t, defaultBuildSnapshot(t)); !out.Succeeded || !out.Merged {
			t.Fatalf("result = %+v", out)
		}
	})
	t.Run("without onFail a conflict fails the run", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.queue = func(activities.EnqueueRequest) QueueOutcome {
			return QueueOutcome{Kind: QueueOutcomeConflict, Reason: "agent/gc-1/add-search conflicts with main", Conflicts: []string{"a.go"}}
		}
		snap := defaultBuildSnapshot(t)
		merge := slices.IndexFunc(snap.Workflow.Steps, func(s config.Step) bool { return s.ID == "merge" })
		snap.Workflow.Steps[merge].OnFail = &config.OnFail{Action: config.OnFailFail}
		out := f.run(t, snap)
		if out.Succeeded || out.Merged || out.Reason != "step merge: merge queue: conflict: agent/gc-1/add-search conflicts with main" {
			t.Fatalf("result = %+v", out)
		}
		if f.ended["sr-merge-1"] || f.finished.Merged || f.left != 0 {
			t.Errorf("merge step ended %v, finished %+v, left %d", f.ended, f.finished, f.left)
		}
	})
}

// M6 (D89) done-when: a change request that conflicts goes back to the coder
// with both sides, is checked and reviewed again, and merges on its second
// time through the queue.
func TestInterpretQueueSendsBackToTheCoder(t *testing.T) {
	f := newInterpretFixture(t)
	f.queue = func(req activities.EnqueueRequest) QueueOutcome {
		if req.Attempt == 1 {
			return QueueOutcome{Kind: QueueOutcomeConflict, Reason: "conflicts", Conflicts: []string{"web/App.jsx", "go.mod"},
				Feedback: "### web/App.jsx\n+import Shelves"}
		}
		return QueueOutcome{Kind: QueueOutcomeMerged, MergeSHA: "m3rge"}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	want := "implement/1 checks/1 code-reviewer/1 review/1 open-change-request/1 merge/1 implement/2 checks/2 code-reviewer/2 review/2 open-change-request/2 merge/2"
	if got := f.stepIDs(); got != want {
		t.Errorf("steps = %s\nwant    %s", got, want)
	}
	fb := f.sessions[2].Step.Feedback
	for _, s := range []string{"conflicts with `main` in `web/App.jsx`, `go.mod`", "git merge origin/main", "keep both", "+import Shelves"} {
		if !strings.Contains(fb, s) {
			t.Errorf("coder feedback lacks %q:\n%s", s, fb)
		}
	}
	if f.left != 1 || strings.Join(f.loops, ",") != "merge=1" || len(f.enqueued) != 2 || f.enqueued[1].HeadSHA != "sha3" {
		t.Errorf("left %d, loops %v, enqueued %+v", f.left, f.loops, f.enqueued)
	}
}

func TestInterpretQueueSendBackLimits(t *testing.T) {
	t.Run("a red update goes back with the check's feedback", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.queue = func(req activities.EnqueueRequest) QueueOutcome {
			if req.Attempt == 1 {
				return QueueOutcome{Kind: QueueOutcomeRed, Reason: "the `checks` check failed", Feedback: "FAIL TestShelves", HeadSHA: "upd"}
			}
			return QueueOutcome{Kind: QueueOutcomeMerged}
		}
		if out := f.run(t, defaultBuildSnapshot(t)); !out.Merged {
			t.Fatalf("result = %+v", out)
		}
		if fb := f.sessions[2].Step.Feedback; !strings.Contains(fb, "now at upd") || !strings.Contains(fb, "FAIL TestShelves") {
			t.Errorf("feedback = %s", fb)
		}
	})
	t.Run("maxLoops ends it", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.queue = func(activities.EnqueueRequest) QueueOutcome {
			return QueueOutcome{Kind: QueueOutcomeConflict, Reason: "conflicts"}
		}
		out := f.run(t, defaultBuildSnapshot(t))
		if out.Succeeded || !strings.Contains(out.Reason, "sent back to implement 2 times, the limit") || len(f.enqueued) != 3 {
			t.Fatalf("result = %+v, enqueued %d", out, len(f.enqueued))
		}
	})
	t.Run("other outcomes do not loop", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.queue = func(activities.EnqueueRequest) QueueOutcome {
			return QueueOutcome{Kind: QueueOutcomeRefused, Reason: "branch protection"}
		}
		out := f.run(t, defaultBuildSnapshot(t))
		if out.Succeeded || out.Reason != "step merge: merge queue: refused: branch protection" || f.left != 0 {
			t.Fatalf("result = %+v", out)
		}
	})
}

// investigateDefinition investigates, reproduces only a testable bug, fixes.
const investigateDefinition = `
name: bugs
version: 1
steps:
  - id: investigate
    agent: {role: bug-investigator}
  - id: reproduce
    agent: {role: coder}
    when: {step: investigate, field: testable, equals: true}
  - id: fix
    agent: {role: coder}
  - id: open
    action: change-request.open
`

func investigateSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	w, err := config.ParseWorkflow([]byte(investigateDefinition))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, BaseSHA: "base", Roles: map[string]config.Role{
		"bug-investigator": {Name: "bug-investigator", Version: 1, SystemPrompt: "find it", OutputContract: config.ContractBugFindings},
		"coder":            {Name: "coder", Version: 1, SystemPrompt: "code"},
	}}
}

const testFindings = `{"root_cause":"stats sum shelf rows","evidence":[{"file":"db/queries/shelf_books.sql","line":40,"note":"SUM"}],
"reproduce":"two shelves","testable":%t,"test_plan":"storage test","why_untestable":"timing","confidence":"high"}`

// M6 (D94): an investigating step's findings decide which steps run and
// reach the later steps' prompts and the change request.
func TestInterpretInvestigates(t *testing.T) {
	for _, testable := range []bool{true, false} {
		t.Run(fmt.Sprintf("testable=%v", testable), func(t *testing.T) {
			f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, testable) })
			out := f.run(t, investigateSnapshot(t))
			if !out.Succeeded {
				t.Fatalf("result = %+v", out)
			}
			want := "investigate/1 reproduce/1 fix/1 open/1"
			if !testable {
				want = "investigate/1 fix/1 open/1"
			}
			if got := f.stepIDs(); got != want {
				t.Errorf("steps = %s, want %s", got, want)
			}
			fix := f.sessions[len(f.sessions)-1].Step
			if !strings.Contains(fix.Findings, "**Root cause** (high confidence): stats sum shelf rows") {
				t.Errorf("fix step findings = %q", fix.Findings)
			}
			if inv := f.sessions[0].Step; inv.Contract != config.ContractBugFindings || inv.Findings != "" {
				t.Errorf("investigate step = %+v", inv)
			}
		})
	}
	t.Run("findings that are not valid fail the run", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = "I am not sure." })
		out := f.run(t, investigateSnapshot(t))
		if out.Succeeded || !strings.Contains(out.Reason, "step investigate: the investigation returned no valid findings") || len(f.sessions) != 1 {
			t.Fatalf("result = %+v, sessions %d", out, len(f.sessions))
		}
	})
}

// bugDefinition is the bug-fix shape (D95): a person decides on an untestable
// bug, a testable one gets a test that must fail, and the fix must keep it.
const bugDefinition = `
name: bugs
version: 1
steps:
  - id: investigate
    agent: {role: bug-investigator}
  - id: decide
    gate: {type: human, sendBack: {goto: investigate, maxLoops: 2}}
    when: {step: investigate, field: testable, equals: false}
  - id: reproduce
    agent: {role: coder}
    when: {step: investigate, field: testable, equals: true}
  - id: shows-bug
    gate: {type: command, run: ["mise run test"], expect: fail, onFail: {goto: reproduce, maxLoops: 2}}
    when: {step: investigate, field: testable, equals: true}
  - id: fix
    agent: {role: coder}
  - id: keeps-test
    gate: {type: preserve, step: reproduce, onFail: {goto: fix, maxLoops: 2}}
    when: {step: investigate, field: testable, equals: true}
  - id: checks
    gate: {type: command, onFail: {goto: fix, maxLoops: 2}}
  - id: open
    action: change-request.open
`

func bugSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	s := investigateSnapshot(t)
	w, err := config.ParseWorkflow([]byte(bugDefinition))
	if err != nil {
		t.Fatal(err)
	}
	s.Workflow = w
	return s
}

// M6 (D95): a testable bug gets a test that must fail before the fix, and the
// fix must leave that test as it was.
func TestInterpretBugGates(t *testing.T) {
	t.Run("testable", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, true) })
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			// The new test fails before the fix, as it must; checks pass after it.
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
		out := f.run(t, bugSnapshot(t))
		if !out.Succeeded {
			t.Fatalf("result = %+v", out)
		}
		if got := f.stepIDs(); got != "investigate/1 reproduce/1 shows-bug/1 fix/1 keeps-test/1 checks/1 open/1" {
			t.Errorf("steps = %s", got)
		}
		if g := f.gates[0]; g.StepID != "shows-bug" || !g.ExpectFail || g.CommitSHA != "sha2" || f.gates[1].ExpectFail {
			t.Errorf("gates = %+v", f.gates)
		}
		if len(f.preserved) != 1 || !reflect.DeepEqual(f.preserved[0], activities.PreserveRequest{RunID: testRun.RunID, StepRunID: "sr-keeps-test-1",
			Step: "reproduce", From: "base", To: "sha2", Head: "sha3"}) {
			t.Errorf("preserve = %+v", f.preserved)
		}
	})
	t.Run("the fix touched the test", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, true) })
		f.preserve = func(req activities.PreserveRequest) activities.GateOutcome {
			if req.Head == "sha3" {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "changed what reproduce wrote: a_test.go (modified)", Feedback: "Restore a_test.go"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
		if out := f.run(t, bugSnapshot(t)); !out.Succeeded {
			t.Fatalf("result = %+v", out)
		}
		if got := f.stepIDs(); !strings.Contains(got, "keeps-test/1 fix/2 keeps-test/2 checks/1") {
			t.Errorf("steps = %s", got)
		}
		if fb := f.sessions[3].Step.Feedback; !strings.Contains(fb, "Restore a_test.go") {
			t.Errorf("second fix feedback = %q", fb)
		}
	})
	t.Run("the test does not fail", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, true) })
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			if req.ExpectFail && req.CommitSHA == "sha2" {
				return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "every command passed, but this gate expects them to fail", Feedback: "make it fail"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true}
		}
		if out := f.run(t, bugSnapshot(t)); !out.Succeeded {
			t.Fatalf("result = %+v", out)
		}
		if got := f.stepIDs(); !strings.HasPrefix(got, "investigate/1 reproduce/1 shows-bug/1 reproduce/2 shows-bug/2 fix/1") {
			t.Errorf("steps = %s", got)
		}
	})
	t.Run("untestable: a person sends the investigation back, then approves", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, false) })
		f.requestChanges(t, time.Minute, 0, "look at the cache layer too")
		f.decide(t, 2*time.Hour, 1, true, "")
		if out := f.run(t, bugSnapshot(t)); !out.Succeeded {
			t.Fatalf("result = %+v", out)
		}
		if got := f.stepIDs(); got != "investigate/1 decide/1 investigate/2 decide/2 fix/1 checks/1 open/1" {
			t.Errorf("steps = %s", got)
		}
		if !f.opened[0].CanRequestChanges || !strings.Contains(f.opened[0].Reason, "**Root cause**") {
			t.Errorf("decision asked = %+v", f.opened[0])
		}
		if fb := f.sessions[1].Step.Feedback; !strings.Contains(fb, "ana sent your work back at the `decide` gate") || !strings.Contains(fb, "cache layer") {
			t.Errorf("second investigation feedback = %q", fb)
		}
	})
}

// The merge queue re-checks the fixed change, never a gate that must fail.
func TestQueueGatesSkipGatesExpectingFailure(t *testing.T) {
	it := &interpreter{in: InterpretInput{Snapshot: bugSnapshot(t)}}
	gates := it.queueGates(nil) // no suites in the snapshot: no version to ask for
	if len(gates) != 1 || gates[0].StepID != "checks" {
		t.Errorf("queue gates = %+v", gates)
	}
}

// M6 (D96) done-when, as the interpreter runs it: the built-in bug-fix
// workflow investigates, shows the bug with a test that fails, fixes it
// keeping the test, has it reviewed and merges it.
func TestInterpretBuiltInBugFix(t *testing.T) {
	w, err := workflows.Get("bug-fix")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, true) })
	out := f.run(t, snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base"})
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	want := "investigate/1 reproduce/1 shows-bug/1 fix/1 keeps-test/1 checks/1 bug-reviewer/1 review/1 open-change-request/1 merge/1"
	if got := f.stepIDs(); got != want {
		t.Errorf("steps = %s\nwant    %s", got, want)
	}
	roleOf := func(i int) string { return f.sessions[i].Step.Role }
	if roleOf(0) != "bug-investigator" || roleOf(1) != "bug-reproducer" || roleOf(2) != "coder" || roleOf(3) != "bug-reviewer" {
		t.Errorf("roles = %s %s %s %s", roleOf(0), roleOf(1), roleOf(2), roleOf(3))
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(f.sessions[i].Step.Findings, "stats sum shelf rows") {
			t.Errorf("%s did not get the findings", roleOf(i))
		}
	}
	if !f.gates[0].ExpectFail || f.gates[1].ExpectFail || len(f.enqueued) != 1 || len(f.enqueued[0].Gates) != 1 || f.enqueued[0].Gates[0].StepID != "checks" {
		t.Errorf("gates %+v, enqueued %+v", f.gates, f.enqueued)
	}
}

// M7 (D122): the built-in build-e2e runs the coder and the e2e test writer at
// once, merges the writer's branch, keeps its tests, runs the suite locally as
// a gate before review, and the merge queue re-runs both command gates.
func TestInterpretBuiltInBuildE2E(t *testing.T) {
	w, err := workflows.Get("build-e2e")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	f := newInterpretFixture(t)
	out := f.run(t, snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base"})
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	got := f.stepIDs()
	writers := strings.Fields(got)[:2]
	slices.Sort(writers)
	if want := "build-merge/1 keeps-tests/1 checks/1 e2e/1 code-reviewer/1 review/1 open-change-request/1 merge/1"; !strings.HasSuffix(got, want) ||
		strings.Join(writers, " ") != "e2e-tests/1 implement/1" {
		t.Errorf("steps = %s", got)
	}
	writer := f.session(t, "sr-e2e-tests-1")
	if writer.Step.Role != "e2e-test-writer" || writer.Branch != testRun.Branch+"--e2e-tests" || slices.Contains(writer.Step.Inputs, "diff") ||
		!slices.Contains(writer.Step.Inputs, "feedback") || writer.Step.RoleVersion != 2 ||
		!strings.Contains(writer.Step.SystemPrompt, "the coder found the failure in your tests") {
		t.Errorf("writer session = %+v, step %+v", writer, writer.Step)
	}
	// The coder knows the e2e test writer works alongside it, and so leaves
	// it the suite, and that it can report a wrong test to it (D128).
	coder := f.session(t, "sr-implement-1")
	if !slices.Equal(coder.Step.Alongside, []string{"e2e-test-writer"}) || coder.Step.RoleVersion != 4 ||
		!strings.Contains(coder.Step.SystemPrompt, "Leave the end-to-end suite to it") ||
		!strings.Contains(coder.Step.SystemPrompt, "the factory sends your report to the e2e-test-writer") {
		t.Errorf("coder step = %+v", coder.Step)
	}
	if len(f.gates) != 2 || f.gates[1].StepID != "e2e" || strings.Join(f.gates[1].Commands, ";") != "mise run e2e:local" || f.gates[1].CommitSHA != "merged-1" {
		t.Errorf("gates = %+v", f.gates)
	}
	if len(f.enqueued) != 1 || len(f.enqueued[0].Gates) != 2 || f.enqueued[0].Gates[1].StepID != "e2e" {
		t.Errorf("enqueued = %+v; want both command gates re-run by the queue", f.enqueued)
	}
	if len(f.previewOps) != 0 {
		t.Errorf("a project without a preview stage was previewed: %v", f.previewOps)
	}

	// M20.1 (D265): build-e2e version 5 has no preview gate, even with a
	// preview stage.
	f = newInterpretFixture(t)
	stage := &config.Stage{Name: "preview", Driver: "flux-preview", Config: json.RawMessage(`{}`), URL: "http://p/pr-{changeRequest}", Verify: config.StageVerify{Suite: config.SuiteE2E}}
	out = f.run(t, snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base", PreviewStage: stage})
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); !strings.HasSuffix(got, "review/1 open-change-request/1 merge/1") || len(f.previews) != 0 {
		t.Errorf("steps = %s, previews %+v", got, f.previews)
	}
}

func configChangeSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	w, err := workflows.Get("config-change")
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, Roles: map[string]config.Role{}, Source: "built-in", BaseSHA: "base"}
}

// M14 (D169) done-when: a config change, written to a branch by the control
// plane, is checked by the project's gates, approved by a person as the
// protected change it is, and merged through the queue, with no agent.
func TestInterpretConfigChange(t *testing.T) {
	report := guard.Report{Protected: []guard.ProtectedChange{{Path: ".factory/roles/coder.yaml", Pattern: ".factory/**"}}}
	t.Run("checked, approved and merged", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.protect = func(activities.GuardRequest) guard.Report { return report }
		f.decide(t, time.Minute, 0, true, "the new model is intended")
		out := f.run(t, configChangeSnapshot(t))
		if !out.Succeeded || !out.Merged || out.ChangeRequestURL != "https://github.com/acme/app/pull/9" {
			t.Fatalf("result = %+v", out)
		}
		if got := f.stepIDs(); got != "adopt/1 checks/1 open-change-request/1 protected-changes/1 merge/1" {
			t.Errorf("steps = %s", got)
		}
		if len(f.sessions) != 0 {
			t.Errorf("a config change ran %d agent sessions", len(f.sessions))
		}
		if len(f.adopted) != 1 || f.adopted[0] != testRun.Branch {
			t.Errorf("adopted = %v, want the run's branch", f.adopted)
		}
		// Every later step judges the commit the control plane wrote.
		if len(f.gates) != 1 || f.gates[0].CommitSHA != "cfg1" || f.gates[0].Branch != testRun.Branch {
			t.Errorf("gates = %+v", f.gates)
		}
		if len(f.guarded) != 1 || f.guarded[0].HeadSHA != "cfg1" || f.guarded[0].BaseSHA != "base" {
			t.Errorf("guard = %+v", f.guarded)
		}
		if len(f.opened) != 1 || f.opened[0].StepID != "protected-changes" || f.opened[0].CommitSHA != "cfg1" {
			t.Errorf("the human gate = %+v", f.opened)
		}
		if len(f.enqueued) != 1 || f.enqueued[0].HeadSHA != "cfg1" || f.enqueued[0].Branch != testRun.Branch || len(f.enqueued[0].Gates) != 1 {
			t.Errorf("enqueued = %+v", f.enqueued)
		}
	})
	t.Run("a person rejects it", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.protect = func(activities.GuardRequest) guard.Report { return report }
		f.decide(t, time.Minute, 0, false, "not this model")
		out := f.run(t, configChangeSnapshot(t))
		if out.Succeeded || out.Merged || len(f.enqueued) != 0 || len(f.closedCR) != 1 {
			t.Fatalf("result = %+v, enqueued %d, closed %v", out, len(f.enqueued), f.closedCR)
		}
	})
	t.Run("failing checks end the run before a change request opens", func(t *testing.T) {
		f := newInterpretFixture(t)
		f.gate = func(req activities.GateRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "mise run lint exited 1"}
		}
		out := f.run(t, configChangeSnapshot(t))
		if out.Succeeded || out.Reason != "step checks: gate failed: mise run lint exited 1" || f.stepIDs() != "adopt/1 checks/1" {
			t.Fatalf("result = %+v, steps %s", out, f.stepIDs())
		}
	})
}

// M20 (D244): the built-in bug-fix selects suites: the test-tagged ones must
// fail before the fix, those of the run phase must pass after it, and the queue
// re-checks the second only.
func TestInterpretBuiltInBugFixSelectsSuites(t *testing.T) {
	w, err := workflows.Get("bug-fix")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	f := newInterpretFixture(t, func(f *interpretFixture) { f.findings = fmt.Sprintf(testFindings, true) })
	suites := []config.Suite{
		{Name: "e2e:api", Run: []string{"bru run"}, Phases: []string{config.PhaseQueue}, Tags: []string{"test"}},
		{Name: "lint", Run: []string{"mise run lint"}, Tags: []string{"lint"}},
		{Name: "test", Run: []string{"mise run test"}, Tags: []string{"test"}},
	}
	out := f.run(t, snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base", Suites: suites})
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	var shows, checks activities.GateRequest
	for _, g := range f.gates {
		switch g.StepID {
		case "shows-bug":
			shows = g
		case "checks":
			checks = g
		}
	}
	if !shows.ExpectFail || suiteNames(shows.Suites) != "e2e:api test" {
		t.Errorf("shows-bug = %+v, want the test-tagged suites to fail", shows)
	}
	if checks.ExpectFail || suiteNames(checks.Suites) != "lint test" {
		t.Errorf("checks = %+v, want the suites of the run phase", checks)
	}
	if len(f.enqueued) != 1 || len(f.enqueued[0].Gates) != 1 || f.enqueued[0].Gates[0].StepID != "checks" {
		t.Fatalf("enqueued = %+v, want the checks gate alone", f.enqueued)
	}
	if got := queueSuiteSummary(f.enqueued[0].Gates[0]); got != "e2e:api@"+testInput.Repo+"= lint@"+testInput.Repo+"=sha3 test@"+testInput.Repo+"=sha3" {
		t.Errorf("queue suites = %s", got)
	}
}

// testReport is a valid investigation report.
const testReport = `{"summary":"Search ranks by average rating.","findings":"- ` + "`internal/search/rank.go:40`" + ` sorts by rating","recommendation":"Nothing to change."}`

// M21 (D271): investigate reads the code, posts its report on the issue and
// ends with no change request, no gate and no merge; the issue is done.
func TestInterpretInvestigateAnswersOnTheIssue(t *testing.T) {
	f := newInterpretFixture(t)
	out := f.run(t, builtInSnapshot(t, "investigate"))
	if !out.Succeeded || out.ChangeRequestURL != "" || out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "investigate/1 report/1" {
		t.Errorf("steps = %s", got)
	}
	if f.finished == nil || !f.finished.Done || f.finished.Merged {
		t.Errorf("FinishRun = %+v, want the issue done", f.finished)
	}
	if inv := f.sessions[0].Step; inv.Contract != config.ContractInvestigationReport || inv.Role != "investigator" || slices.Contains(inv.AllowedTools, "edit") {
		t.Errorf("investigator step = %+v", inv)
	}
	if len(f.comments) != 1 || f.comments[0].StepRunID != "sr-report-1" || !strings.Contains(f.comments[0].Body, "Search ranks by average rating.") ||
		!strings.Contains(f.comments[0].Body, "**Recommendation**") {
		t.Errorf("comments = %+v", f.comments)
	}
	if len(f.gates)+len(f.guarded)+len(f.enqueued)+len(f.opens) != 0 {
		t.Errorf("an investigation changes nothing: gates %d, guarded %d, enqueued %d, opened %d", len(f.gates), len(f.guarded), len(f.enqueued), len(f.opens))
	}
	if !f.ended["sr-investigate-1"] || !f.ended["sr-report-1"] {
		t.Errorf("ended = %v", f.ended)
	}
}

// A message that is not a valid report fails the run before anything is
// posted, and a comment the tracker refuses fails it too: neither leaves the
// issue done.
func TestInterpretInvestigateFailures(t *testing.T) {
	notAReport, partial := "I am not sure.", `{"summary":"x"}`
	for _, tc := range []struct {
		name       string
		report     *string
		commentErr error
		reason     string
		comments   int
	}{
		{"no report", &notAReport, nil, "step investigate: the investigation returned no valid report", 0},
		{"a partial report", &partial, nil, "step investigate: the investigation returned no valid report", 0},
		{"the tracker refuses the comment", nil, errors.New("403 resource not accessible"), "step report: commenting on the issue failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInterpretFixture(t, func(f *interpretFixture) { f.report, f.commentErr = tc.report, tc.commentErr })
			out := f.run(t, builtInSnapshot(t, "investigate"))
			if out.Succeeded || !strings.Contains(out.Reason, tc.reason) || len(f.comments) != tc.comments || (f.finished != nil && f.finished.Done) {
				t.Fatalf("result = %+v, comments %d, finished %+v", out, len(f.comments), f.finished)
			}
		})
	}
}

// frk-13: a Verify map update whose mapper finds the map current pushes
// nothing; that is a success. The issue ends done with the mapper's answer on
// it, with no change request, gate or merge, as an investigation does (D271).
func TestInterpretVerifyMapAlreadyCurrentIsDone(t *testing.T) {
	for _, name := range []string{"verify-maintain", "verify-map"} {
		t.Run(name, func(t *testing.T) {
			f := newInterpretFixture(t, func(f *interpretFixture) {
				f.unchanged = func(run activities.StartRunResult) bool { return run.Step.Role == "verify-mapper" }
			})
			out := f.run(t, builtInSnapshot(t, name))
			if !out.Succeeded || out.ChangeRequestURL != "" || out.Merged {
				t.Fatalf("result = %+v, want the issue to succeed with no change request", out)
			}
			if f.finished == nil || !f.finished.Done || f.finished.Merged {
				t.Errorf("FinishRun = %+v, want the issue done", f.finished)
			}
			if len(f.comments) != 1 || !strings.Contains(f.comments[0].Body, "Nothing to change") {
				t.Errorf("comments = %+v, want the mapper's answer posted once", f.comments)
			}
			if len(f.gates)+len(f.guarded)+len(f.enqueued)+len(f.opens) != 0 {
				t.Errorf("nothing changed: gates %d, guarded %d, enqueued %d, opened %d", len(f.gates), len(f.guarded), len(f.enqueued), len(f.opens))
			}
		})
	}
}

// M21 (D271): a workflow that comments and also opens a change request ends with
// the change request deciding the issue's status, not done.
func TestInterpretCommentWithAChangeRequestIsNotDone(t *testing.T) {
	w, err := config.ParseWorkflow([]byte(`
name: both
version: 1
steps:
  - id: investigate
    agent: {role: investigator}
  - id: implement
    agent: {role: coder}
  - id: report
    action: issue.comment
  - id: open
    action: change-request.open
`))
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshot.Snapshot{Workflow: w, BaseSHA: "base", Roles: map[string]config.Role{
		"investigator": {Name: "investigator", Version: 1, SystemPrompt: "find out", OutputContract: config.ContractInvestigationReport},
		"coder":        {Name: "coder", Version: 1, SystemPrompt: "code"},
	}}
	f := newInterpretFixture(t)
	out := f.run(t, snap)
	if !out.Succeeded || out.ChangeRequestURL == "" || f.finished.Done || len(f.comments) != 1 {
		t.Fatalf("result = %+v, finished %+v, comments %d", out, f.finished, len(f.comments))
	}
}

// M21 (D271): refactor goes back to the coder when the change rewrote an
// existing test, with the paths as feedback, and merges once the tests are as
// the base had them.
func TestInterpretRefactorLoopsWhenTestsChange(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.testsChanged = func(req activities.TestsUnchangedRequest) activities.GateOutcome {
			if len(f.testsChecked) > 1 {
				return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "no existing test file changed"}
			}
			return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "changed existing test files: internal/search/rank_test.go (modified)",
				Feedback: "Your change modified test files that already existed: internal/search/rank_test.go (modified)."}
		}
	})
	out := f.run(t, builtInSnapshot(t, "refactor"))
	if !out.Succeeded || !out.Merged || f.finished.Done {
		t.Fatalf("result = %+v, finished %+v", out, f.finished)
	}
	want := "implement/1 checks/1 tests-unchanged/1 implement/2 checks/2 tests-unchanged/2 code-reviewer/1 review/1 open-change-request/1 merge/1"
	if got := f.stepIDs(); got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	if len(f.testsChecked) != 2 || f.testsChecked[0].BaseSHA != "base" || f.testsChecked[0].HeadSHA != "sha1" || f.testsChecked[1].HeadSHA != "sha2" {
		t.Errorf("tests-unchanged requests = %+v", f.testsChecked)
	}
	if coder := f.sessions[0].Step; coder.Role != "refactorer" || coder.Feedback != "" {
		t.Errorf("first coder step = %+v", coder)
	}
	if again := f.sessions[1].Step; again.Role != "refactorer" || !strings.Contains(again.Feedback, "The `tests-unchanged` check failed on your last commit") ||
		!strings.Contains(again.Feedback, "internal/search/rank_test.go (modified)") {
		t.Errorf("the coder sent back got feedback %q", again.Feedback)
	}
	if !slices.Contains(f.loops, "tests-unchanged=1") {
		t.Errorf("loops = %v", f.loops)
	}
}

// A gate that cannot read the provider's diff stops the run rather than letting
// a rewritten test through.
func TestInterpretRefactorTestsGateInconclusive(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) {
		f.testsChanged = func(req activities.TestsUnchangedRequest) activities.GateOutcome {
			return activities.GateOutcome{StepRunID: req.StepRunID, Inconclusive: true, Summary: "The change has more files than the provider lists"}
		}
	})
	out := f.run(t, builtInSnapshot(t, "refactor"))
	if out.Succeeded || !strings.Contains(out.Reason, "step tests-unchanged: gate inconclusive") || len(f.enqueued) != 0 {
		t.Fatalf("result = %+v", out)
	}
}
