package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// flagRolloutInput is a rollout of new-ui through four steps, one of which
// needs no person.
func flagRolloutInput() FlagRolloutInput {
	return FlagRolloutInput{FlagID: "0198f2a4-9999-7000-8000-000000000002", Project: "gc", Key: "new-ui", Repo: "misarescu/Goodreads-Clone",
		Stage: activities.ReleaseStage{Name: "rollout", Driver: "flagd", Rollback: true, Progressive: true, Steps: []config.RolloutStep{
			{Name: "internal"}, {Name: "test-pool", Gate: "none"}, {Name: "percentage", Percentage: 25}, {Name: "full"}}}}
}

// flagFixture records what FlagRollout asked its Activities to do (D161).
type flagFixture struct {
	env *testsuite.TestWorkflowEnvironment

	mu    sync.Mutex
	calls []string // "<activity> <step>"
	ended []activities.EndFlagRolloutRequest
	// closed are the human gates' outcomes.
	closed []activities.HumanGateClose
	// states are the driver states AwaitFlag, RecordFlagStep and RollbackFlag got.
	states []string

	// served decides whether the stage serves a step; default: it does.
	served func(s activities.FlagStep) activities.StageStatus
	// promote and rollback decide how those end; default: they succeed.
	promote  func(s activities.FlagStep) error
	rollback func(s activities.FlagStep) error

	// advise turns the release agent on (D212): each step with a gate then
	// gets an advice session, which runs sessionDelay (the test clock) and
	// ends as session says; default: it succeeds. planErr makes planning fail.
	advise       bool
	sessionDelay time.Duration
	session      func(req activities.ReleaseAgentRequest) (activities.SessionResult, error)
	planErr      error
	requests     []activities.ReleaseAgentRequest
}

