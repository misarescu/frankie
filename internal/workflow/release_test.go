package workflow

import (
	"context"
	"errors"
	"fmt"
	"path"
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

// releaseFixture records what the release workflow asked its Activities to do.
type releaseFixture struct {
	env      *testsuite.TestWorkflowEnvironment
	calls    []string // "<activity> <stage or sha>"
	finished []activities.FinishReleaseRequest
	ended    []activities.EndDeploymentRequest
	reported []activities.ReleaseFailureReport

	plan    func(sha string) activities.ReleasePlan
	publish func(req activities.StageRequest) error
	await   func(req activities.StageRequest) activities.StageStatus
	// rollouts records StartFlagRollouts (D161); startRollouts decides how it ends.
	rollouts      []activities.StartFlagRolloutsRequest
	startRollouts func(req activities.StartFlagRolloutsRequest) error
	// prepared records the requests PrepareRelease got (D180).
	prepared []activities.PrepareReleaseRequest
	// published records the requests PublishStage got.
	published []activities.StageRequest
	verify    func(req activities.StageRequest) activities.Verification
	rollback  func(req activities.StageRequest) error
	// awaitDelay makes waiting for a stage take this long (test clock).
	awaitDelay time.Duration

	// The release agent (D129): agentLog records its Activities and the
	// release's end in order (mu guards it, as the notes session runs next
	// to the stages); agent decides each session's end, sessionDelay how
	// long it takes; sessions and notes record the requests.
	mu           sync.Mutex
	agentLog     []string
	agent        func(req activities.ReleaseAgentRequest) activities.SessionResult
	sessionDelay time.Duration
	sessions     []activities.ReleaseAgentRequest
	notes        []activities.ReleaseNotesRequest

	// verifyRuns records the afterRelease Verify starts (M20, D250); verifyRunsErr
	// makes them fail.
	verifyRuns    []activities.StartVerifyRunsRequest
	verifyRunsErr error

	// Human gates before stages (D139): gates opened, and how they closed.
	gates  []activities.ReleaseGateRequest
	closed []activities.HumanGateClose
}

func (f *releaseFixture) logAgent(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentLog = append(f.agentLog, s)
}

var (
	stagingStage = activities.ReleaseStage{Name: "staging", Driver: "flux", Verify: "e2e-suite", URL: "https://stg", Rollback: true}
	prodStage    = activities.ReleaseStage{Name: "production", Driver: "flux", Rollback: true}
)

func newReleaseFixture(t *testing.T, opts ...func(*releaseFixture)) *releaseFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &releaseFixture{env: s.NewTestWorkflowEnvironment()}
	f.plan = func(sha string) activities.ReleasePlan {
		return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stagingStage, prodStage}, Status: domain.ReleaseInProgress}
	}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.PrepareRelease, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PrepareReleaseRequest) (activities.ReleasePlan, error) {
		f.calls = append(f.calls, "prepare "+req.SHA)
		f.prepared = append(f.prepared, req)
		return f.plan(req.SHA), nil
	})
	f.env.OnActivity(a.StartDeployment, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StageRequest) (string, error) {
		f.calls = append(f.calls, "start "+req.Stage.Name)
		return "dep-" + req.Stage.Name, nil
	})
	f.env.OnActivity(a.PublishStage, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StageRequest) error {
		f.calls = append(f.calls, "publish "+req.Stage.Name)
		f.published = append(f.published, req)
		if req.DeploymentID != "dep-"+req.Stage.Name {
			return temporal.NewNonRetryableApplicationError("no deployment id", "test", nil)
		}
		if f.publish != nil {
			return f.publish(req)
		}
		return nil
	})
	f.env.OnActivity(a.AwaitStage, mock.Anything, mock.Anything).After(f.awaitDelay).Return(func(_ context.Context, req activities.StageRequest) (activities.StageStatus, error) {
		f.calls = append(f.calls, "await "+req.Stage.Name)
		if f.await != nil {
			return f.await(req), nil
		}
		return activities.StageStatus{Ready: true}, nil
	})
	f.env.OnActivity(a.StartFlagRollouts, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StartFlagRolloutsRequest) ([]string, error) {
		f.calls = append(f.calls, "rollouts "+req.Stage.Name)
		f.rollouts = append(f.rollouts, req)
		if f.startRollouts != nil {
			return nil, f.startRollouts(req)
		}
		return req.Flags, nil
	})
	f.env.OnActivity(a.VerifyStage, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StageRequest) (activities.Verification, error) {
		f.calls = append(f.calls, "verify "+req.Stage.Name)
		if f.verify != nil {
			return f.verify(req), nil
		}
		return activities.Verification{Passed: true}, nil
	})
	f.env.OnActivity(a.StartVerifyRuns, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StartVerifyRunsRequest) error {
		f.calls = append(f.calls, "verify-runs "+req.Stage)
		f.verifyRuns = append(f.verifyRuns, req)
		return f.verifyRunsErr
	})
	f.env.OnActivity(a.EndDeployment, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.EndDeploymentRequest) error {
		f.ended = append(f.ended, req)
		return nil
	})
	f.env.OnActivity(a.RollbackStage, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StageRequest) error {
		f.calls = append(f.calls, "rollback "+req.Stage.Name)
		if f.rollback != nil {
			return f.rollback(req)
		}
		return nil
	})
	f.env.OnActivity(a.FinishRelease, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.FinishReleaseRequest) error {
		f.finished = append(f.finished, req)
		f.logAgent("finish " + string(req.Status))
		return nil
	})
	f.env.OnActivity(a.PrepareReleaseSession, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseAgentRequest) (activities.ReleaseSession, error) {
		f.mu.Lock()
		f.sessions = append(f.sessions, req)
		f.mu.Unlock()
		f.logAgent("session " + req.Step)
		id := "sr-" + req.Step
		if req.Repo != "" && req.Repo != "misarescu/Goodreads-Clone" {
			id += "-" + path.Base(req.Repo)
		}
		return activities.ReleaseSession{Issue: activities.IssueRunInput{IssueKey: "release-x", Repo: "misarescu/Goodreads-Clone"},
			Run: activities.StartRunResult{RunID: "run-" + req.ReleaseID, StepRunID: id, ReleaseID: req.ReleaseID,
				Step: &activities.AgentStep{StepID: req.Step, Timeout: 20 * time.Minute}}}, nil
	})
	f.env.OnActivity(a.EnsureStepImage, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return("toolchain@sha256:1", nil)
	f.env.OnActivity(a.LaunchAgentPod, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult) (activities.AgentPod, error) {
		return activities.AgentPod{Name: "pod-" + run.StepRunID, IP: "10.0.0.1"}, nil
	})
	f.env.OnActivity(a.RunAgentSession, mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(f.sessionDelay).Return(
		func(_ context.Context, _ activities.IssueRunInput, run activities.StartRunResult, _ activities.AgentPod) (activities.SessionResult, error) {
			f.mu.Lock()
			req := f.sessions[len(f.sessions)-1]
			for _, s := range f.sessions {
				if s.Step == run.Step.StepID {
					req = s
				}
			}
			f.mu.Unlock()
			if f.agent != nil {
				return f.agent(req), nil
			}
			return activities.SessionResult{Status: "succeeded", Result: `{"bump":"minor","reason":"r","notes":"- gc-1"}`}, nil
		})
	f.env.OnActivity(a.DeleteAgentPod, mock.Anything, mock.Anything).Return(nil)
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		f.logAgent(fmt.Sprintf("end %s %v", in.StepRunID, in.Succeeded))
		return nil
	})
	f.env.OnActivity(a.RecordReleaseNotes, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseNotesRequest) (domain.NotesSource, error) {
		f.mu.Lock()
		f.notes = append(f.notes, req)
		f.mu.Unlock()
		f.logAgent("notes")
		return domain.NotesByAgent, nil
	})
	f.env.OnActivity(a.PublishRepoVersion, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PublishRepoVersionRequest) (activities.PublishedVersion, error) {
		f.logAgent("publish " + req.ReleaseID + " " + req.Repo)
		return activities.PublishedVersion{Version: "v0.1.0"}, nil
	})
	f.env.OnActivity(a.PublishVersion, mock.Anything, mock.Anything).Return(func(_ context.Context, id string) (activities.PublishedVersion, error) {
		f.logAgent("publish " + id)
		return activities.PublishedVersion{Version: "v0.1.0"}, nil
	})
	f.env.OnActivity(a.FinishReleaseRun, mock.Anything, mock.Anything).Return(func(_ context.Context, id string) error {
		f.logAgent("finish-run " + id)
		return nil
	})
	f.env.OnActivity(a.OpenReleaseGate, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseGateRequest) (string, error) {
		f.gates = append(f.gates, req)
		f.calls = append(f.calls, "gate "+req.Stage)
		return "gate-" + req.Stage, nil
	})
	f.env.OnActivity(a.CloseHumanGate, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.HumanGateClose) error {
		f.closed = append(f.closed, in)
		f.calls = append(f.calls, "close "+string(in.Status))
		return nil
	})
	f.env.OnActivity(a.ReportReleaseFailure, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ReleaseFailureReport) (string, error) {
		f.reported = append(f.reported, req)
		return "https://github.com/misarescu/Goodreads-Clone/issues/131", nil
	})
	return f
}

