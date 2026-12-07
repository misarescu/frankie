//go:build record

// Records Interpret histories for the replay tests. Not part of the normal
// suite: it needs a Temporal dev server. Run it with
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordInterpretHistories
//
// It runs Interpret against stub Activities registered under the real
// Activities' names and writes each history to testdata/ as the
// `temporal workflow show --output json` format the replayer reads. Re-record
// only for a new scenario; existing fixtures must keep replaying unchanged.
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/guard"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// stubActivities answer for the Activities in a recording; failGate decides
// whether a gate execution fails.
type stubActivities struct {
	// mu guards pushes: a group of writers runs its sessions at once (D122).
	mu         sync.Mutex
	failGate   func(req activities.GateRequest) bool
	failReview func(req activities.VerdictGateRequest) bool
	pushes     int
	opened     chan string // step run IDs of opened human gates
	protected  bool        // the change touches a protected path
	// started receives the step run ID of each coder session when set; the
	// session then runs until an abort reaches it.
	started chan string
	abort   chan struct{}
	// answered, when set with started, makes the first coder session wait
	// for an answer to its question instead of an abort, then succeed.
	answered chan struct{}
	// enqueued receives each enqueue request, for the recording to answer
	// with the queue's outcome.
	enqueued chan activities.EnqueueRequest
	// conflict makes the queue's branch update conflict.
	conflict bool
	// ciFails makes the repo's CI fail on the commit the queue would merge.
	ciFails bool
	// multi makes the coder's sessions report each repository of multiInput (M15, D175).
	multi bool
	// submits receives each change set the run hands over (M15, D179), for the
	// recording to answer; revertFirst answers the first with a reverted set.
	submits     chan activities.SubmitSetRequest
	sets        int // the change sets handed over so far, which name their IDs
	revertFirst bool
	// parts receives each part of a change set across issues the run hands
	// over (M15.1, D199), for the recording to answer.
	parts chan activities.JointPartRequest
	// unchanged, when set, says which agent sessions push nothing (D128).
	unchanged func(run activities.StartRunResult) bool
	// failProofs is how many proof runs of verify.prove find no journey that
	// passed before one does (M20, D251).
	failProofs, proofs int
	// failTests is how many tests-unchanged gate executions find a rewritten
	// test before one does not (M21, D271).
	failTests, tests int
	// failBenchmark decides whether a benchmark gate finds no gain (M21, D272).
	failBenchmark func(req activities.BenchmarkRequest) bool
}

// The investigation and refactoring playbooks' Activities (M21, D271).
func (s *stubActivities) RecordReport(_ context.Context, req activities.ReportRequest) (activities.ReportResult, error) {
	r, err := domain.ParseInvestigationReport([]byte(req.Result))
	if err != nil {
		return activities.ReportResult{Error: err.Error()}, nil
	}
	return activities.ReportResult{Markdown: r.Markdown()}, nil
}

func (s *stubActivities) CommentOnIssue(context.Context, activities.IssueRunInput, activities.CommentRequest) error {
	return nil
}

func (s *stubActivities) CheckTestsUnchanged(_ context.Context, _ activities.IssueRunInput, req activities.TestsUnchangedRequest) (activities.GateOutcome, error) {
	s.mu.Lock()
	s.tests++
	n := s.tests
	s.mu.Unlock()
	if n <= s.failTests {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "changed existing test files: internal/server/version_test.go (modified)",
			Feedback: "Your change modified test files that already existed: internal/server/version_test.go (modified).\n"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "no existing test file changed"}, nil
}

func (s *stubActivities) RunBenchmarkGate(_ context.Context, _ activities.IssueRunInput, req activities.BenchmarkRequest) (activities.GateOutcome, error) {
	if s.failBenchmark != nil && s.failBenchmark(req) {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "bench: gain 0.50% is below the minimum 3.00% (base median 100 ms, change median 99.5 ms over 8 runs each)",
			Feedback: "The suite `bench` measured `latency` (lower is better) 8 times on the base commit and 8 times on yours, taking turns, and your change was not kept.\n"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "bench: gain 9.00% is past noise (p = 0.0011)"}, nil
}

func (s *stubActivities) StartVerifyProof(_ context.Context, _ activities.IssueRunInput, branch string) (activities.VerifyRunInput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proofs++
	// The dev server keeps the child's workflow ID between recordings.
	return activities.VerifyRunInput{VerifyRunID: fmt.Sprintf("0198f2a4-5555-7000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000+int64(s.proofs)), ProjectID: "0198f2a4-1111-7000-8000-000000000001",
		Target: "staging", Trigger: domain.VerifyTriggerProve, Ref: branch, MaxJourneys: 1, BudgetCapUSD: 1}, nil
}

func (s *stubActivities) JudgeVerifyProof(context.Context, string) (activities.VerifyProof, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proofs <= s.failProofs {
		return activities.VerifyProof{Summary: "no journey of the map passed", Feedback: "the map says Log in, the page says Sign in"}, nil
	}
	return activities.VerifyProof{Passed: true, Summary: "journey passed"}, nil
}

func (s *stubActivities) FinishVerifyRun(context.Context, activities.VerifyFinish) error { return nil }

func (s *stubActivities) AwaitProviderChecks(_ context.Context, req activities.ProviderChecksRequest) (activities.GateOutcome, error) {
	if s.ciFails {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "the repo's CI failed: test", Feedback: "- test: 2 tests failed\n"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "the repo's CI passed (2 checks)"}, nil
}

func (s *stubActivities) LeaveQueue(context.Context, string) error { return nil }

// stubSetID is the ID the n-th change set of a recording is given.
func stubSetID(n int) string { return fmt.Sprintf("0198f2a4-4444-7000-8000-%012d", n) }

func (s *stubActivities) SubmitChangeSet(_ context.Context, req activities.SubmitSetRequest) (string, error) {
	s.mu.Lock()
	s.sets++
	n := s.sets
	s.mu.Unlock()
	s.submits <- req
	return stubSetID(n), nil
}

func (s *stubActivities) SubmitJointPart(_ context.Context, req activities.JointPartRequest) error {
	s.parts <- req
	return nil
}

// The preview gate's Activities (D126): the first pushed head fails its
// suite in the preview, later heads pass.
func (s *stubActivities) PublishPreview(context.Context, activities.PreviewRequest) (activities.PreviewPublished, error) {
	return activities.PreviewPublished{ChangeRequest: 42, State: []byte(`{"commit":"c1"}`)}, nil
}

func (s *stubActivities) AwaitPreview(context.Context, activities.PreviewRequest) (activities.StageStatus, error) {
	return activities.StageStatus{Ready: true}, nil
}

func (s *stubActivities) VerifyPreview(_ context.Context, req activities.PreviewRequest) (activities.Verification, error) {
	if req.HeadSHA == fmt.Sprintf("%040d", 1) {
		return activities.Verification{Summary: "1 of 219 tests failed", Failures: []activities.TestFailure{{Test: "gc-1 search", Message: "expected 200, got 500"}}}, nil
	}
	return activities.Verification{Passed: true, Summary: "219 tests passed"}, nil
}

func (s *stubActivities) RemovePreview(context.Context, activities.PreviewRequest) error { return nil }

func (s *stubActivities) FinishPreview(_ context.Context, res activities.PreviewResult) (activities.GateOutcome, error) {
	return activities.PreviewOutcome(res.StepRunID, res.Details), nil
}

func (s *stubActivities) CloseChangeRequest(context.Context, activities.IssueRunInput, string, string) error {
	return nil
}
func (s *stubActivities) CheckPreserved(_ context.Context, _ activities.IssueRunInput, req activities.PreserveRequest) (activities.GateOutcome, error) {
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "the 1 files reproduce changed are as it left them"}, nil
}

func (s *stubActivities) RecordFindings(_ context.Context, req activities.FindingsRequest) (activities.FindingsResult, error) {
	f, err := domain.ParseBugFindings([]byte(req.Result))
	if err != nil {
		return activities.FindingsResult{Error: err.Error()}, nil
	}
	return activities.FindingsResult{Findings: f}, nil
}

func (s *stubActivities) ConflictContext(_ context.Context, req activities.ConflictRequest) (string, error) {
	return "### " + req.Files[0] + "\n\nChanged on main since your branch forked:\n```diff\n+import Shelves\n```\n", nil
}

func (s *stubActivities) EnqueueChangeRequest(_ context.Context, req activities.EnqueueRequest) error {
	s.enqueued <- req
	return nil
}

func (s *stubActivities) InterveneSession(_ context.Context, _ activities.AgentPod, in activities.Intervention) (bool, error) {
	switch in.Action {
	case "abort":
		close(s.abort)
	case "answer":
		close(s.answered)
	}
	return true, nil
}

func (s *stubActivities) DetectProtectedChanges(context.Context, activities.IssueRunInput, activities.GuardRequest) (guard.Report, error) {
	if !s.protected {
		return guard.Report{}, nil
	}
	return guard.Report{Protected: []guard.ProtectedChange{{Path: "mise.toml", Pattern: "mise.toml"}}}, nil
}

