package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

var verifyInput = activities.VerifyRunInput{VerifyRunID: "vr-1", ProjectID: "p-1", Target: "staging", Trigger: domain.VerifyTriggerOnDemand}

var verifySessionFixture = activities.VerifySession{
	Issue: activities.IssueRunInput{IssueKey: "verify-abc1234", Title: "Verify staging", Repo: "acme/web", BaseBranch: "main"},
	Run: activities.StartRunResult{RunID: "run-v", StepRunID: "sr-verify", Branch: "agent/verify-abc1234/verify", VerifyRunID: "vr-1",
		Step: &activities.AgentStep{StepID: "verify", Role: "verifier", BudgetUSD: 3, Timeout: time.Hour, Contract: "verify-report", Verify: true}},
	SHA: "m1",
}

// verifyFixture runs VerifyRun against stubbed Activities and records which
// ran, in order.
type verifyFixture struct {
	env *testsuite.TestWorkflowEnvironment

	prepareErr, imageErr, launchErr, sessionErr, fileErr error
	session                                              activities.SessionResult
	outcome                                              activities.VerifyOutcome

	mu       sync.Mutex
	calls    []string
	prepared *activities.VerifyRunInput
	launched activities.StartRunResult
	filing   *activities.VerifyFilingRequest
	stepEnd  *activities.StepEnd
	finish   *activities.VerifyFinish
	deleted  string
}

func newVerifyFixture(t *testing.T) *verifyFixture { return newVerifyFixtureWith(t, 0) }

// newVerifyFixtureWith is newVerifyFixture with a session that takes
// sessionTime to run.
func newVerifyFixtureWith(t *testing.T, sessionTime time.Duration) *verifyFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &verifyFixture{env: s.NewTestWorkflowEnvironment(),
		session: activities.SessionResult{Status: "succeeded", Result: `{"journeys":[],"findings":[],"uncovered":[],"summary":"ok"}`},
		outcome: activities.VerifyOutcome{Status: domain.VerifyPassed, Summary: "ok"}}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	note := func(name string) { f.mu.Lock(); f.calls = append(f.calls, name); f.mu.Unlock() }
	f.env.OnActivity(a.PrepareVerifySession, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.VerifyRunInput) (activities.VerifySession, error) {
		note("prepare")
		f.mu.Lock()
		f.prepared = &in
		f.mu.Unlock()
		return verifySessionFixture, f.prepareErr
	})
	f.env.OnActivity(a.EnsureVerifierImage, mock.Anything, mock.Anything).Return(func(context.Context, activities.VerifySession) (string, error) {
		note("image")
		return "registry/verifiers/acme/web@sha256:abc", f.imageErr
	})
	f.env.OnActivity(a.LaunchAgentPod, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
		note("launch")
		f.mu.Lock()
		f.launched = run
		f.mu.Unlock()
		return activities.AgentPod{Name: "verify-pod", IP: "10.0.0.9"}, f.launchErr
	})
	f.env.OnActivity(a.RunAgentSession, mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(sessionTime).Return(func(context.Context, activities.IssueRunInput, activities.StartRunResult, activities.AgentPod) (activities.SessionResult, error) {
		note("session")
		return f.session, f.sessionErr
	})
	f.env.OnActivity(a.DeleteAgentPod, mock.Anything, mock.Anything).Return(func(_ context.Context, name string) error {
		note("delete-pod")
		f.mu.Lock()
		f.deleted = name
		f.mu.Unlock()
		return nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		note("finish-step")
		f.mu.Lock()
		f.stepEnd = &in
		f.mu.Unlock()
		return nil
	})
	f.env.OnActivity(a.FileVerifyFindings, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.VerifyFilingRequest) (activities.VerifyOutcome, error) {
		note("file")
		f.mu.Lock()
		f.filing = &req
		f.mu.Unlock()
		return f.outcome, f.fileErr
	})
	f.env.OnActivity(a.FinishVerifyRun, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.VerifyFinish) error {
		note("finish")
		f.mu.Lock()
		f.finish = &in
		f.mu.Unlock()
		return nil
	})
	return f
}