func (f *releaseFixture) run(t *testing.T, shas ...string) {
	t.Helper()
	in := ReleaseInput{Repo: "misarescu/Goodreads-Clone", Pending: &ReleaseRequest{SHA: shas[0]}}
	for i, sha := range shas[1:] {
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(ReleaseRequestSignal, ReleaseRequest{SHA: sha}) }, time.Duration(i+1)*time.Second)
	}
	f.env.ExecuteWorkflow(Release, in)
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: completed %v, %v", f.env.IsWorkflowCompleted(), f.env.GetWorkflowError())
	}
}

// M7, D114: a release that passes every stage succeeds.
func TestReleaseSucceeds(t *testing.T) {
	f := newReleaseFixture(t)
	f.run(t, shaA)
	want := []string{"prepare " + shaA,
		"start staging", "publish staging", "await staging", "verify staging",
		"start production", "publish production", "await production", "verify production"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if len(f.ended) != 2 || !f.ended[0].Succeeded || !f.ended[1].Succeeded {
		t.Errorf("deployments ended %+v, want both succeeded", f.ended)
	}
	if len(f.finished) != 1 || f.finished[0] != (activities.FinishReleaseRequest{ReleaseID: "rel-" + shaA, Status: domain.ReleaseSucceeded}) {
		t.Errorf("finished = %+v", f.finished)
	}
}

// M15, D180: a release request names the commit of every repository of the
// project; the workflow carries them to the release it prepares.
func TestReleaseCarriesTheRequestsCommits(t *testing.T) {
	f := newReleaseFixture(t)
	commits := []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: shaA}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: shaB}}
	f.env.ExecuteWorkflow(Release, ReleaseInput{Repo: "misarescu/Goodreads-Clone", Pending: &ReleaseRequest{SHA: shaA, Commits: commits}})
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: %v", f.env.GetWorkflowError())
	}
	if len(f.prepared) != 1 || f.prepared[0].Repo != "misarescu/Goodreads-Clone" || f.prepared[0].SHA != shaA || !slices.Equal(f.prepared[0].Commits, commits) {
		t.Errorf("prepared = %+v, want a release of the primary's commit with both commits", f.prepared)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
	// A release of one repository asks with none, as before D180.
	g := newReleaseFixture(t)
	g.run(t, shaA)
	if len(g.prepared) != 1 || len(g.prepared[0].Commits) != 0 {
		t.Errorf("single-repo prepared = %+v, want no commits", g.prepared)
	}
}