func (s *stubActivities) OpenHumanGate(_ context.Context, req activities.HumanGateRequest) error {
	s.opened <- req.StepRunID
	return nil
}

func (s *stubActivities) CloseHumanGate(context.Context, activities.HumanGateClose) error { return nil }

func (s *stubActivities) ExtendHumanGate(context.Context, string, time.Time) error { return nil }

func (s *stubActivities) StartWorkflowRun(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
	return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
}

func (s *stubActivities) StartStep(_ context.Context, in activities.StepStart) (string, error) {
	return fmt.Sprintf("0198f2a4-4444-7000-8000-%04d%08d", in.Attempt, len(in.StepID)), nil
}

func (s *stubActivities) FinishStep(context.Context, activities.StepEnd) error { return nil }

func (s *stubActivities) EnsureToolchainImage(context.Context, activities.IssueRunInput) (string, error) {
	return toolchainRef, nil
}

func (s *stubActivities) EnsureStepImage(context.Context, activities.IssueRunInput, string, string) (string, error) {
	return toolchainRef, nil
}

func (s *stubActivities) LaunchAgentPod(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
	return activities.AgentPod{Name: "gc-1-" + run.Step.StepID, IP: "10.42.0.9"}, nil
}

func (s *stubActivities) RunAgentSession(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
	if run.Step.Contract == config.ContractIssueBreakdown { // the planner reads the base branch
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch,
			Result: `{"summary":"search in two steps","items":[{"id":"s1","type":"story","title":"Search","body":"Find books."},{"id":"t1","type":"task","title":"Index titles","body":"Index.","parent":"s1"}]}`}, nil
	}
	if run.Step.Contract == config.ContractTriagePick { // triage reads the base branch
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch,
			Result: `{"workflow":"refactor","reason":"the issue restructures code and asks for behavior to stay as it is"}`}, nil
	}
	if run.Step.Contract == config.ContractRefinedSpec { // the refiner reads the base branch
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch,
			Result: `{"spec":"Add a search box above the book list.","acceptance_criteria":["typing filters the list by title"]}`}, nil
	}
	if run.Step.Contract == config.ContractBugFindings { // an investigator reads and pushes nothing
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, Result: fmt.Sprintf(testFindings, true)}, nil
	}
	if run.Step.Contract == config.ContractInvestigationReport { // so does an investigator that reports
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, Result: testReport}, nil
	}
	if run.Step.Contract != "" { // a reviewer reads the head and pushes nothing
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: fmt.Sprintf("%040d", s.pushes),
			Result: `{"verdict":"fail","summary":"Missing test.","findings":[{"severity":"major","file":"internal/server/version.go","line":3,"message":"add a handler test"}]}`}, nil
	}
	if s.started != nil && s.answered != nil {
		s.started <- run.StepRunID
		<-s.answered
		s.started = nil
	}
	if s.started != nil {
		s.started <- run.StepRunID
		<-s.abort
		return activities.SessionResult{Status: "aborted", Reason: "aborted by ana: wrong approach"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unchanged != nil && s.unchanged(run) {
		return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: fmt.Sprintf("%040d", s.pushes),
			Result: "Nothing to change: the e2e test's setup never tags book B1."}, nil
	}
	s.pushes++
	res := activities.SessionResult{Status: "succeeded", Result: "Done.", Branch: run.Branch,
		CommitSHA: fmt.Sprintf("%040d", s.pushes), Pushed: true}
	if s.multi { // the coder changes every repository
		for _, r := range multiInput().Repos {
			res.Repos = append(res.Repos, activities.RepoSessionResult{Repo: r.FullName, Branch: run.Branch,
				CommitSHA: fmt.Sprintf("%040d", s.pushes), Pushed: true})
		}
	}
	return res, nil
}

func (s *stubActivities) EnsureReposStepImage(context.Context, activities.IssueRunInput, string, string, string) (string, error) {
	return toolchainRef, nil
}

func (s *stubActivities) RunVerdictGate(_ context.Context, req activities.VerdictGateRequest) (activities.GateOutcome, error) {
	if s.failReview != nil && s.failReview(req) {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "code-reviewer: fail (1 major)",
			Feedback: "Review by code-reviewer: Missing test.\n- [major] internal/server/version.go:3: add a handler test\n"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "code-reviewer: pass"}, nil
}

func (s *stubActivities) DeleteAgentPod(context.Context, string) error { return nil }

func (s *stubActivities) AdoptBranch(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.SessionResult, error) {
	return activities.SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: fmt.Sprintf("%040d", 7), Pushed: true}, nil
}

func (s *stubActivities) RunGate(_ context.Context, _ activities.IssueRunInput, req activities.GateRequest) (activities.GateOutcome, error) {
	if s.failGate(req) {
		return activities.GateOutcome{StepRunID: req.StepRunID, Summary: "mise run test exited 1",
			Feedback: "`mise run test` exited 1. The end of its output:\n```\n--- FAIL: TestSearch\n```\n"}, nil
	}
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "all checks passed"}, nil
}

// FilterSuites (M20, D243) runs every suite but `web`, whose paths the recorded
// change does not touch.
func (s *stubActivities) FilterSuites(_ context.Context, req activities.SuiteFilterRequest) ([]activities.SuiteRun, error) {
	var out []activities.SuiteRun
	for _, r := range req.Repos {
		for _, su := range r.Suites {
			run := activities.SuiteRun{Name: su.Name, Repo: r.Repo, Commands: su.Run, Timeout: time.Duration(su.Timeout), Services: su.Services}
			if su.Name == "web" {
				run.Skip = activities.SkipNoMatchingPaths
			}
			out = append(out, run)
		}
	}
	return out, nil
}

func (s *stubActivities) RecordLoop(context.Context, string, string, int) error { return nil }

func (s *stubActivities) OpenChangeRequest(_ context.Context, in activities.IssueRunInput, _ activities.StartRunResult, _ activities.SessionResult) (string, error) {
	return "https://github.com/" + in.Repo + "/pull/42", nil
}

func (s *stubActivities) FinishRun(context.Context, activities.FinishInput) error { return nil }

func (s *stubActivities) StartRefinement(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
	return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
}

func (s *stubActivities) FinishRefinement(context.Context, activities.RefinementOutcome) (string, error) {
	return "", nil
}

func (s *stubActivities) StartPlan(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
	return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
}

func (s *stubActivities) FinishPlan(context.Context, activities.PlanOutcome) (string, error) {
	return "", nil
}

func (s *stubActivities) CheckDelegation(context.Context, activities.IssueRunInput) (string, error) {
	return "", nil
}

func (s *stubActivities) ProposePlan(context.Context, activities.ProposeRequest) (string, error) {
	return "", nil
}

func (s *stubActivities) StartTriage(context.Context, activities.IssueRunInput, snapshot.Snapshot) (activities.StartRunResult, error) {
	return activities.StartRunResult{RunID: testRun.RunID, Branch: testRun.Branch}, nil
}

func (s *stubActivities) FinishTriage(context.Context, activities.TriageOutcome) (string, error) {
	return "", nil
}

// TestRecordTriageHistories records Triage (M21, D270), like TestRecordRefineHistories:
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordTriageHistories
func TestRecordTriageHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The triage role picks one of the candidates, which the issue then runs.
	const file = "triage_pick_recorded.json"
	if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != file {
		t.Skip("not selected")
	}
	in := testInput
	in.TriageCandidates = []domain.TriageCandidate{{Name: "feature", Description: "Build a change."}, {Name: "refactor", Description: "Restructure."}}
	queue := fmt.Sprintf("record-triage-%d", time.Now().UnixNano())
	w := worker.New(c, queue, worker.Options{})
	w.RegisterWorkflow(Triage)
	w.RegisterActivity(&stubActivities{opened: make(chan string, 1)})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "triage-gc-1-" + queue, TaskQueue: queue},
		Triage, TriageInput{Issue: in, Snapshot: triageSnapshot(t), Fallback: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	var out TriageResult
	if err := run.Get(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	t.Logf("result: %+v", out)
	writeHistory(t, c, run, file)
}

// TestRecordPlanHistories records Plan (D178), like TestRecordRefineHistories:
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordPlanHistories
func TestRecordPlanHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The planner returns a breakdown of an epic, or the split of a story
	// across repositories (D198), which waits for a decision.
	split := testInput
	split.SplitRepos = []string{"misarescu/Goodreads-Clone", "misarescu/GoodreadsCloneMobile"}
	for _, rec := range []struct {
		file  string
		input activities.IssueRunInput
	}{{"plan_proposal_recorded.json", testInput}, {"plan_split_recorded.json", split}} {
		t.Run(rec.file, func(t *testing.T) {
			if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != rec.file {
				t.Skip("not selected")
			}
			queue := fmt.Sprintf("record-plan-%d", time.Now().UnixNano())
			w := worker.New(c, queue, worker.Options{})
			w.RegisterWorkflow(Plan)
			w.RegisterActivity(&stubActivities{opened: make(chan string, 1)})
			if err := w.Start(); err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "plan-gc-1-" + queue, TaskQueue: queue},
				Plan, PlanInput{Issue: rec.input, Snapshot: planSnapshot(t)})
			if err != nil {
				t.Fatal(err)
			}
			var out PlanResult
			if err := run.Get(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			t.Logf("result: %+v", out)
			writeHistory(t, c, run, rec.file)
		})
	}
}