func (f *flagFixture) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func newFlagFixture(t *testing.T, opts ...func(*flagFixture)) *flagFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &flagFixture{env: s.NewTestWorkflowEnvironment()}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.StartFlagRolloutRun, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.FlagRolloutInput) (activities.FlagRolloutStarted, error) {
		f.log(fmt.Sprintf("start-run from %d", in.From))
		return activities.FlagRolloutStarted{RunID: "run-1"}, nil
	})
	f.env.OnActivity(a.OpenFlagStep, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) (string, error) {
		f.log("open " + s.StepID())
		if s.RunID != "run-1" || s.FlagID != flagRolloutInput().FlagID || s.Repo != "misarescu/Goodreads-Clone" || s.ExpiresAt.IsZero() {
			return "", temporal.NewNonRetryableApplicationError(fmt.Sprintf("bad step %+v", s), "test", nil)
		}
		return "gate-" + s.StepID(), nil
	})
	f.env.OnActivity(a.PromoteFlag, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) (json.RawMessage, error) {
		f.log("promote " + s.StepID())
		if s.StepRunID != "gate-"+s.StepID() {
			return nil, temporal.NewNonRetryableApplicationError("no step run", "test", nil)
		}
		if f.promote != nil {
			if err := f.promote(s); err != nil {
				return nil, err
			}
		}
		return json.RawMessage(`{"after":"` + s.StepID() + `"}`), nil
	})
	f.env.OnActivity(a.AwaitFlag, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) (activities.StageStatus, error) {
		f.log("await " + s.StepID())
		f.mu.Lock()
		f.states = append(f.states, string(s.DriverState))
		f.mu.Unlock()
		if f.served != nil {
			return f.served(s), nil
		}
		return activities.StageStatus{Ready: true}, nil
	})
	f.env.OnActivity(a.RollbackFlag, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) error {
		f.log("rollback " + s.StepID())
		f.mu.Lock()
		f.states = append(f.states, string(s.DriverState))
		f.mu.Unlock()
		if f.rollback != nil {
			return f.rollback(s)
		}
		return nil
	})
	f.env.OnActivity(a.RecordFlagStep, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) error {
		f.log("record " + s.StepID())
		return nil
	})
	f.env.OnActivity(a.PlanRolloutAdvice, mock.Anything, mock.Anything).Return(func(_ context.Context, s activities.FlagStep) (activities.RolloutAdvicePlan, error) {
		if f.planErr != nil {
			return activities.RolloutAdvicePlan{}, f.planErr
		}
		if !f.advise {
			return activities.RolloutAdvicePlan{}, nil
		}
		return activities.RolloutAdvicePlan{Advise: true, Request: activities.ReleaseAgentRequest{ReleaseID: "rel-1", Repo: s.Repo, SHA: "ccccccc", BaseBranch: "main",
			Step: activities.ReleaseStepAdvice, Advice: &activities.RolloutAdviceTarget{Flag: "new-ui", Stage: s.Stage.Name, Step: s.Step()}}}, nil
	})
	f.env.OnActivity(a.PrepareReleaseSession, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseAgentRequest) (activities.ReleaseSession, error) {
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		id := activities.AdviceStepID(*req.Advice)
		f.log("advice session " + req.Advice.Step.ID())
		return activities.ReleaseSession{Issue: activities.IssueRunInput{IssueKey: "release-x", Repo: req.Repo},
			Run: activities.StartRunResult{RunID: "run-rel-1", StepRunID: "sr-" + id, ReleaseID: req.ReleaseID,
				Step: &activities.AgentStep{StepID: id, Timeout: 20 * time.Minute, Contract: "rollout-advice"}}}, nil
	})
	f.env.OnActivity(a.EnsureStepImage, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("toolchain@sha256:1", nil)
	f.env.OnActivity(a.LaunchAgentPod, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
		return activities.AgentPod{Name: "pod-" + run.StepRunID, IP: "10.0.0.1"}, nil
	})
	f.env.OnActivity(a.RunAgentSession, mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(f.sessionDelay).Return(
		func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
			if f.session != nil {
				f.mu.Lock()
				req := f.requests[len(f.requests)-1]
				f.mu.Unlock()
				return f.session(req)
			}
			return activities.SessionResult{Status: "succeeded", Result: "proposed advance"}, nil
		})
	f.env.OnActivity(a.DeleteAgentPod, mock.Anything, mock.Anything).Return(func(_ context.Context, pod string) error {
		f.log("delete " + pod)
		return nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		how := "failed"
		switch {
		case in.Succeeded:
			how = "succeeded"
		case in.Canceled:
			how = "canceled"
		}
		f.log("finish " + in.StepRunID + " " + how)
		return nil
	})
	f.env.OnActivity(a.CloseHumanGate, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.HumanGateClose) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.closed = append(f.closed, in)
		f.calls = append(f.calls, "close "+in.StepRunID+" "+string(in.Status))
		return nil
	})
	f.env.OnActivity(a.EndFlagRollout, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.EndFlagRolloutRequest) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ended = append(f.ended, req)
		return nil
	})
	return f
}

// decide signals a person's decision on the gate of a step at a time on the test clock.
func (f *flagFixture) decide(at time.Duration, step string, approved bool, comment string) {
	d := HumanDecision{StepRunID: "gate-" + step, Approved: approved, By: "mihai", Comment: comment}
	f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(HumanDecisionSignal, d) }, at)
}

func (f *flagFixture) run(t *testing.T, in FlagRolloutInput) {
	t.Helper()
	f.env.ExecuteWorkflow(FlagRollout, in)
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: completed %v, %v", f.env.IsWorkflowCompleted(), f.env.GetWorkflowError())
	}
}