// M15, D180: a change of only a member releases the primary's current head
// again, with the member's new commit: the same primary commit, two releases.
func TestReleaseOfAMemberOnlyChangeIsAnotherRelease(t *testing.T) {
	f := newReleaseFixture(t, func(f *releaseFixture) { f.awaitDelay = time.Minute })
	first := []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: shaA}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: shaA}}
	second := []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: shaA}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: shaB}}
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(ReleaseRequestSignal, ReleaseRequest{SHA: shaA, Commits: second})
	}, time.Second)
	f.env.ExecuteWorkflow(Release, ReleaseInput{Repo: "misarescu/Goodreads-Clone", Pending: &ReleaseRequest{SHA: shaA, Commits: first}})
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: %v", f.env.GetWorkflowError())
	}
	if len(f.prepared) != 2 || !slices.Equal(f.prepared[0].Commits, first) || !slices.Equal(f.prepared[1].Commits, second) {
		t.Errorf("prepared = %+v, want a release of each request's commits", f.prepared)
	}
}

// FR-RL-2: a stage that fails stops the release and is rolled back when it allows.
func TestReleaseRollsBackAFailedStage(t *testing.T) {
	f := newReleaseFixture(t, func(f *releaseFixture) {
		f.verify = func(req activities.StageRequest) activities.Verification {
			return activities.Verification{Summary: "1 of 12 tests failed: Books/search"}
		}
	})
	f.run(t, shaA)
	want := []string{"prepare " + shaA, "start staging", "publish staging", "await staging", "verify staging", "rollback staging"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	reason := "staging: verification failed: 1 of 12 tests failed: Books/search"
	if len(f.ended) != 1 || f.ended[0] != (activities.EndDeploymentRequest{DeploymentID: "dep-staging", Reason: reason}) {
		t.Errorf("ended = %+v", f.ended)
	}
	if len(f.finished) != 1 || f.finished[0] != (activities.FinishReleaseRequest{ReleaseID: "rel-" + shaA, Status: domain.ReleaseRolledBack, Reason: reason}) {
		t.Errorf("finished = %+v", f.finished)
	}
	// D115: the failed verification opens a bug issue.
	if len(f.reported) != 1 {
		t.Fatalf("reported = %+v, want one bug issue", f.reported)
	}
	r := f.reported[0]
	if r.ReleaseID != "rel-"+shaA || r.Repo != "misarescu/Goodreads-Clone" || r.SHA != shaA || r.Stage != "staging" || r.URL != "https://stg" ||
		!r.RolledBack || r.Verification.Summary != "1 of 12 tests failed: Books/search" {
		t.Errorf("report = %+v", r)
	}
}

func TestReleaseFailures(t *testing.T) {
	tests := []struct {
		name       string
		opt        func(*releaseFixture)
		wantCalls  []string
		wantStatus domain.ReleaseStatus
		wantReason string
		// wantDeployment is the reason the bug issue gives for a deployment
		// that failed (M18, D224); empty opens none.
		wantDeployment string
	}{
		{
			name: "not ready, no rollback",
			opt: func(f *releaseFixture) {
				f.plan = func(sha string) activities.ReleasePlan {
					st := stagingStage
					st.Rollback = false
					return activities.ReleasePlan{ReleaseID: "rel", Stages: []activities.ReleaseStage{st, prodStage}}
				}
				f.await = func(activities.StageRequest) activities.StageStatus {
					return activities.StageStatus{Reason: "staging did not run aaaaaaa within 15m0s"}
				}
			},
			wantCalls:  []string{"start staging", "publish staging", "await staging"},
			wantStatus: domain.ReleaseFailed, wantReason: "staging: staging did not run aaaaaaa within 15m0s", wantDeployment: "staging: staging did not run aaaaaaa within 15m0s",
		},
		{
			name: "publishing fails",
			opt: func(f *releaseFixture) {
				f.publish = func(activities.StageRequest) error {
					return temporal.NewNonRetryableApplicationError("git push refused", "driver", nil)
				}
			},
			wantCalls:  []string{"start staging", "publish staging", "rollback staging"},
			wantStatus: domain.ReleaseRolledBack, wantReason: "staging: publishing failed", wantDeployment: "staging: publishing failed",
		},
		{
			name: "verification inconclusive",
			opt: func(f *releaseFixture) {
				f.verify = func(activities.StageRequest) activities.Verification {
					return activities.Verification{Inconclusive: true, Summary: "1 of 1 tests could not run (e.g. Users > request: ECONNREFUSED)"}
				}
			},
			wantCalls:  []string{"start staging", "publish staging", "await staging", "verify staging", "rollback staging"},
			wantStatus: domain.ReleaseRolledBack, wantReason: "staging: verification could not judge the release: 1 of 1 tests could not run",
		},
		{
			name: "rolling back fails",
			opt: func(f *releaseFixture) {
				f.await = func(activities.StageRequest) activities.StageStatus {
					return activities.StageStatus{Reason: "health check failed"}
				}
				f.rollback = func(activities.StageRequest) error {
					return temporal.NewNonRetryableApplicationError("revert conflicts", "driver", nil)
				}
			},
			wantCalls:  []string{"start staging", "publish staging", "await staging", "rollback staging"},
			wantStatus: domain.ReleaseFailed, wantReason: "staging: health check failed; rolling back failed", wantDeployment: "staging: health check failed; rolling back failed",
		},
		{
			name: "the second stage fails",
			opt: func(f *releaseFixture) {
				f.await = func(req activities.StageRequest) activities.StageStatus {
					if req.Stage.Name == "production" {
						return activities.StageStatus{Reason: "health check failed"}
					}
					return activities.StageStatus{Ready: true}
				}
			},
			wantCalls: []string{"start staging", "publish staging", "await staging", "verify staging",
				"start production", "publish production", "await production", "rollback production"},
			wantStatus: domain.ReleaseRolledBack, wantReason: "production: health check failed", wantDeployment: "production: health check failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t, tt.opt)
			f.run(t, shaA)
			if got := f.calls[1:]; !slices.Equal(got, tt.wantCalls) {
				t.Errorf("calls = %v, want %v", got, tt.wantCalls)
			}
			if len(f.finished) != 1 || f.finished[0].Status != tt.wantStatus || !strings.HasPrefix(f.finished[0].Reason, tt.wantReason) {
				t.Errorf("finished = %+v, want %s: %s", f.finished, tt.wantStatus, tt.wantReason)
			}
			// D115, D224: a failed verification or deployment is a bug in
			// the release; a verification that could not judge it is not.
			switch {
			case tt.wantDeployment == "" && len(f.reported) != 0:
				t.Errorf("reported %+v, want no bug issue", f.reported)
			case tt.wantDeployment != "" && len(f.reported) != 1:
				t.Errorf("reported %+v, want one bug issue", f.reported)
			case tt.wantDeployment != "":
				r := f.reported[0]
				if !strings.HasPrefix(r.Deployment, tt.wantDeployment) || r.RolledBack != (tt.wantStatus == domain.ReleaseRolledBack) || len(r.Verification.Failures) != 0 || r.Verification.Summary != "" {
					t.Errorf("report = %+v, want deployment %q, rolled back %v", r, tt.wantDeployment, tt.wantStatus == domain.ReleaseRolledBack)
				}
			}
		})
	}
}