// TestRecordRefineHistories records Refine (D66), like TestRecordInterpretHistories:
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordRefineHistories
func TestRecordRefineHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The refiner returns a refined spec, which waits for approval.
	const file = "refine_proposal_recorded.json"
	if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != file {
		t.Skip("not selected")
	}
	queue := fmt.Sprintf("record-refine-%d", time.Now().UnixNano())
	w := worker.New(c, queue, worker.Options{})
	w.RegisterWorkflow(Refine)
	w.RegisterActivity(&stubActivities{opened: make(chan string, 1)})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "refine-gc-1-" + queue, TaskQueue: queue},
		Refine, RefineInput{Issue: testInput, Snapshot: refineSnapshot(t)})
	if err != nil {
		t.Fatal(err)
	}
	var out RefineResult
	if err := run.Get(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	t.Logf("result: %+v", out)
	writeHistory(t, c, run, file)
}

func TestRecordInterpretHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	scenarios := []struct {
		file       string
		snap       snapshot.Snapshot
		failGate   func(req activities.GateRequest) bool
		failReview func(req activities.VerdictGateRequest) bool
		approve    bool // the decision sent to each human gate the run opens
		protected  bool
		intervene  bool // steer, then abort, the first agent session
		answer     bool // answer a question of the first agent session
		merge      bool // the merge queue merges the change request
		sendBack   bool // ... after sending it back once with a conflict
		changes    bool // the first human gate gets "request changes"
	}{
		// The first command gate fails, the loop back to implement fixes it.
		{"interpret_loop_then_success.json", loopSnapshot(t, loopDefinition), func(req activities.GateRequest) bool {
			return req.StepID == "checks" && req.CommitSHA == fmt.Sprintf("%040d", 1)
		}, nil, false, false, false, false, false, false, false},
		// The command gate keeps failing until maxLoops is used up (recorded before
		// escalation existed, so the run failed there).
		{"interpret_loops_exhausted.json", loopSnapshot(t, loopDefinition), func(req activities.GateRequest) bool { return req.StepID == "checks" }, nil, false, false, false, false, false, false, false},
		// default-build: the reviewer fails the first commit, the loop back to
		// implement fixes it.
		{"interpret_default_build_review_loop.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false },
			func(req activities.VerdictGateRequest) bool { return req.CommitSHA == fmt.Sprintf("%040d", 1) }, false, false, false, false, false, false, false},
		// A definition's human gate after the change request opened, approved.
		{"interpret_human_gate_approved.json", loopSnapshot(t, approvalDefinition), func(activities.GateRequest) bool { return false }, nil, true, false, false, false, false, false, false},
		// maxLoops used up: the gate escalates to a human, who approves.
		{"interpret_loops_exhausted_escalated.json", loopSnapshot(t, loopDefinition),
			func(req activities.GateRequest) bool { return req.StepID == "checks" }, nil, true, false, false, false, false, false, false},
		// default-build on a change to a protected path: the forced human gate, approved.
		{"interpret_protected_changes_approved.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, false, false, false},
		// step-interventions version: a person steers the implement session,
		// then aborts it, which fails the run.
		{"interpret_steer_then_abort.json", loopSnapshot(t, loopDefinition), func(activities.GateRequest) bool { return false }, nil, false, false, true, false, false, false, false},
		// step-answers version: the implement session asks a question, a
		// person answers it, and the run succeeds.
		{"interpret_question_answered.json", loopSnapshot(t, loopDefinition), func(activities.GateRequest) bool { return false }, nil, false, false, false, true, false, false, false},
		// merge-queue version: default-build enqueues its change request on a
		// protected change: the forced gate first, approved, then the queue
		// merges it.
		{"interpret_default_build_merged.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		// merge-queue-loop version: the queue sends the change request back
		// with a conflict, the coder resolves it, and the second pass merges.
		{"interpret_queue_conflict_then_merged.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, false, false, false, true, true, false},
		// merge-approval version: the project asks for merge approval; a
		// person requests changes, the coder makes them, the second ask is
		// approved and the queue merges.
		{"interpret_merge_approval_changes_requested.json", mergeApprovalSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, false, false, false, true, false, true},
		// image-build-events version: agent steps resolve their image as
		// themselves, so a build they wait for is recorded on them.
		{"interpret_image_build_events.json", loopSnapshot(t, loopDefinition), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// bug-findings version: an investigation finds a testable bug, the
		// reproduce step runs, then the fix.
		{"interpret_investigate_testable.json", investigateSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// bug-gates version: a testable bug's test must fail before the fix,
		// and the fix keeps it.
		{"interpret_bug_testable.json", bugSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// concurrent-writers version (D122): the coder and a second writer
		// run at once, the second on its own branch, merged into the issue's;
		// the first checks fail and only the coder runs again.
		{"interpret_concurrent_writers.json", loopSnapshot(t, writersDefinition), failFirst("checks"), nil, false, false, false, false, false, false, false},
		// preview-gate version (D126): the change request's first head fails
		// its suite in a preview, the coder fixes it, the second head passes
		// there, and the queue merges it.
		{"interpret_preview_gate.json", previewSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, true, false, false},
		// disputed-changes version (D128): the e2e gate fails, the coder sent
		// back changes nothing, the test writer fixes its tests with the
		// coder's report, and the merged fix passes.
		{"interpret_disputed_tests.json", loopSnapshot(t, disputeDefinition), failFirst("e2e"), nil, false, false, false, false, false, false, false},
		// side-writer-no-changes version (M20, D254): the side writer has nothing to add
		// on the first pass, so the run goes on to its gates without a merge for it.
		{"interpret_side_writer_no_changes.json", loopSnapshot(t, disputeDefinition), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// side-writer-no-changes-seq version (M20, D255): the same across two repositories,
		// where the group's writers run one after another.
		{"interpret_side_writer_no_changes_multi_repo.json", multiWriterSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// config-change version (D169): the branch the control plane wrote is
		// adopted, its checks pass, the protected change is approved and the
		// queue merges it; no agent runs.
		{"interpret_config_change.json", configChangeSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		// multi-repo version (M15, D175): a coder that changes both repositories of the
		// project, each checked in its own image, the change approved as protected, a
		// change request in each merged through its repository's queue in order.
		{"interpret_multi_repo.json", multiSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		// primary-gates version (D184): the project's e2e gate runs in the primary alone
		// while the checks run in both repositories; the queue gates it in the primary's.
		{"interpret_multi_repo_primary_gate.json", projectGateSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, false, false, false},
		// open-issue version (D177): the coder's role offers the open-issue tool,
		// so the session is started with it; the control plane writes what the
		// agent opens, so the workflow only records the version.
		{"interpret_open_issue.json", loopSnapshot(t, loopDefinition), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// A sub-issue (M15.1, D189): a run in the project's second repository
		// alone, with that repository's own base branch, merged through its queue.
		{"interpret_sub_issue_repository.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		// change-sets version (M15, D179): the same run, whose two change requests are
		// handed to the project's coordinator as one set and merge together.
		{"interpret_multi_repo_change_set.json", multiSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, false, false, false},
		// ... and a set whose merge failed after the first member merged, which the
		// coordinator reverted: the run goes back to the coder and the second set merges.
		{"interpret_multi_repo_change_set_reverted.json", multiSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, false, false, false},
		// joint-change-set version (M15.1, D199): a sub-issue that merges together with
		// another hands its part to their change set; the first set is released because
		// the other member failed, so it takes its place again, and the second merges.
		{"interpret_joint_change_set.json", defaultBuildSnapshot(t), func(activities.GateRequest) bool { return false }, nil, true, false, false, false, false, false, false},
		// suite-gates version (M20, D243): the command gate selects the project's suites
		// by phase, `web` is skipped for its paths, the first run fails and the loop
		// back to implement fixes it.
		{"interpret_suite_gates.json", suitesSnapshot(t, projectSuites...), failFirst("checks"), nil, false, false, false, false, false, false, false},
		// queue-suites version (M20, D244): the run's gates record where each suite
		// passed, `web` skipped for its paths, and the queue gets them all.
		{"interpret_queue_suites.json", suitesSnapshot2(t, suiteMergeDefinition, projectSuites...), failFirst("checks"), nil, false, false, false, false, true, false, false},
		// verify-prove version (M20, D251): the map is proved by a Verify run on the
		// branch, a protected change is approved and the queue merges it; in the second
		// the first proof fails and the map goes back to its writer.
		// benchmark-gate version (M21, D272): the first commit shows no gain over the base
		// and goes back to the coder; the second is kept.
		{"interpret_benchmark_gate.json", perfSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		{"interpret_verify_map.json", verifyMapSnapshot(t, "verify-map"), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		{"interpret_verify_map_loop.json", verifyMapSnapshot(t, "verify-map"), func(activities.GateRequest) bool { return false }, nil, true, true, false, false, true, false, false},
		// plan-propose version (M21, D274): the delegate workflow's lead step returns a
		// breakdown, plan.propose records it and the run ends with the issue delegated.
		{"interpret_delegate.json", delegateSnapshot(t), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// M21 (D271): investigate answers on the issue and ends with no change request.
		{"interpret_investigate_report.json", builtInSnapshot(t, "investigate"), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// answer-only version (D285): the Verify mapper finds the map current and pushes nothing, so
		// its answer is posted on the issue and the run ends with no change request.
		{"interpret_verify_map_current.json", verifyMapSnapshot(t, "verify-maintain"), func(activities.GateRequest) bool { return false }, nil, false, false, false, false, false, false, false},
		// M21 (D271): refactor's first change rewrote an existing test, the tests-unchanged
		// gate sends it back to the coder, the second passes and merges.
		{"interpret_refactor_tests_unchanged.json", builtInSnapshot(t, "refactor"), func(activities.GateRequest) bool { return false }, nil, true, false, false, false, true, false, false},
	}
	// setup adjusts the stub Activities of the scenarios that need more.
	setup := map[string]func(*stubActivities){
		"interpret_disputed_tests.json":         func(s *stubActivities) { s.unchanged = nthSession("implement", 2) },
		"interpret_side_writer_no_changes.json": func(s *stubActivities) { s.unchanged = nthSession("e2e-tests", 1) },
		"interpret_side_writer_no_changes_multi_repo.json": func(s *stubActivities) {
			s.multi, s.unchanged = true, nthSession("e2e-tests", 1)
		},
		"interpret_multi_repo.json": func(s *stubActivities) { s.multi = true },
		"interpret_multi_repo_primary_gate.json": func(s *stubActivities) {
			s.multi, s.submits = true, make(chan activities.SubmitSetRequest, 2)
		},
		"interpret_multi_repo_change_set.json": func(s *stubActivities) {
			s.multi, s.submits = true, make(chan activities.SubmitSetRequest, 2)
		},
		"interpret_multi_repo_change_set_reverted.json": func(s *stubActivities) {
			s.multi, s.submits, s.revertFirst = true, make(chan activities.SubmitSetRequest, 2), true
		},
		"interpret_joint_change_set.json":         func(s *stubActivities) { s.parts = make(chan activities.JointPartRequest, 2) },
		"interpret_verify_map_current.json":       func(s *stubActivities) { s.unchanged = nthSession("implement", 1) },
		"interpret_verify_map_loop.json":          func(s *stubActivities) { s.failProofs = 1 },
		"interpret_refactor_tests_unchanged.json": func(s *stubActivities) { s.failTests = 1 },
		"interpret_benchmark_gate.json": func(s *stubActivities) {
			s.failBenchmark = func(req activities.BenchmarkRequest) bool { return req.CommitSHA == fmt.Sprintf("%040d", 1) }
		},
	}
	for i, sc := range scenarios {
		if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != sc.file {
			continue // never rewrite a fixture that already exists by accident
		}
		t.Run(sc.file, func(t *testing.T) {
			queue := fmt.Sprintf("record-%d-%d", time.Now().UnixNano(), i)
			w := worker.New(c, queue, worker.Options{})
			w.RegisterWorkflow(Interpret)
			// The Verify run of verify.prove is a child; its own recording is
			// verify_run_*.json, so here it ends at once.
			w.RegisterWorkflowWithOptions(func(workflow.Context, activities.VerifyRunInput) (VerifyRunResult, error) {
				return VerifyRunResult{Status: domain.VerifyPassed}, nil
			}, workflow.RegisterOptions{Name: "VerifyRun"})
			stub := &stubActivities{failGate: sc.failGate, failReview: sc.failReview, opened: make(chan string, 4), protected: sc.protected,
				enqueued: make(chan activities.EnqueueRequest, 2)}
			if sc.intervene {
				stub.started, stub.abort = make(chan string, 1), make(chan struct{})
			}
			if sc.answer {
				stub.started, stub.answered = make(chan string, 1), make(chan struct{})
			}
			if f := setup[sc.file]; f != nil {
				f(stub)
			}
			w.RegisterActivity(stub)
			if err := w.Start(); err != nil {
				t.Fatal(err)
			}
			defer w.Stop()

			run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "issue-gc-1-" + queue, TaskQueue: queue},
				Interpret, InterpretInput{Issue: recordedIssue(sc.file), Snapshot: sc.snap})
			if err != nil {
				t.Fatal(err)
			}
			if sc.intervene {
				go func() { // a person steers the running session, then aborts it
					id := <-stub.started
					_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), SteerSignal, StepIntervention{StepRunID: id, By: "ana", Text: "use the helper"})
					_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), AbortSignal, StepIntervention{StepRunID: id, By: "ana", Text: "wrong approach"})
				}()
			}
			if sc.answer {
				go func() { // a person answers the running session's question
					id := <-stub.started
					_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), AnswerSignal, StepIntervention{StepRunID: id, By: "ana", Text: "8080", QuestionID: "q1"})
				}()
			}
			if sc.merge {
				go func() { // the merge queue answers each enqueue
					for req := range stub.enqueued {
						out := QueueOutcome{StepID: req.StepID, Attempt: req.Attempt, Kind: QueueOutcomeMerged, MergeSHA: "m3rge", HeadSHA: req.HeadSHA}
						if sc.sendBack && req.Attempt == 1 {
							out = QueueOutcome{StepID: req.StepID, Attempt: req.Attempt, Kind: QueueOutcomeConflict, Reason: "conflicts with main",
								Conflicts: []string{"web/App.jsx"}, Feedback: "### web/App.jsx\n+import Shelves", HeadSHA: req.HeadSHA}
						}
						_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), MergeQueueOutcomeSignal, out)
					}
				}()
			}
			if stub.submits != nil {
				go func() { // the coordinator answers each set
					for n := 1; ; n++ {
						req, ok := <-stub.submits
						if !ok {
							return
						}
						first := req.Members[0]
						out := ChangeSetOutcome{SetID: stubSetID(n), StepID: first.StepID, Attempt: first.Attempt, Kind: activities.SetOutcomeMerged}
						for _, m := range req.Members {
							out.Members = append(out.Members, activities.MemberResult{Repo: m.Issue.Repo, Dir: m.Dir, Merged: true, MergeSHA: "m3rge"})
						}
						if stub.revertFirst && n == 1 {
							out.Kind, out.Repo, out.FailedKind, out.Reason = activities.SetOutcomeReverted, req.Members[1].Issue.Repo, QueueOutcomeRefused, "branch protection"
							out.Members[0].Merged, out.Members[0].Reverted, out.Members[1].Merged = false, true, false
						}
						_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), activities.ChangeSetOutcomeSignal, out)
					}
				}()
			}
			if stub.parts != nil {
				go func() { // the coordinator answers each part: the first set is released, the second merges
					for n := 1; ; n++ {
						req, ok := <-stub.parts
						if !ok {
							return
						}
						out := ChangeSetOutcome{SetID: stubSetID(n), RunID: req.RunID, StepID: req.StepID, Attempt: req.Attempt, Kind: activities.SetOutcomeMerged}
						if n == 1 {
							out.Kind, out.Repo, out.FailedIssue, out.Reason = QueueOutcomeRed, "misarescu/gateway", "0198f2a4-1111-7000-8000-000000000002", "the checks failed"
						}
						_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), activities.ChangeSetOutcomeSignal, out)
					}
				}()
			}
			go func() { // a person decides each human gate the run opens
				first := true
				for id := range stub.opened {
					if sc.changes && first {
						first = false
						_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), HumanDecisionSignal,
							HumanDecision{StepRunID: id, By: "web", Comment: "keep the old route too", Action: DecisionRequestChanges})
						continue
					}
					_ = c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), HumanDecisionSignal,
						HumanDecision{StepRunID: id, Approved: sc.approve, By: "web", Comment: "recorded"})
				}
			}()
			var out IssueRunResult
			if err := run.Get(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			close(stub.opened)
			if stub.parts != nil {
				close(stub.parts)
			}
			t.Logf("result: %+v", out)
			writeHistory(t, c, run, sc.file)
		})
	}
}