func (f *verifyFixture) run(t *testing.T) VerifyRunResult {
	t.Helper()
	f.env.ExecuteWorkflow(VerifyRun, verifyInput)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var out VerifyRunResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// M20, D249: a run prepares, makes its image, launches its pod, runs the
// session, deletes the pod, ends the step, files the findings and finishes with
// the outcome the filing decided; the session gets the image the run made.
func TestVerifyRunPasses(t *testing.T) {
	f := newVerifyFixture(t)
	out := f.run(t)
	want := []string{"prepare", "image", "launch", "session", "delete-pod", "finish-step", "file", "finish"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("activities = %v, want %v", f.calls, want)
	}
	if out.Status != domain.VerifyPassed || out.Summary != "ok" {
		t.Errorf("result = %+v", out)
	}
	if f.launched.ToolchainImage != "registry/verifiers/acme/web@sha256:abc" {
		t.Errorf("the pod ran %q, want the image the run made", f.launched.ToolchainImage)
	}
	if f.deleted != "verify-pod" {
		t.Errorf("deleted pod %q", f.deleted)
	}
	if f.stepEnd == nil || !f.stepEnd.Succeeded || f.stepEnd.Canceled || f.stepEnd.StepRunID != "sr-verify" {
		t.Errorf("step end = %+v", f.stepEnd)
	}
	if f.filing == nil || f.filing.VerifyRunID != "vr-1" || f.filing.Status != "succeeded" || f.filing.BudgetUSD != 3 || f.filing.Result == "" {
		t.Errorf("filing = %+v", f.filing)
	}
	if f.finish == nil || f.finish.Status != domain.VerifyPassed || f.finish.VerifyRunID != "vr-1" {
		t.Errorf("finish = %+v", f.finish)
	}
}

// What the filing decides is what the run records: a failed run keeps its
// report, and a session that spent its budget is told to the filing.
func TestVerifyRunRecordsTheFilingsOutcome_M20(t *testing.T) {
	f := newVerifyFixture(t)
	f.session = activities.SessionResult{Status: "failed", Reason: "model budget used up", BudgetUsed: true}
	f.outcome = activities.VerifyOutcome{Status: domain.VerifyInconclusive, Summary: "the budget was used up", Report: []byte(`{"summary":"x"}`)}
	out := f.run(t)
	if out.Status != domain.VerifyInconclusive {
		t.Errorf("result = %+v", out)
	}
	if f.filing == nil || !f.filing.BudgetUsed || f.filing.Status != "failed" || f.filing.Reason != "model budget used up" {
		t.Errorf("filing = %+v", f.filing)
	}
	if f.finish == nil || f.finish.Status != domain.VerifyInconclusive || string(f.finish.Report) != `{"summary":"x"}` {
		t.Errorf("finish = %+v", f.finish)
	}
	// The session did not succeed, so its step did not either.
	if f.stepEnd == nil || f.stepEnd.Succeeded {
		t.Errorf("step end = %+v", f.stepEnd)
	}
}

// frk-26, D286: a run given a release's issues passes the release and the
// issues to the session and to both the filing and the finish activities, so a
// failed change files a bug and every issue gets a proof.
func TestVerifyRunPassesReleaseChanges_FRK26(t *testing.T) {
	f := newVerifyFixture(t)
	in := verifyInput
	in.ReleaseID = "rel-1"
	in.Changes = []activities.VerifyChangeInput{{IssueID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Key: "gc-1", Title: "Search"}}
	f.env.ExecuteWorkflow(VerifyRun, in)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	if f.prepared == nil || f.prepared.ReleaseID != "rel-1" || len(f.prepared.Changes) != 1 {
		t.Errorf("prepare got %+v", f.prepared)
	}
	if f.filing == nil || f.filing.ReleaseID != "rel-1" || len(f.filing.Changes) != 1 || f.filing.Changes[0].Key != "gc-1" {
		t.Errorf("filing = %+v", f.filing)
	}
	if f.finish == nil || f.finish.ReleaseID != "rel-1" || len(f.finish.Changes) != 1 || f.finish.Changes[0].Key != "gc-1" {
		t.Errorf("finish = %+v", f.finish)
	}
}

// A failure of Frankie's own steps ends the run in error, never in failed, and
// the pod is deleted and the step ended whenever they got that far.
func TestVerifyRunInfrastructureFailures_M20(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*verifyFixture)
		calls []string
		want  string
	}{
		{"cannot be prepared", func(f *verifyFixture) { f.prepareErr = errors.New("target gone") },
			[]string{"prepare", "finish"}, "the run could not be prepared"},
		{"image fails", func(f *verifyFixture) { f.imageErr = errors.New("build failed") },
			[]string{"prepare", "image", "finish-step", "finish"}, "the agent step failed"},
		{"pod does not start", func(f *verifyFixture) { f.launchErr = errors.New("no capacity") },
			[]string{"prepare", "image", "launch", "finish-step", "finish"}, "the agent step failed"},
		{"session activity fails", func(f *verifyFixture) { f.sessionErr = errors.New("runner lost") },
			[]string{"prepare", "image", "launch", "session", "delete-pod", "finish-step", "finish"}, "the agent step failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVerifyFixture(t)
			tc.setup(f)
			out := f.run(t)
			if out.Status != domain.VerifyError || !strings.Contains(out.Summary, tc.want) {
				t.Errorf("result = %+v, want an error mentioning %q", out, tc.want)
			}
			if got := slices.Compact(slices.Clone(f.calls)); !slices.Equal(got, tc.calls) { // retries repeat a call
				t.Errorf("activities = %v, want %v", got, tc.calls)
			}
			if f.finish == nil || f.finish.Status != domain.VerifyError {
				t.Errorf("finish = %+v", f.finish)
			}
			if f.filing != nil {
				t.Errorf("findings were filed for a run that did not run: %+v", f.filing)
			}
		})
	}
}