// A failed verification on a stage that is not rolled back says so in its bug issue.
func TestReleaseReportsVerificationFailureWithoutRollback(t *testing.T) {
	f := newReleaseFixture(t, func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			st := stagingStage
			st.Rollback = false
			return activities.ReleasePlan{ReleaseID: "rel", Stages: []activities.ReleaseStage{st}}
		}
		f.verify = func(activities.StageRequest) activities.Verification {
			return activities.Verification{Summary: "2 failed"}
		}
	})
	f.run(t, shaA)
	if len(f.reported) != 1 || f.reported[0].RolledBack || f.finished[0].Status != domain.ReleaseFailed {
		t.Errorf("reported = %+v, finished %+v; want one report, not rolled back", f.reported, f.finished)
	}
}

// A release that is skipped, or failed before its stages, runs nothing more.
func TestReleaseNotRun(t *testing.T) {
	for name, plan := range map[string]activities.ReleasePlan{
		"skipped": {Skip: "the project has no release stages"},
		"invalid": {ReleaseID: "rel", Failed: "stages.prod: gate human is not supported yet (M8)", Status: domain.ReleaseFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReleaseFixture(t, func(f *releaseFixture) {
				f.plan = func(string) activities.ReleasePlan { return plan }
			})
			f.run(t, shaA)
			if !slices.Equal(f.calls, []string{"prepare " + shaA}) || len(f.finished) != 0 {
				t.Errorf("calls = %v, finished %+v; want only the preparation", f.calls, f.finished)
			}
		})
	}
}