// failFirst fails a gate step's first execution only.
func failFirst(stepID string) func(req activities.GateRequest) bool {
	var mu sync.Mutex
	failed := false
	return func(req activities.GateRequest) bool {
		mu.Lock()
		defer mu.Unlock()
		if req.StepID != stepID || failed {
			return false
		}
		failed = true
		return true
	}
}

// nthSession matches the n-th session of an agent step; the stub calls it
// holding its lock.
func nthSession(stepID string, n int) func(run activities.StartRunResult) bool {
	seen := 0
	return func(run activities.StartRunResult) bool {
		if run.Step.StepID != stepID {
			return false
		}
		seen++
		return seen == n
	}
}

// writeHistory saves a finished workflow's history to testdata/ for the replayer.
func writeHistory(t *testing.T, c client.Client, run client.WorkflowRun, file string) {
	t.Helper()
	var events []*historypb.HistoryEvent
	it := c.GetWorkflowHistory(t.Context(), run.GetID(), run.GetRunID(), false, 0)
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	raw, err := protojson.MarshalOptions{Indent: "  "}.Marshal(&historypb.History{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("testdata", file), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *stubActivities) CheckQueueEntry(context.Context, activities.IssueRunInput, int) (activities.QueueEntryState, error) {
	return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestOpen}, nil
}

func (s *stubActivities) UpdateBranch(_ context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conflict {
		return activities.BranchUpdateResult{Outcome: activities.BranchConflict, BaseSHA: fmt.Sprintf("%040d", 200), Conflicts: []string{"web/App.jsx"}}, nil
	}
	s.pushes++
	return activities.BranchUpdateResult{Outcome: activities.BranchUpdated, HeadSHA: fmt.Sprintf("%040d", 100+s.pushes),
		BaseSHA: fmt.Sprintf("%040d", 200+s.pushes)}, nil
}

func (s *stubActivities) MergeQueued(_ context.Context, req activities.QueueMergeRequest) (activities.QueueMergeResult, error) {
	if s.pushes == 1 { // the base moved after the first update
		return activities.QueueMergeResult{Outcome: activities.QueueBaseMoved, Reason: "main moved"}, nil
	}
	return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: "m3rge"}, nil
}