// A filing that fails after its retries ends the run in error, with the
// reason; the run still finishes.
func TestVerifyRunFilingFails_M20(t *testing.T) {
	f := newVerifyFixture(t)
	f.fileErr = errors.New("tracker down")
	out := f.run(t)
	if out.Status != domain.VerifyError || !strings.Contains(out.Summary, "filing the findings failed") {
		t.Errorf("result = %+v", out)
	}
	if f.finish == nil || f.finish.Status != domain.VerifyError {
		t.Errorf("finish = %+v", f.finish)
	}
}

// A canceled run deletes its pod, ends its step as canceled and ends in error
// with the reason, even though its own context is canceled.
func TestVerifyRunCanceled_M20(t *testing.T) {
	f := newVerifyFixtureWith(t, 50*time.Minute) // the session outlasts the cancellation
	f.env.RegisterDelayedCallback(f.env.CancelWorkflow, 10*time.Minute)
	f.env.ExecuteWorkflow(VerifyRun, verifyInput)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	var out VerifyRunResult
	if err := f.env.GetWorkflowResult(&out); err != nil {
		t.Fatal(err)
	}
	if out.Status != domain.VerifyError || !strings.Contains(out.Summary, "canceled") {
		t.Errorf("result = %+v", out)
	}
	if f.deleted != "verify-pod" {
		t.Errorf("the pod of a canceled run was not deleted: %q", f.deleted)
	}
	if f.stepEnd == nil || f.stepEnd.Succeeded || !f.stepEnd.Canceled {
		t.Errorf("step end = %+v", f.stepEnd)
	}
	if f.finish == nil || f.finish.Status != domain.VerifyError {
		t.Errorf("finish = %+v", f.finish)
	}
}

// M20, D249: the recorded histories keep replaying.
func TestVerifyRunReplaysRecordedHistories(t *testing.T) {
	for _, file := range []string{"verify_run_passed.json", "verify_run_failed_filed.json", "verify_run_error.json"} {
		t.Run(file, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(VerifyRun)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+file); err != nil {
				t.Fatalf("replay: %v", err)
			}
		})
	}
}