// Requests that arrive while a release runs are batched into one release of
// the newest commit.
func TestReleaseBatchesRequests(t *testing.T) {
	shaC := strings.Repeat("c", 40)
	f := newReleaseFixture(t, func(f *releaseFixture) {
		f.awaitDelay = time.Minute
		f.plan = func(sha string) activities.ReleasePlan {
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stagingStage}}
		}
	})
	f.run(t, shaA, shaB, shaC)
	var prepared []string
	for _, c := range f.calls {
		if sha, ok := strings.CutPrefix(c, "prepare "); ok {
			prepared = append(prepared, sha)
		}
	}
	if !slices.Equal(prepared, []string{shaA, shaC}) {
		t.Errorf("released %v, want %s then only the newest %s", prepared, shaA, shaC)
	}
	if len(f.finished) != 2 || f.finished[1].ReleaseID != "rel-"+shaC {
		t.Errorf("finished = %+v", f.finished)
	}
}

// Recorded histories (record_test.go) keep replaying as the workflow changes.
func TestReleaseReplaysRecordedHistories(t *testing.T) {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(Release)
	for _, f := range []string{"release_succeeded.json", "release_verify_failed_rolled_back.json", "release_batched.json", "release_bug_issue.json", "release_deployment_bug_issue.json",
		"release_agent_versioned.json", "release_agent_analysis.json", "release_gate_approved.json", "release_flag_rollout.json",
		"release_flag_states.json", "release_flag_states_failed.json", "release_several_repositories.json", "release_member_only.json",
		"release_repository_versions.json", "release_unchanged_repository.json", "release_github_releases.json",
		"release_verify_runs.json"} {
		if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

var rolloutStage = activities.ReleaseStage{Name: "rollout", Driver: "flagd", Rollback: true, Progressive: true,
	Steps: []config.RolloutStep{{Name: "internal"}, {Name: "full"}}}

// rolloutPlan releases through staging and a progressive stage, with the flags.
func rolloutPlan(flags ...string) func(*releaseFixture) {
	return func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stagingStage, rolloutStage}, Flags: flags,
				Status: domain.ReleaseInProgress}
		}
	}
}