// TestRecordMergeQueueHistories records MergeQueue (D87): an entry whose
// update is checked, the base moves before the merge, and the second try
// merges; the issue workflow it signals is gone.
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordMergeQueueHistories
func TestRecordMergeQueueHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	queue := fmt.Sprintf("record-mq-%d", time.Now().UnixNano())
	w := worker.New(c, queue, worker.Options{})
	w.RegisterWorkflow(MergeQueue)
	stub := &stubActivities{failGate: func(activities.GateRequest) bool { return false }}
	w.RegisterActivity(stub)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	entry := QueueEntry{Issue: testInput, RunID: testRun.RunID, WorkflowID: "issue-gc-1-gone", StepID: "enqueue", Attempt: 1,
		ChangeRequestID: "0198f2a4-4444-7000-8000-000000000004", Number: 42, Branch: testRun.Branch, HeadSHA: fmt.Sprintf("%040d", 1),
		Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run lint", "mise run test"}}}, Method: domain.MergeSquash,
		Title: "gc-1: Add search (#42)"}
	run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: MergeQueueWorkflowID("misarescu/Goodreads-Clone") + "-" + queue, TaskQueue: queue},
		MergeQueue, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{entry}})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Get(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	file := "merge_queue_base_moved_then_merged.json"
	if only := os.Getenv("FRANKIE_RECORD_ONLY"); only == "merge_queue_ci_failed.json" {
		// provider-checks version: Frankie's checks pass on the update, the
		// repo's own CI fails.
		stub.ciFails, file = true, only
		entry.WorkflowID = "issue-gc-1-gone-ci"
		run, err = c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: MergeQueueWorkflowID("misarescu/Goodreads-Clone") + "-ci-" + queue, TaskQueue: queue},
			MergeQueue, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("FRANKIE_RECORD_ONLY") == "merge_queue_conflict.json" {
		// conflict-context version: the update conflicts, and both sides go back.
		stub.conflict, file = true, "merge_queue_conflict.json"
		entry.WorkflowID = "issue-gc-1-gone-conflict"
		run, err = c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: MergeQueueWorkflowID("misarescu/Goodreads-Clone") + "-c-" + queue, TaskQueue: queue},
			MergeQueue, MergeQueueInput{Repo: "misarescu/Goodreads-Clone", Pending: []QueueEntry{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	writeHistory(t, c, run, file)
}

// mergeApprovalSnapshot is default-build for a project that approves merges.
func mergeApprovalSnapshot(t *testing.T) snapshot.Snapshot {
	s := defaultBuildSnapshot(t)
	s.MergeApproval = true
	return s
}

// releaseStub answers for the release Activities in a recording.
type releaseStub struct {
	failVerify bool
	// failDeploy makes staging never become healthy (M18, D224).
	failDeploy bool
	// agent turns the release agent on (D129).
	agent bool
	// awaitFor makes waiting for a stage take this long, so signals arrive
	// while a release runs.
	awaitFor time.Duration
	// gated puts a human gate before production (D139); gates receives the
	// step run ID of each gate opened.
	gated bool
	gates chan string
	// rollout replaces production with a progressive stage and ships a flag
	// (D161).
	rollout bool
	// flags gives staging a flag driver and the release the flag new-ui
	// (D162); failFlagState is the flag state whose verification fails.
	flags         bool
	failFlagState string
	// repositories makes the release one of two repositories with a stage in
	// each (D185) and the release agent on; mobileUnchanged leaves the
	// mobile client without a version of its own (D186).
	repositories    bool
	mobileUnchanged bool
	// versions gives the mobile client's stage a driver that publishes its
	// version (D196).
	versions bool
	// verifyAfter gives staging an afterRelease Verify target (M20, D250).
	verifyAfter bool
}

func (s *releaseStub) StartVerifyRuns(context.Context, activities.StartVerifyRunsRequest) error {
	return nil
}

func (s *releaseStub) PrepareRelease(_ context.Context, req activities.PrepareReleaseRequest) (activities.ReleasePlan, error) {
	if s.repositories {
		mobile := req.SHA
		for _, c := range req.Commits {
			if c.Repo == "misarescu/GoodreadsCloneMobile" {
				mobile = c.SHA
			}
		}
		return activities.ReleasePlan{ReleaseID: "0198f2a4-5555-7000-8000-" + req.SHA[:12], Status: domain.ReleaseInProgress, Issues: []string{"gc-1", "gc-2"}, Agent: true,
			Stages: []activities.ReleaseStage{
				{Name: "staging", Driver: "flux", Repo: "misarescu/Goodreads-Clone", Config: []byte(`{"path":"apps/goodreads/staging"}`), URL: "https://goodreads-stg.example.ts.net", Verify: "e2e-suite", Rollback: true},
				{Name: "store", Driver: "github-releases", Repo: "misarescu/GoodreadsCloneMobile", Config: []byte(`{}`), Versions: s.versions},
			},
			Repos: []activities.ReleaseRepo{
				{Repo: "misarescu/Goodreads-Clone", SHA: req.SHA, BaseBranch: "main", Versioned: true},
				{Repo: "misarescu/GoodreadsCloneMobile", SHA: mobile, BaseBranch: "main", Versioned: !s.mobileUnchanged},
			}}, nil
	}
	if s.rollout {
		return activities.ReleasePlan{ReleaseID: "0198f2a4-5555-7000-8000-" + req.SHA[:12], Status: domain.ReleaseInProgress, Issues: []string{"gc-1"}, Flags: []string{"new-ui"},
			Stages: []activities.ReleaseStage{
				{Name: "staging", Driver: "flux", Config: []byte(`{"path":"apps/goodreads/staging"}`), URL: "https://goodreads-stg.example.ts.net", Verify: "e2e-suite", Rollback: true},
				{Name: "rollout", Driver: "flagd", Config: []byte(`{"repo":"misarescu/Goodreads-CD","path":"apps/goodreads/staging/flags.json"}`), Rollback: true, Progressive: true,
					Steps: []config.RolloutStep{{Name: "internal"}, {Name: "full"}}},
			}}, nil
	}
	plan := activities.ReleasePlan{ReleaseID: "0198f2a4-5555-7000-8000-" + req.SHA[:12], Status: domain.ReleaseInProgress, Issues: []string{"gc-1"}, Agent: s.agent,
		Stages: []activities.ReleaseStage{
			{Name: "staging", Driver: "flux", Config: []byte(`{"path":"apps/goodreads/staging"}`), URL: "https://goodreads-stg.example.ts.net", Verify: "e2e-suite", Rollback: true},
			{Name: "production", Driver: "flux", Config: []byte(`{"path":"apps/goodreads/production"}`), Rollback: true, Gate: map[bool]string{true: config.GateHuman}[s.gated]},
		}}
	if s.verifyAfter {
		plan.Stages[0].VerifyTargets = []string{"nightly"}
	}
	if s.flags {
		plan.Flags = []string{"new-ui"}
		plan.Stages[0].Flags = &activities.ReleaseStageFlags{Driver: "flagd", Config: []byte(`{"path":"apps/goodreads/staging/flags.json"}`), Keys: plan.Flags}
	}
	return plan, nil
}

func (s *releaseStub) OpenReleaseGate(context.Context, activities.ReleaseGateRequest) (string, error) {
	const id = "0198f2a4-6666-7000-8000-000000000001"
	s.gates <- id
	return id, nil
}

func (s *releaseStub) CloseHumanGate(context.Context, activities.HumanGateClose) error { return nil }

func (s *releaseStub) StartDeployment(_ context.Context, req activities.StageRequest) (string, error) {
	return "0198f2a4-6666-7000-8000-00000000000" + map[string]string{"staging": "1", "production": "2", "rollout": "3", "store": "4"}[req.Stage.Name], nil
}

func (s *releaseStub) StartFlagRollouts(_ context.Context, req activities.StartFlagRolloutsRequest) ([]string, error) {
	return req.Flags, nil
}

func (s *releaseStub) PublishStage(context.Context, activities.StageRequest) error { return nil }

func (s *releaseStub) AwaitStage(context.Context, activities.StageRequest) (activities.StageStatus, error) {
	time.Sleep(s.awaitFor)
	if s.failDeploy {
		return activities.StageStatus{Reason: "the Application is Degraded"}, nil
	}
	return activities.StageStatus{Ready: true}, nil
}

// The flag Activities of a stage verified in both flag states (D162).

func (s *releaseStub) PublishStageFlags(context.Context, activities.StageRequest) (json.RawMessage, error) {
	return json.RawMessage(`{"flags":{"new-ui":{"revision":"off"}}}`), nil
}

func (s *releaseStub) PromoteStageFlags(context.Context, activities.StageRequest) (json.RawMessage, error) {
	return json.RawMessage(`{"flags":{"new-ui":{"revision":"full"}}}`), nil
}

func (s *releaseStub) AwaitStageFlags(context.Context, activities.StageRequest) (activities.StageStatus, error) {
	return activities.StageStatus{Ready: true}, nil
}

func (s *releaseStub) RollbackStageFlags(context.Context, activities.StageRequest) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (s *releaseStub) VerifyStage(_ context.Context, req activities.StageRequest) (activities.Verification, error) {
	if s.flags && req.FlagState != "" && req.FlagState == s.failFlagState {
		return activities.Verification{Summary: "1 of 12 tests failed: Books/new-ui",
			Failures: []activities.TestFailure{{Test: "Books/new-ui", IssueKeys: []string{"gc-1"}, Message: "expected the new UI"}}}, nil
	}
	if s.failVerify && req.Stage.Name == "staging" {
		return activities.Verification{Summary: "1 of 12 tests failed: Books/search",
			Failures: []activities.TestFailure{{Test: "Books/search", IssueKeys: []string{"gc-1"}, Message: "expected 200, got 500"}}}, nil
	}
	return activities.Verification{Passed: true, Summary: "12 tests passed"}, nil
}

func (s *releaseStub) EndDeployment(context.Context, activities.EndDeploymentRequest) error {
	return nil
}
func (s *releaseStub) RollbackStage(context.Context, activities.StageRequest) error { return nil }
func (s *releaseStub) FinishRelease(context.Context, activities.FinishReleaseRequest) error {
	return nil
}

func (s *releaseStub) ReportReleaseFailure(context.Context, activities.ReleaseFailureReport) (string, error) {
	return "https://github.com/misarescu/Goodreads-Clone/issues/131", nil
}

// The release agent's Activities (D129).

func (s *releaseStub) PrepareReleaseSession(_ context.Context, req activities.ReleaseAgentRequest) (activities.ReleaseSession, error) {
	step := map[string]string{activities.ReleaseStepNotes: "1", activities.ReleaseStepAnalysis: "2"}[req.Step]
	if strings.Contains(req.Repo, "Mobile") {
		step = "3"
	}
	return activities.ReleaseSession{
		Issue: activities.IssueRunInput{IssueKey: "release-0000000", Title: "Release 0000000", Spec: "Write the release notes.", Repo: "misarescu/Goodreads-Clone", BaseBranch: "main"},
		Run: activities.StartRunResult{RunID: "0198f2a4-7777-7000-8000-000000000001", StepRunID: "0198f2a4-8888-7000-8000-00000000000" + step,
			Branch: "agent/release-0000000/" + req.Step, ReleaseID: req.ReleaseID,
			Step: &activities.AgentStep{StepID: req.Step, Role: "release-agent", RoleVersion: 1, Timeout: 20 * time.Minute, Inputs: []string{"spec"}, Contract: "release-notes"}},
	}, nil
}

func (s *releaseStub) EnsureStepImage(context.Context, activities.IssueRunInput, string, string) (string, error) {
	return "localhost:30500/toolchains/goodreads@sha256:1111111111111111111111111111111111111111111111111111111111111111", nil
}

func (s *releaseStub) LaunchAgentPod(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
	return activities.AgentPod{Name: "release-agent-" + run.Step.StepID, IP: "10.48.0.9"}, nil
}

func (s *releaseStub) RunAgentSession(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
	if run.Step.StepID == activities.ReleaseStepAnalysis {
		return activities.SessionResult{Status: "succeeded", Result: `{"suspects":[{"issue":"gc-1","likelihood":"high","why":"search pages"}],"summary":"gc-1 changed search"}`}, nil
	}
	return activities.SessionResult{Status: "succeeded", Result: `{"bump":"minor","reason":"a new endpoint","notes":"- gc-1: search"}`}, nil
}

func (s *releaseStub) DeleteAgentPod(context.Context, string) error         { return nil }
func (s *releaseStub) FinishStep(context.Context, activities.StepEnd) error { return nil }

func (s *releaseStub) RecordReleaseNotes(context.Context, activities.ReleaseNotesRequest) (domain.NotesSource, error) {
	return domain.NotesByAgent, nil
}

func (s *releaseStub) PublishVersion(context.Context, string) (activities.PublishedVersion, error) {
	return activities.PublishedVersion{Version: "v0.1.0", URL: "https://github.com/misarescu/Goodreads-Clone/releases/tag/v0.1.0"}, nil
}

func (s *releaseStub) PublishRepoVersion(_ context.Context, req activities.PublishRepoVersionRequest) (activities.PublishedVersion, error) {
	return activities.PublishedVersion{Version: "v0.1.0", URL: "https://github.com/" + req.Repo + "/releases/tag/v0.1.0"}, nil
}

func (s *releaseStub) FinishReleaseRun(context.Context, string) error { return nil }

// releaseCommits is the commits of the project of the primary repository and
// its mobile member (D180).
func releaseCommits(primary, mobile string) []domain.ReleaseCommit {
	return []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: primary}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: mobile}}
}