// M13, D161: each step that asks for a person waits for the decision, then the
// flag is promoted, the stage waited for and the step recorded; a step that
// asks for none goes straight to the promotion.
func TestFlagRolloutCompletes(t *testing.T) {
	f := newFlagFixture(t)
	f.decide(time.Hour, "internal", true, "")
	f.decide(2*time.Hour, "percentage-25", true, "")
	f.decide(3*time.Hour, "full", true, "all clear")
	f.run(t, flagRolloutInput())

	want := []string{"start-run from 0",
		"open internal", "close gate-internal approved", "promote internal", "await internal", "record internal",
		"open test-pool", "promote test-pool", "await test-pool", "record test-pool",
		"open percentage-25", "close gate-percentage-25 approved", "promote percentage-25", "await percentage-25", "record percentage-25",
		"open full", "close gate-full approved", "promote full", "await full", "record full"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	if len(f.ended) != 1 || f.ended[0] != (activities.EndFlagRolloutRequest{FlagID: flagRolloutInput().FlagID, RunID: "run-1", Status: domain.ExecSucceeded}) {
		t.Errorf("ended = %+v, want a succeeded rollout that holds nothing", f.ended)
	}
	if len(f.closed) != 3 || f.closed[2].By != "mihai" || f.closed[2].Comment != "all clear" {
		t.Errorf("closed = %+v", f.closed)
	}
	// What the driver returned from the promotion goes to the wait.
	if f.states[0] != `{"after":"internal"}` || f.states[1] != `{"after":"test-pool"}` {
		t.Errorf("states = %v", f.states)
	}
}

// A decision for another step's gate does not decide this one.
func TestFlagRolloutIgnoresAnotherGatesDecision(t *testing.T) {
	f := newFlagFixture(t)
	f.decide(time.Hour, "full", true, "") // not open yet
	f.decide(2*time.Hour, "internal", false, "wait for the launch")
	f.run(t, flagRolloutInput())
	if len(f.closed) != 1 || f.closed[0].Status != domain.ApprovalRejected {
		t.Errorf("closed = %+v, want the first gate rejected by its own decision", f.closed)
	}
}

// A rejection holds the flag where it is, with who said no and why, and ends
// the rollout without promoting anything.
func TestFlagRolloutRejected(t *testing.T) {
	f := newFlagFixture(t)
	f.decide(time.Hour, "internal", true, "")
	f.decide(2*time.Hour, "percentage-25", false, "not before the launch")
	f.run(t, flagRolloutInput())

	want := []string{"start-run from 0",
		"open internal", "close gate-internal approved", "promote internal", "await internal", "record internal",
		"open test-pool", "promote test-pool", "await test-pool", "record test-pool",
		"open percentage-25", "close gate-percentage-25 rejected"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecFailed || f.ended[0].StepRunID != "gate-percentage-25" ||
		f.ended[0].HeldReason != "step percentage-25: rejected by mihai: not before the launch" {
		t.Errorf("ended = %+v", f.ended)
	}
}

// No decision within the gate's time holds the flag too.
func TestFlagRolloutTimesOut(t *testing.T) {
	f := newFlagFixture(t)
	f.run(t, flagRolloutInput())
	if len(f.calls) != 3 || f.calls[2] != "close gate-internal timed_out" {
		t.Errorf("calls = %v", f.calls)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecFailed || f.ended[0].HeldReason != "step internal: no human decision within 72h0m0s" {
		t.Errorf("ended = %+v", f.ended)
	}
}

// A resumed rollout starts at its step and runs only the steps after it.
func TestFlagRolloutResumes(t *testing.T) {
	f := newFlagFixture(t)
	f.decide(time.Hour, "percentage-25", true, "")
	f.decide(2*time.Hour, "full", true, "")
	in := flagRolloutInput()
	in.From, in.By = 2, "mihai"
	f.run(t, in)
	if f.calls[0] != "start-run from 2" || slices.Contains(f.calls, "open internal") || slices.Contains(f.calls, "open test-pool") || f.calls[len(f.calls)-1] != "record full" {
		t.Errorf("calls = %v", f.calls)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecSucceeded {
		t.Errorf("ended = %+v", f.ended)
	}

	// Nothing left to do is a rollout that succeeds.
	f = newFlagFixture(t)
	in.From = 4
	f.run(t, in)
	if len(f.calls) != 1 || len(f.ended) != 1 || f.ended[0].Status != domain.ExecSucceeded {
		t.Errorf("a rollout past its last step: calls %v, ended %+v", f.calls, f.ended)
	}
}

// A promotion the stage does not serve is rolled back and holds the flag at
// the step before, with the reason; a stage that cannot roll back is held as it is.
func TestFlagRolloutNotServedIsRolledBack(t *testing.T) {
	notServed := func(opt func(*flagFixture)) *flagFixture {
		return newFlagFixture(t, opt, func(f *flagFixture) {
			f.served = func(s activities.FlagStep) activities.StageStatus {
				if s.StepID() == "test-pool" {
					return activities.StageStatus{Reason: `rollout did not run ccccccc within 15m0s: flag new-ui is served at ""`}
				}
				return activities.StageStatus{Ready: true}
			}
		})
	}
	f := notServed(func(*flagFixture) {})
	f.decide(time.Hour, "internal", true, "")
	f.run(t, flagRolloutInput())
	want := []string{"start-run from 0",
		"open internal", "close gate-internal approved", "promote internal", "await internal", "record internal",
		"open test-pool", "promote test-pool", "await test-pool", "rollback test-pool"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecFailed || f.ended[0].StepRunID != "gate-test-pool" ||
		f.ended[0].HeldReason != `step test-pool: rollout did not run ccccccc within 15m0s: flag new-ui is served at ""; the flag was rolled back` {
		t.Errorf("ended = %+v", f.ended)
	}
	if f.states[len(f.states)-1] != `{"after":"test-pool"}` {
		t.Errorf("the rollback got state %s, want what the promotion returned", f.states[len(f.states)-1])
	}

	f = notServed(func(f *flagFixture) {
		f.rollback = func(activities.FlagStep) error {
			return temporal.NewNonRetryableApplicationError("a flag moved on", "driver", nil)
		}
	})
	f.decide(time.Hour, "internal", true, "")
	f.run(t, flagRolloutInput())
	if len(f.ended) != 1 || !strings.Contains(f.ended[0].HeldReason, "; rolling the flag back failed: ") {
		t.Errorf("ended = %+v, want the failed rollback in the reason", f.ended)
	}

	in := flagRolloutInput()
	in.Stage.Rollback = false
	f = notServed(func(*flagFixture) {})
	f.decide(time.Hour, "internal", true, "")
	f.run(t, in)
	if slices.Contains(f.calls, "rollback test-pool") || len(f.ended) != 1 || strings.Contains(f.ended[0].HeldReason, "rolled back") {
		t.Errorf("calls = %v, ended = %+v; want no rollback", f.calls, f.ended)
	}
}

// A promotion that fails holds the flag with why; nothing is waited for.
func TestFlagRolloutPromotionFails(t *testing.T) {
	f := newFlagFixture(t, func(f *flagFixture) {
		f.promote = func(activities.FlagStep) error {
			return temporal.NewNonRetryableApplicationError("flagd: no flag new-ui to promote", "driver", nil)
		}
	})
	f.decide(time.Hour, "internal", true, "")
	f.run(t, flagRolloutInput())
	if slices.Contains(f.calls, "await internal") || len(f.ended) != 1 || f.ended[0].Status != domain.ExecFailed ||
		!strings.HasPrefix(f.ended[0].HeldReason, "step internal: promoting the flag failed: ") {
		t.Errorf("calls = %v, ended = %+v", f.calls, f.ended)
	}
}

// A canceled rollout closes its open gate as rejected, so it does not stay in
// the inbox, and holds the flag until a person resumes it.
func TestFlagRolloutCanceledWhileWaiting(t *testing.T) {
	f := newFlagFixture(t)
	f.env.RegisterDelayedCallback(func() { f.env.CancelWorkflow() }, time.Hour)
	f.env.ExecuteWorkflow(FlagRollout, flagRolloutInput())
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("the workflow did not complete")
	}
	if len(f.closed) != 1 || f.closed[0].Status != domain.ApprovalRejected || f.closed[0].By != "frankie" || f.closed[0].Comment != "the rollout was canceled" {
		t.Errorf("closed = %+v", f.closed)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecCanceled || !strings.HasPrefix(f.ended[0].HeldReason, "step internal: canceled while waiting") {
		t.Errorf("ended = %+v", f.ended)
	}
}

// agentCalls are the calls that are the release agent's: its session, pod and
// step.
func (f *flagFixture) agentCalls() []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "advice ") || strings.HasPrefix(c, "delete ") || strings.HasPrefix(c, "finish ") {
			out = append(out, c)
		}
	}
	return out
}

// decideAll approves the three gates of flagRolloutInput.
func (f *flagFixture) decideAll() {
	f.decide(time.Hour, "internal", true, "")
	f.decide(2*time.Hour, "percentage-25", true, "")
	f.decide(3*time.Hour, "full", true, "")
}

// M17, D212: with the release agent on, each step that asks for a person gets
// an advice session as its gate opens; one that ends before the decision is
// finished, its pod deleted, and the rollout waits for the person as before.
func TestFlagRolloutAdviceBeforeTheDecision(t *testing.T) {
	f := newFlagFixture(t, func(f *flagFixture) { f.advise, f.sessionDelay = true, 10*time.Minute })
	f.decideAll()
	f.run(t, flagRolloutInput())

	want := []string{"start-run from 0",
		"open internal", "advice session internal", "delete pod-sr-advice-new-ui-internal", "finish sr-advice-new-ui-internal succeeded",
		"close gate-internal approved", "promote internal", "await internal", "record internal",
		"open test-pool", "promote test-pool", "await test-pool", "record test-pool",
		"open percentage-25", "advice session percentage-25", "delete pod-sr-advice-new-ui-percentage-25", "finish sr-advice-new-ui-percentage-25 succeeded",
		"close gate-percentage-25 approved", "promote percentage-25", "await percentage-25", "record percentage-25",
		"open full", "advice session full", "delete pod-sr-advice-new-ui-full", "finish sr-advice-new-ui-full succeeded",
		"close gate-full approved", "promote full", "await full", "record full"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	// The session is told which flag and step, in the release's repository.
	if r := f.requests[0]; r.Step != activities.ReleaseStepAdvice || r.Advice == nil || r.Advice.Flag != "new-ui" || r.Advice.Stage != "rollout" || r.Advice.Step.ID() != "internal" || r.Repo != "misarescu/Goodreads-Clone" {
		t.Errorf("request = %+v", r)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecSucceeded {
		t.Errorf("ended = %+v", f.ended)
	}
}

// A person who decides first does not wait for the agent: its session is
// canceled, its pod deleted and its step ended as canceled before the rollout
// goes on.
func TestFlagRolloutDecisionBeforeTheAdvice(t *testing.T) {
	f := newFlagFixture(t, func(f *flagFixture) { f.advise, f.sessionDelay = true, 2*time.Hour })
	f.decide(time.Hour, "internal", true, "")
	f.decide(2*time.Hour, "percentage-25", false, "no")
	f.run(t, flagRolloutInput())

	want := []string{"start-run from 0",
		"open internal", "advice session internal",
		"close gate-internal approved",
		"delete pod-sr-advice-new-ui-internal", "finish sr-advice-new-ui-internal canceled",
		"promote internal", "await internal", "record internal",
		"open test-pool", "promote test-pool", "await test-pool", "record test-pool",
		"open percentage-25", "advice session percentage-25",
		"close gate-percentage-25 rejected",
		"delete pod-sr-advice-new-ui-percentage-25", "finish sr-advice-new-ui-percentage-25 canceled"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecFailed || f.ended[0].HeldReason != "step percentage-25: rejected by mihai: no" {
		t.Errorf("ended = %+v", f.ended)
	}
}

// A canceled rollout cancels the session it waits beside and cleans up after it.
func TestFlagRolloutCanceledDuringTheAdvice(t *testing.T) {
	f := newFlagFixture(t, func(f *flagFixture) { f.advise, f.sessionDelay = true, 2*time.Hour })
	f.env.RegisterDelayedCallback(func() { f.env.CancelWorkflow() }, time.Hour)
	f.env.ExecuteWorkflow(FlagRollout, flagRolloutInput())
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("the workflow did not complete")
	}
	want := []string{"advice session internal", "delete pod-sr-advice-new-ui-internal", "finish sr-advice-new-ui-internal canceled"}
	if got := f.agentCalls(); !slices.Equal(got, want) {
		t.Errorf("agent calls = %v, want %v", got, want)
	}
	if len(f.ended) != 1 || f.ended[0].Status != domain.ExecCanceled {
		t.Errorf("ended = %+v", f.ended)
	}
}

// An advice session that fails, runs out of budget or cannot be planned never
// fails the rollout: the person decides without advice.
func TestFlagRolloutAdviceFailureIsIgnored(t *testing.T) {
	for name, opt := range map[string]func(*flagFixture){
		"session failed": func(f *flagFixture) {
			f.session = func(activities.ReleaseAgentRequest) (activities.SessionResult, error) {
				return activities.SessionResult{Status: "failed", Reason: "the release's model budget of $1.00 is used up ($1.00 spent)"}, nil
			}
		},
		"activity error": func(f *flagFixture) {
			f.session = func(activities.ReleaseAgentRequest) (activities.SessionResult, error) {
				return activities.SessionResult{}, temporal.NewNonRetryableApplicationError("the pod was lost", "test", nil)
			}
		},
		"plan error": func(f *flagFixture) {
			f.planErr = temporal.NewNonRetryableApplicationError("no such release", "test", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagFixture(t, func(f *flagFixture) { f.advise, f.sessionDelay = true, time.Minute }, opt)
			f.decideAll()
			f.run(t, flagRolloutInput())
			if len(f.ended) != 1 || f.ended[0].Status != domain.ExecSucceeded || f.ended[0].HeldReason != "" || !slices.Contains(f.calls, "record full") {
				t.Errorf("ended = %+v, calls = %v; want the rollout to go on", f.ended, f.calls)
			}
			if name != "plan error" && !slices.Contains(f.calls, "finish sr-advice-new-ui-internal failed") {
				t.Errorf("calls = %v, want the session's step recorded as failed", f.calls)
			}
		})
	}
}

// Without the release agent (the plan says no), and in a history that began
// before D212, there is no session; a step that asks for no person has none
// either.
func TestFlagRolloutWithoutAdvice(t *testing.T) {
	f := newFlagFixture(t)
	f.decideAll()
	f.run(t, flagRolloutInput())
	if len(f.agentCalls()) != 0 || len(f.requests) != 0 {
		t.Errorf("agent calls = %v, requests = %+v; want none", f.agentCalls(), f.requests)
	}

	g := newFlagFixture(t, func(f *flagFixture) { f.advise = true })
	g.env.OnGetVersion("rollout-advice", workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	g.decideAll()
	g.run(t, flagRolloutInput())
	if len(g.agentCalls()) != 0 || len(g.requests) != 0 {
		t.Errorf("an old history ran the agent: %v", g.agentCalls())
	}

	h := newFlagFixture(t, func(f *flagFixture) { f.advise = true })
	h.decideAll()
	h.run(t, flagRolloutInput())
	for _, r := range h.requests {
		if r.Advice.Step.ID() == "test-pool" {
			t.Errorf("the step without a gate was advised: %+v", r)
		}
	}
	if len(h.requests) != 3 {
		t.Errorf("requests = %d, want one for each of the three gates", len(h.requests))
	}
}

// Recorded histories (record_test.go) keep replaying as the workflow changes.
func TestFlagRolloutReplaysRecordedHistories(t *testing.T) {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(FlagRollout)
	for _, f := range []string{"flag_rollout_completed.json", "flag_rollout_rejected.json", "flag_rollout_rolled_back.json", "flag_rollout_advice.json", "flag_rollout_advice_canceled.json"} {
		if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}