// M13, D161: a progressive stage publishes the release's flags, waits for the
// stage to serve them, starts a rollout per flag and passes: the release does
// not wait for the rollouts. Only that stage carries the flags.
func TestReleaseProgressiveStageStartsRollouts(t *testing.T) {
	f := newReleaseFixture(t, rolloutPlan("new-ui", "dark-mode"))
	f.run(t, shaA)
	want := []string{"prepare " + shaA, "start staging", "publish staging", "await staging", "verify staging",
		"start rollout", "publish rollout", "await rollout", "rollouts rollout", "verify rollout"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if len(f.published) != 2 || len(f.published[0].Flags) != 0 || !slices.Equal(f.published[1].Flags, []string{"new-ui", "dark-mode"}) {
		t.Errorf("published = %+v, want the flags on the progressive stage's request only", f.published)
	}
	if len(f.rollouts) != 1 || f.rollouts[0].ReleaseID != "rel-"+shaA || f.rollouts[0].Repo != "misarescu/Goodreads-Clone" ||
		!slices.Equal(f.rollouts[0].Flags, []string{"new-ui", "dark-mode"}) || len(f.rollouts[0].Stage.Steps) != 2 {
		t.Errorf("rollouts = %+v", f.rollouts)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v, want a succeeded release", f.finished)
	}
}

// A release without flags passes the progressive stage with nothing to roll out.
func TestReleaseProgressiveStageWithoutFlags(t *testing.T) {
	f := newReleaseFixture(t, rolloutPlan())
	f.run(t, shaA)
	if slices.Contains(f.calls, "rollouts rollout") || len(f.published) != 2 || len(f.published[1].Flags) != 0 {
		t.Errorf("calls = %v, published = %+v; want no rollouts and no flags", f.calls, f.published)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A stage that does not serve the flags stops the release, rolled back, and no
// rollout starts; so does a rollout that cannot be started.
func TestReleaseProgressiveStageFailures(t *testing.T) {
	f := newReleaseFixture(t, rolloutPlan("new-ui"), func(f *releaseFixture) {
		f.await = func(req activities.StageRequest) activities.StageStatus {
			if req.Stage.Name == "rollout" {
				return activities.StageStatus{Reason: "rollout did not run aaaa within 15m0s: flag new-ui is served at \"\""}
			}
			return activities.StageStatus{Ready: true}
		}
	})
	f.run(t, shaA)
	if len(f.rollouts) != 0 || f.calls[len(f.calls)-1] != "rollback rollout" {
		t.Errorf("calls = %v, rollouts = %+v; want a rollback and no rollout", f.calls, f.rollouts)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseRolledBack || !strings.Contains(f.finished[0].Reason, "rollout: rollout did not run") {
		t.Errorf("finished = %+v", f.finished)
	}

	f = newReleaseFixture(t, rolloutPlan("new-ui"), func(f *releaseFixture) {
		f.startRollouts = func(activities.StartFlagRolloutsRequest) error {
			return temporal.NewNonRetryableApplicationError("temporal is down", "test", nil)
		}
	})
	f.run(t, shaA)
	if f.calls[len(f.calls)-1] != "rollback rollout" || slices.Contains(f.calls, "verify rollout") {
		t.Errorf("calls = %v", f.calls)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseRolledBack || !strings.Contains(f.finished[0].Reason, "starting the flags' rollouts failed") {
		t.Errorf("finished = %+v", f.finished)
	}
}

var gatedProdStage = activities.ReleaseStage{Name: "production", Driver: "flux", Rollback: true, Gate: config.GateHuman}

// gatedFixture releases through staging and a production stage with a human
// gate; each decision is signalled at its time on the test clock.
func gatedFixture(t *testing.T, decisions map[time.Duration]HumanDecision) *releaseFixture {
	t.Helper()
	f := newReleaseFixture(t, func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stagingStage, gatedProdStage}, Status: domain.ReleaseInProgress}
		}
	})
	for at, d := range decisions {
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(HumanDecisionSignal, d) }, at)
	}
	return f
}

var stagingCalls = []string{"start staging", "publish staging", "await staging", "verify staging"}

// M8, D139: a release waits at a gated stage until a person approves, then
// deploys to it.
func TestReleaseGateApproved(t *testing.T) {
	f := gatedFixture(t, map[time.Duration]HumanDecision{
		time.Hour:     {StepRunID: "gate-staging", Approved: true, By: "someone"}, // another gate's: ignored
		2 * time.Hour: {StepRunID: "gate-production", Approved: true, By: "mihai", Comment: "ship it"},
	})
	start := f.env.Now()
	var publishedAt time.Duration
	f.publish = func(req activities.StageRequest) error {
		if req.Stage.Name == "production" {
			publishedAt = f.env.Now().Sub(start)
		}
		return nil
	}
	f.run(t, shaA)
	want := slices.Concat([]string{"prepare " + shaA}, stagingCalls, []string{"gate production", "close approved",
		"start production", "publish production", "await production", "verify production"})
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if publishedAt < 2*time.Hour {
		t.Errorf("production published after %s, before the approval at 2h", publishedAt)
	}
	if g := f.gates[0]; g.ReleaseID != "rel-"+shaA || g.SHA != shaA || g.Stage != "production" ||
		g.ExpiresAt.Sub(start) != time.Duration(config.DefaultHumanTimeout) {
		t.Errorf("gate = %+v", g)
	}
	if c := f.closed[0]; c != (activities.HumanGateClose{StepRunID: "gate-production", Status: domain.ApprovalApproved, By: "mihai", Comment: "ship it"}) {
		t.Errorf("closed = %+v", c)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
	if !slices.Contains(f.agentLog, "finish-run rel-"+shaA) {
		t.Errorf("the release's run was not finished: %v", f.agentLog)
	}
}

// M8, D139: rejected or undecided, the release stops before the gated stage,
// which keeps what it ran; the stages before it keep the release.
func TestReleaseGateStops(t *testing.T) {
	tests := []struct {
		name      string
		decisions map[time.Duration]HumanDecision
		status    domain.ApprovalStatus
		reason    string
	}{
		{"rejected", map[time.Duration]HumanDecision{time.Hour: {StepRunID: "gate-production", By: "mihai", Comment: "not today"}},
			domain.ApprovalRejected, "production: rejected by mihai: not today"},
		{"no decision", nil, domain.ApprovalTimedOut, "production: no human decision within 72h0m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := gatedFixture(t, tt.decisions)
			f.run(t, shaA)
			want := slices.Concat([]string{"prepare " + shaA}, stagingCalls, []string{"gate production", "close " + string(tt.status)})
			if !slices.Equal(f.calls, want) {
				t.Errorf("calls = %v, want %v", f.calls, want)
			}
			if len(f.finished) != 1 || f.finished[0] != (activities.FinishReleaseRequest{ReleaseID: "rel-" + shaA, Status: domain.ReleaseFailed, Reason: tt.reason}) {
				t.Errorf("finished = %+v", f.finished)
			}
			if len(f.reported) != 0 {
				t.Errorf("a stopped release opened a bug issue: %+v", f.reported)
			}
		})
	}
}