// TestRecordReleaseHistories records Release (D114): a release through two
// stages; one whose staging verification fails and is rolled back; two
// requests arriving during a release, batched into one more; and (D115) a
// failed verification that opens a bug issue. FRANKIE_RECORD_ONLY records one
// file, so the others stay as recorded.
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 FRANKIE_RECORD_ONLY=release_bug_issue.json mise exec -- go test -tags record ./internal/workflow -run TestRecordReleaseHistories
func TestRecordReleaseHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sha := func(n int) string { return fmt.Sprintf("%040d", n) }
	for _, rec := range []struct {
		file    string
		stub    *releaseStub
		signals []string
		// requests, when set, replace the first request and add the signals
		// after it, with the commits of each (D180).
		requests []ReleaseRequest
	}{
		{"release_succeeded.json", &releaseStub{}, nil, nil},
		{"release_verify_failed_rolled_back.json", &releaseStub{failVerify: true}, nil, nil},
		{"release_batched.json", &releaseStub{awaitFor: 2 * time.Second}, []string{sha(2), sha(3)}, nil},
		{"release_bug_issue.json", &releaseStub{failVerify: true}, nil, nil},
		// release-deployment-bug-issue version (M18, D224): a deployment that
		// fails and is rolled back opens a bug issue too.
		{"release_deployment_bug_issue.json", &releaseStub{failDeploy: true}, nil, nil},
		// release-agent version (D129): notes while the stages deploy, then
		// the version; and the analysis of a failed verification.
		{"release_agent_versioned.json", &releaseStub{agent: true}, nil, nil},
		{"release_agent_analysis.json", &releaseStub{agent: true, failVerify: true}, nil, nil},
		// release-stage-gate version (D139): production waits for a person.
		{"release_gate_approved.json", &releaseStub{gated: true, gates: make(chan string, 1)}, nil, nil},
		// flag-rollout version (D161): a progressive stage publishes the
		// release's flags and starts their rollouts.
		{"release_flag_rollout.json", &releaseStub{rollout: true}, nil, nil},
		// flag-states version (D162): staging verified with the flags off and
		// on; and the flags failing the suite once on.
		{"release_flag_states.json", &releaseStub{flags: true}, nil, nil},
		{"release_flag_states_failed.json", &releaseStub{flags: true, failFlagState: "on"}, nil, nil},
		// release-commits (D180): a release of a project of two repositories,
		// and a later change of only the member, which releases the same
		// primary commit with the member's new one.
		{"release_several_repositories.json", &releaseStub{}, nil, []ReleaseRequest{{SHA: sha(1), Commits: releaseCommits(sha(1), sha(2))}}},
		{"release_member_only.json", &releaseStub{awaitFor: 2 * time.Second}, nil, []ReleaseRequest{
			{SHA: sha(1), Commits: releaseCommits(sha(1), sha(2))}, {SHA: sha(1), Commits: releaseCommits(sha(1), sha(3))}}},
		// release-per-repo (D185, D186): each repository declares its own
		// stage and gets its own notes and version; and one that did not
		// change gets neither.
		{"release_repository_versions.json", &releaseStub{repositories: true}, nil, []ReleaseRequest{{SHA: sha(1), Commits: releaseCommits(sha(1), sha(2))}}},
		{"release_unchanged_repository.json", &releaseStub{repositories: true, mobileUnchanged: true}, nil, []ReleaseRequest{{SHA: sha(1), Commits: releaseCommits(sha(1), sha(2))}}},
		// release-github-releases (D185, D196): the mobile client's stage
		// publishes its version, after its notes.
		{"release_github_releases.json", &releaseStub{repositories: true, versions: true}, nil, []ReleaseRequest{{SHA: sha(1), Commits: releaseCommits(sha(1), sha(2))}}},
		// release-verify-runs (M20, D250): staging passed, its afterRelease
		// Verify target starts.
		{"release_verify_runs.json", &releaseStub{verifyAfter: true}, nil, nil},
	} {
		if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != rec.file {
			continue
		}
		queue := fmt.Sprintf("record-rel-%d", time.Now().UnixNano())
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(Release)
		w.RegisterActivity(rec.stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		first := ReleaseRequest{SHA: sha(1)}
		if len(rec.requests) > 0 {
			first = rec.requests[0]
		}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: ReleaseWorkflowID("misarescu/Goodreads-Clone") + "-" + queue, TaskQueue: queue},
			Release, ReleaseInput{Repo: "misarescu/Goodreads-Clone", Pending: &first})
		if err != nil {
			t.Fatal(err)
		}
		if len(rec.signals) > 0 || len(rec.requests) > 1 {
			time.Sleep(time.Second) // the first release is waiting for staging
		}
		for _, r := range rec.requests[min(1, len(rec.requests)):] {
			if err := c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), ReleaseRequestSignal, r); err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range rec.signals {
			if err := c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), ReleaseRequestSignal, ReleaseRequest{SHA: s}); err != nil {
				t.Fatal(err)
			}
		}
		if rec.stub.gated {
			d := HumanDecision{StepRunID: <-rec.stub.gates, Approved: true, By: "mihai"}
			if err := c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), HumanDecisionSignal, d); err != nil {
				t.Fatal(err)
			}
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		writeHistory(t, c, run, rec.file)
		w.Stop()
	}
}