// A release that fails before the gated stage never asks a person.
func TestReleaseGateNotOpenedAfterAFailedStage(t *testing.T) {
	f := gatedFixture(t, nil)
	f.verify = func(activities.StageRequest) activities.Verification {
		return activities.Verification{Summary: "1 test failed"}
	}
	f.run(t, shaA)
	if len(f.gates) != 0 || slices.Contains(f.calls, "start production") {
		t.Errorf("calls = %v, want no gate and no production", f.calls)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseRolledBack {
		t.Errorf("finished = %+v", f.finished)
	}
}

const (
	gcRepo       = "misarescu/Goodreads-Clone"
	gcMobileRepo = "misarescu/GoodreadsCloneMobile"
)

var storeStage = activities.ReleaseStage{Name: "store", Driver: "plain", Repo: gcMobileRepo}

// repositoriesPlan releases the API through staging and production and the
// mobile client through its own stage (D185), with the versions the agent
// writes for the repositories that changed (D186).
func repositoriesPlan(mobileVersioned bool) func(*releaseFixture) {
	return func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			stg, prod := stagingStage, prodStage
			stg.Repo, prod.Repo = gcRepo, gcRepo
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stg, prod, storeStage}, Status: domain.ReleaseInProgress,
				Agent: true, Repos: []activities.ReleaseRepo{
					{Repo: gcRepo, SHA: sha, BaseBranch: "main", Versioned: true},
					{Repo: gcMobileRepo, SHA: shaB, BaseBranch: "develop", Versioned: mobileVersioned}}}
		}
	}
}

// M15.1, D185: each stage deploys the commit of the repository that declares
// it; the primary's stages are as before.
func TestReleaseStagesDeployTheirRepositorysCommit(t *testing.T) {
	f := newReleaseFixture(t, repositoriesPlan(true))
	f.run(t, shaA)
	want := []string{"prepare " + shaA, "start staging", "publish staging", "await staging", "verify staging",
		"start production", "publish production", "await production", "verify production",
		"start store", "publish store", "await store", "verify store"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if len(f.published) != 3 || f.published[0].Subject != nil || f.published[1].Subject != nil {
		t.Fatalf("published = %+v, want the API's stages without another subject", f.published)
	}
	if got := f.published[2]; got.Repo != gcRepo || got.SHA != shaA || got.Subject == nil || *got.Subject != (activities.StageSubject{Repo: gcMobileRepo, SHA: shaB, BaseBranch: "develop"}) {
		t.Errorf("the member's stage request = %+v, want the member's commit as its subject", got)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A human gate before a member's stage asks about the member's commit.
func TestReleaseGateOfAMembersStage(t *testing.T) {
	f := newReleaseFixture(t, repositoriesPlan(true), func(f *releaseFixture) {
		plan := f.plan
		f.plan = func(sha string) activities.ReleasePlan {
			p := plan(sha)
			p.Stages[2].Gate = config.GateHuman
			return p
		}
	})
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow(HumanDecisionSignal, HumanDecision{StepRunID: "gate-store", Approved: true, By: "mihai"})
	}, time.Minute)
	f.run(t, shaA)
	if len(f.gates) != 1 || f.gates[0] != (activities.ReleaseGateRequest{ReleaseID: "rel-" + shaA, Repo: gcMobileRepo, SHA: shaB, Stage: "store", ExpiresAt: f.gates[0].ExpiresAt}) {
		t.Errorf("gates = %+v, want one about the member's commit", f.gates)
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A plan from before D185, and a workflow history that has no marker for it,
// run the primary's stages alone.
func TestReleaseWithoutPerRepositoryVersion(t *testing.T) {
	f := newReleaseFixture(t, repositoriesPlan(true))
	f.env.OnGetVersion("release-per-repo", workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	f.run(t, shaA)
	for _, p := range f.published {
		if p.Subject != nil {
			t.Errorf("an old history deployed another repository's commit: %+v", p)
		}
	}
	if len(f.sessions) != 1 || f.sessions[0].Repo != gcRepo {
		t.Errorf("sessions = %+v, want the primary's alone", f.sessions)
	}
}

var releasesStage = activities.ReleaseStage{Name: "store", Driver: "github-releases", Repo: gcMobileRepo, Versions: true}

// M15.1, D185, D196: a stage whose driver publishes a repository's version
// waits for that repository's notes, which the agent writes next to the
// earlier stages, and then asks for the version in its subject.
func TestReleaseVersionStageWaitsForItsRepositorysNotes(t *testing.T) {
	var notesBeforePublish []string
	f := newReleaseFixture(t, repositoriesPlan(true), func(f *releaseFixture) {
		plan := f.plan
		f.plan = func(sha string) activities.ReleasePlan {
			p := plan(sha)
			p.Stages[2] = releasesStage
			return p
		}
		f.sessionDelay = 10 * time.Minute
		f.publish = func(req activities.StageRequest) error {
			if req.Stage.Name == "store" {
				f.mu.Lock()
				defer f.mu.Unlock()
				for _, n := range f.notes {
					notesBeforePublish = append(notesBeforePublish, n.Repo)
				}
			}
			return nil
		}
	})
	f.run(t, shaA)
	if !slices.Contains(notesBeforePublish, gcMobileRepo) {
		t.Errorf("notes recorded before the store stage published = %v, want the mobile client's", notesBeforePublish)
	}
	if got := f.published[2]; got.Stage.Name != "store" || !got.Versioned {
		t.Errorf("the store stage's request = %+v, want Versioned", got)
	}
	if f.published[0].Versioned || f.published[1].Versioned {
		t.Errorf("the API's stages asked for a version: %+v", f.published[:2])
	}
	if len(f.finished) != 1 || f.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v", f.finished)
	}
}

// A repository with nothing new has no version, so its stage asks for none.
func TestReleaseVersionStageOfAnUnchangedRepository(t *testing.T) {
	f := newReleaseFixture(t, repositoriesPlan(false), func(f *releaseFixture) {
		plan := f.plan
		f.plan = func(sha string) activities.ReleasePlan {
			p := plan(sha)
			p.Stages[2] = releasesStage
			return p
		}
	})
	f.run(t, shaA)
	if got := f.published[2]; got.Stage.Name != "store" || got.Versioned {
		t.Errorf("the store stage's request = %+v, want no version", got)
	}
}

// verifyAfterPlan releases through staging, whose Verify target "nightly" starts
// after the release passed it, and production.
func verifyAfterPlan(f *releaseFixture) {
	f.plan = func(sha string) activities.ReleasePlan {
		st := stagingStage
		st.VerifyTargets = []string{"nightly"}
		return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{st, prodStage}, Status: domain.ReleaseInProgress}
	}
}

// M20, D250: a stage with afterRelease Verify targets starts them once it
// passed, before the next stage, and the release does not wait for them.
func TestReleaseStartsVerifyRunsAfterAStagePassed(t *testing.T) {
	f := newReleaseFixture(t, verifyAfterPlan)
	f.run(t, shaA)
	want := []string{"prepare " + shaA,
		"start staging", "publish staging", "await staging", "verify staging", "verify-runs staging",
		"start production", "publish production", "await production", "verify production"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if len(f.verifyRuns) != 1 || f.verifyRuns[0].ReleaseID != "rel-"+shaA || f.verifyRuns[0].Stage != "staging" || !slices.Equal(f.verifyRuns[0].Targets, []string{"nightly"}) {
		t.Errorf("verify runs = %+v", f.verifyRuns)
	}
}

// A release whose stage has no afterRelease target makes no start.
func TestReleaseWithoutVerifyTargetsStartsNoVerifyRuns(t *testing.T) {
	f := newReleaseFixture(t)
	f.run(t, shaA)
	if len(f.verifyRuns) != 0 {
		t.Errorf("verify runs = %+v, want none", f.verifyRuns)
	}
}

// A stage that failed starts no Verify run, and one that cannot start does not
// fail the release.
func TestReleaseVerifyRunsOnlyAfterPassAndNeverFailTheRelease(t *testing.T) {
	failed := newReleaseFixture(t, verifyAfterPlan, func(f *releaseFixture) {
		f.verify = func(activities.StageRequest) activities.Verification {
			return activities.Verification{Passed: false, Summary: "red"}
		}
	})
	failed.run(t, shaA)
	if len(failed.verifyRuns) != 0 {
		t.Errorf("a failed stage started Verify runs: %+v", failed.verifyRuns)
	}
	broken := newReleaseFixture(t, verifyAfterPlan, func(f *releaseFixture) { f.verifyRunsErr = errors.New("temporal down") })
	broken.run(t, shaA)
	if len(broken.finished) != 1 || broken.finished[0].Status != domain.ReleaseSucceeded {
		t.Errorf("finished = %+v, want the release to succeed", broken.finished)
	}
}

// A history from before release-verify-runs replays the stage without the start.
func TestReleaseWithoutVerifyRunsVersion(t *testing.T) {
	f := newReleaseFixture(t, verifyAfterPlan)
	f.env.OnGetVersion("release-verify-runs", workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	f.run(t, shaA)
	if len(f.verifyRuns) != 0 {
		t.Errorf("an old history started Verify runs: %+v", f.verifyRuns)
	}
}