// previewCheckStub answers for the preview check's Activities in a recording
// (D158).
type previewCheckStub struct {
	failSuite bool
	// gates receives the step run ID of the human gate opened.
	gates chan string
}

func (s *previewCheckStub) StartPreviewCheck(context.Context, activities.PreviewCheckInput) (activities.PreviewCheckStarted, error) {
	return activities.PreviewCheckStarted{CheckID: "0198f2a4-aaaa-7000-8000-000000000001", RunID: "0198f2a4-bbbb-7000-8000-000000000001"}, nil
}

func (s *previewCheckStub) SetPreviewStatus(context.Context, activities.PreviewStatusRequest) error {
	return nil
}

func (s *previewCheckStub) StartStep(_ context.Context, in activities.StepStart) (string, error) {
	return "0198f2a4-cccc-7000-8000-00000000000" + map[string]string{"ci": "1", "preview": "2"}[in.StepID], nil
}

func (s *previewCheckStub) FinishStep(context.Context, activities.StepEnd) error { return nil }

func (s *previewCheckStub) AwaitProviderChecks(_ context.Context, req activities.ProviderChecksRequest) (activities.GateOutcome, error) {
	return activities.GateOutcome{StepRunID: req.StepRunID, Passed: true, Summary: "the repo's CI passed (2 checks)"}, nil
}

func (s *previewCheckStub) PublishPreview(context.Context, activities.PreviewRequest) (activities.PreviewPublished, error) {
	return activities.PreviewPublished{ChangeRequest: 7, State: []byte(`{"commit":"c1"}`)}, nil
}

func (s *previewCheckStub) AwaitPreview(context.Context, activities.PreviewRequest) (activities.StageStatus, error) {
	return activities.StageStatus{Ready: true}, nil
}

func (s *previewCheckStub) VerifyPreview(context.Context, activities.PreviewRequest) (activities.Verification, error) {
	if s.failSuite {
		return activities.Verification{Summary: "1 of 219 tests failed", Failures: []activities.TestFailure{{Test: "gc-1 search", Message: "expected 200, got 500"}}}, nil
	}
	return activities.Verification{Passed: true, Summary: "219 tests passed"}, nil
}

func (s *previewCheckStub) RemovePreview(context.Context, activities.PreviewRequest) error {
	return nil
}

func (s *previewCheckStub) FinishPreview(_ context.Context, res activities.PreviewResult) (activities.GateOutcome, error) {
	return activities.PreviewOutcome(res.StepRunID, res.Details), nil
}

func (s *previewCheckStub) RecordPreviewCheck(context.Context, activities.PreviewCheckUpdate) error {
	return nil
}

func (s *previewCheckStub) OpenPreviewGate(context.Context, activities.PreviewGateRequest) (string, error) {
	const id = "0198f2a4-dddd-7000-8000-000000000001"
	s.gates <- id
	return id, nil
}

func (s *previewCheckStub) CloseHumanGate(context.Context, activities.HumanGateClose) error {
	return nil
}

// flagRolloutStub answers for the FlagRollout Activities in a recording
// (D161).
type flagRolloutStub struct {
	// gates receives the step run ID of each human gate opened.
	gates chan string
	// notServed makes the stage never serve the promoted step.
	notServed bool
	// advise turns the release agent on (D212): each gate gets an advice
	// session. hang keeps it running until it is canceled; otherwise it ends
	// at once, and advised receives a value for each session that ended, so
	// the recording decides after it.
	advise  bool
	hang    bool
	advised chan struct{}
	// started receives a value when a session that hangs has started.
	started chan struct{}
}

func (s *flagRolloutStub) PlanRolloutAdvice(_ context.Context, st activities.FlagStep) (activities.RolloutAdvicePlan, error) {
	if !s.advise {
		return activities.RolloutAdvicePlan{}, nil
	}
	return activities.RolloutAdvicePlan{Advise: true, Request: activities.ReleaseAgentRequest{ReleaseID: "0198f2a4-6666-7000-8000-000000000001", Repo: st.Repo, SHA: "ccccccc",
		BaseBranch: "main", Step: activities.ReleaseStepAdvice, Advice: &activities.RolloutAdviceTarget{Flag: "new-ui", Stage: st.Stage.Name, Step: st.Step()}}}, nil
}

func (s *flagRolloutStub) PrepareReleaseSession(_ context.Context, req activities.ReleaseAgentRequest) (activities.ReleaseSession, error) {
	id := activities.AdviceStepID(*req.Advice)
	return activities.ReleaseSession{Issue: activities.IssueRunInput{IssueKey: "release-ccccccc", Repo: req.Repo, BaseBranch: "main"},
		Run: activities.StartRunResult{RunID: "0198f2a4-7777-7000-8000-000000000001", StepRunID: "0198f2a4-8888-7000-8000-000000000009",
			Branch: "agent/release-ccccccc/" + id, ReleaseID: req.ReleaseID,
			Step: &activities.AgentStep{StepID: id, Role: "release-agent", RoleVersion: 2, Timeout: 20 * time.Minute, Inputs: []string{"spec"}, Contract: config.ContractRolloutAdvice, FactoryDriver: true}}}, nil
}

func (s *flagRolloutStub) EnsureStepImage(context.Context, activities.IssueRunInput, string, string) (string, error) {
	return "localhost:30500/toolchains/goodreads@sha256:1111111111111111111111111111111111111111111111111111111111111111", nil
}

func (s *flagRolloutStub) LaunchAgentPod(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
	return activities.AgentPod{Name: "release-agent-" + run.Step.StepID, IP: "10.48.0.9"}, nil
}

// RunAgentSession ends at once, or when the workflow cancels it; it
// heartbeats so the cancellation reaches it.
func (s *flagRolloutStub) RunAgentSession(ctx context.Context, _ activities.IssueRunInput, _ activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
	if s.hang {
		s.started <- struct{}{}
	}
	for s.hang {
		select {
		case <-ctx.Done():
			return activities.SessionResult{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			activity.RecordHeartbeat(ctx)
		}
	}
	return activities.SessionResult{Status: "succeeded", Result: "proposed advance"}, nil
}

func (s *flagRolloutStub) DeleteAgentPod(context.Context, string) error { return nil }

func (s *flagRolloutStub) FinishStep(context.Context, activities.StepEnd) error {
	if s.advised != nil {
		s.advised <- struct{}{}
	}
	return nil
}

func (s *flagRolloutStub) StartFlagRolloutRun(context.Context, activities.FlagRolloutInput) (activities.FlagRolloutStarted, error) {
	return activities.FlagRolloutStarted{RunID: "0198f2a4-9999-7000-8000-000000000001"}, nil
}

func (s *flagRolloutStub) OpenFlagStep(_ context.Context, st activities.FlagStep) (string, error) {
	id := fmt.Sprintf("0198f2a4-aaaa-7000-8000-00000000000%d", st.Index+1)
	if st.Step().Approval() {
		s.gates <- id
	}
	return id, nil
}

func (s *flagRolloutStub) PromoteFlag(context.Context, activities.FlagStep) (json.RawMessage, error) {
	return json.RawMessage(`{"flags":{"new-ui":{"revision":"r"}}}`), nil
}

func (s *flagRolloutStub) AwaitFlag(context.Context, activities.FlagStep) (activities.StageStatus, error) {
	if s.notServed {
		return activities.StageStatus{Reason: "rollout did not run ccccccc within 15m0s: flag new-ui is served at \"\""}, nil
	}
	return activities.StageStatus{Ready: true}, nil
}

func (s *flagRolloutStub) RollbackFlag(context.Context, activities.FlagStep) error { return nil }
func (s *flagRolloutStub) RecordFlagStep(context.Context, activities.FlagStep) error {
	return nil
}
func (s *flagRolloutStub) EndFlagRollout(context.Context, activities.EndFlagRolloutRequest) error {
	return nil
}
func (s *flagRolloutStub) CloseHumanGate(context.Context, activities.HumanGateClose) error {
	return nil
}

// TestRecordFlagRolloutHistories records FlagRollout (D161): a rollout every
// gate of which a person approves; one rejected at its first gate, which
// holds the flag; and one whose first step the stage never serves, which is
// rolled back. FRANKIE_RECORD_ONLY records one file.
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordFlagRolloutHistories
func TestRecordFlagRolloutHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, rec := range []struct {
		file      string
		stub      *flagRolloutStub
		decisions []bool // one per gate that opens
	}{
		{"flag_rollout_completed.json", &flagRolloutStub{gates: make(chan string, 4)}, []bool{true, true, true}},
		{"flag_rollout_rejected.json", &flagRolloutStub{gates: make(chan string, 4)}, []bool{false}},
		{"flag_rollout_rolled_back.json", &flagRolloutStub{gates: make(chan string, 4), notServed: true}, []bool{true}},
		{"flag_rollout_advice.json", &flagRolloutStub{gates: make(chan string, 4), advise: true, advised: make(chan struct{}, 8)}, []bool{true, true, true}},
		{"flag_rollout_advice_canceled.json", &flagRolloutStub{gates: make(chan string, 4), advise: true, hang: true, started: make(chan struct{}, 8), advised: make(chan struct{}, 8)}, []bool{true, false}},
	} {
		if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != rec.file {
			continue
		}
		queue := fmt.Sprintf("record-flag-%d", time.Now().UnixNano())
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(FlagRollout)
		w.RegisterActivity(rec.stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "record-" + queue, TaskQueue: queue}, FlagRollout, flagRolloutInput())
		if err != nil {
			t.Fatal(err)
		}
		for _, approved := range rec.decisions {
			gate := <-rec.stub.gates
			switch {
			case rec.stub.advise && rec.stub.hang:
				<-rec.stub.started // the person decides while the agent still works
			case rec.stub.advise:
				<-rec.stub.advised // the agent's advice is in before the person decides
			}
			d := HumanDecision{StepRunID: gate, Approved: approved, By: "mihai"}
			if !approved {
				d.Comment = "not before the launch"
			}
			if err := c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), HumanDecisionSignal, d); err != nil {
				t.Fatal(err)
			}
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		writeHistory(t, c, run, rec.file)
		w.Stop()
	}
}

// TestRecordPreviewCheckHistories records PreviewCheck (D158): a check that
// passes, one whose suite fails in the preview, and one that waits for a
// person (previewChecks: human) before it runs.
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordPreviewCheckHistories
func TestRecordPreviewCheckHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, rec := range []struct {
		file string
		mode string
		stub *previewCheckStub
	}{
		{"preview_check_passed.json", config.PreviewChecksAuto, &previewCheckStub{}},
		{"preview_check_failed.json", config.PreviewChecksAuto, &previewCheckStub{failSuite: true}},
		{"preview_check_human_approved.json", config.PreviewChecksHuman, &previewCheckStub{gates: make(chan string, 1)}},
	} {
		if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != rec.file {
			continue
		}
		queue := fmt.Sprintf("record-pc-%d", time.Now().UnixNano())
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(PreviewCheck)
		w.RegisterActivity(rec.stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "record-" + queue, TaskQueue: queue}, PreviewCheck, previewCheckInput(rec.mode))
		if err != nil {
			t.Fatal(err)
		}
		if rec.stub.gates != nil {
			d := HumanDecision{StepRunID: <-rec.stub.gates, Approved: true, By: "mihai"}
			if err := c.SignalWorkflow(t.Context(), run.GetID(), run.GetRunID(), HumanDecisionSignal, d); err != nil {
				t.Fatal(err)
			}
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		writeHistory(t, c, run, rec.file)
		w.Stop()
	}
}

// previewEnvStub answers for PreviewEnvironment's Activities in a recording
// (M20.1, D262).
type previewEnvStub struct {
	// noRoom makes the stage have no room; seedFails makes the seed suite fail.
	noRoom, seedFails bool
}

func (s *previewEnvStub) DeployPreviewEnvironment(context.Context, activities.PreviewEnvironmentInput) (activities.PreviewEnvironmentDeployed, error) {
	if s.noRoom {
		return activities.PreviewEnvironmentDeployed{NoRoom: "no room for a preview on preview: 2 of 2 slots are taken"}, nil
	}
	return activities.PreviewEnvironmentDeployed{
		Heads: []domain.PreviewHead{{Repo: "acme/web", Number: 7, SHA: "a1", Role: domain.PreviewRoleEntry, Branch: "feature/7"}},
		State: []byte(`{"commit":"c1"}`)}, nil
}

func (s *previewEnvStub) AwaitPreviewEnvironment(context.Context, activities.PreviewEnvironmentCall) (activities.StageStatus, error) {
	return activities.StageStatus{Ready: true}, nil
}

func (s *previewEnvStub) RunPreviewEnvironmentSuite(_ context.Context, req activities.PreviewSuiteRequest) (activities.Verification, error) {
	if req.Kind == activities.PreviewSuiteSeed && s.seedFails {
		return activities.Verification{Summary: "1 of 3 tests failed"}, nil
	}
	return activities.Verification{Passed: true, Summary: "12 tests passed"}, nil
}

func (s *previewEnvStub) FinishPreviewEnvironment(context.Context, activities.PreviewEnvironmentResult) error {
	return nil
}

func (s *previewEnvStub) RemovePreviewEnvironment(context.Context, activities.PreviewEnvironmentInput) error {
	return nil
}

// TestRecordPreviewEnvironmentHistories records PreviewEnvironment (D262): a
// deployment that seeds and verifies and is ready, one the stage has no room
// for, one whose seed fails, and a removal.
//
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordPreviewEnvironmentHistories
func TestRecordPreviewEnvironmentHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, rec := range []struct {
		file string
		op   string
		stub *previewEnvStub
	}{
		{"preview_environment_ready.json", activities.PreviewOpDeploy, &previewEnvStub{}},
		{"preview_environment_queued.json", activities.PreviewOpDeploy, &previewEnvStub{noRoom: true}},
		{"preview_environment_failed.json", activities.PreviewOpDeploy, &previewEnvStub{seedFails: true}},
		{"preview_environment_remove.json", activities.PreviewOpRemove, &previewEnvStub{}},
	} {
		if only := os.Getenv("FRANKIE_RECORD_ONLY"); only != "" && only != rec.file {
			continue
		}
		queue := fmt.Sprintf("record-pe-%d", time.Now().UnixNano())
		w := worker.New(c, queue, worker.Options{})
		w.RegisterWorkflow(PreviewEnvironment)
		w.RegisterActivity(rec.stub)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "record-" + queue, TaskQueue: queue}, PreviewEnvironment, previewEnvironmentInput(rec.op, true))
		if err != nil {
			t.Fatal(err)
		}
		if err := run.Get(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		writeHistory(t, c, run, rec.file)
		w.Stop()
	}
}

// recordedIssue is the issue a scenario runs: one repository's, but for the
// multi-repository recording.
func recordedIssue(file string) activities.IssueRunInput {
	if strings.HasPrefix(file, "interpret_multi_repo") || file == "interpret_side_writer_no_changes_multi_repo.json" {
		return multiInput()
	}
	if file == "interpret_joint_change_set.json" {
		in := testInput
		in.Joint = &activities.JointInput{StoryID: "0198f2a4-1111-7000-8000-0000000000aa", Members: []string{in.IssueID, "0198f2a4-1111-7000-8000-000000000002"}, Position: 1,
			Partners: []activities.JointPartner{{Key: "gc-2", Repo: "misarescu/gateway"}}}
		return in
	}
	if file == "interpret_sub_issue_repository.json" {
		in := testInput
		in.Repo, in.BaseBranch = mobileRepoName, "develop"
		return in
	}
	return testInput
}
