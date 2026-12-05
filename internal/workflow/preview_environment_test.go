package workflow

import (
	"context"
	"errors"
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
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// envFixture records what PreviewEnvironment asked its Activities to do (M20.1,
// D262).
type envFixture struct {
	env *testsuite.TestWorkflowEnvironment

	mu       sync.Mutex
	calls    []string
	finished []activities.PreviewEnvironmentResult
	suites   []activities.PreviewSuiteRequest

	deploy func() (activities.PreviewEnvironmentDeployed, error)
	await  func() activities.StageStatus
	seed   func() (activities.Verification, error)
	verify func() (activities.Verification, error)
	// awaitDelay makes waiting for the deployment take this long, so a cancel
	// arrives in it.
	awaitDelay time.Duration
}

func (f *envFixture) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func previewEnvironmentInput(op string, seed bool) activities.PreviewEnvironmentInput {
	stage := config.Stage{Name: "preview", Driver: "flux-preview", URL: "http://web.example/pr-{changeRequest}", Verify: config.StageVerify{Suite: config.SuiteE2E}}
	if seed {
		stage.Preview = &config.StagePreview{Seed: "preview:seed"}
	}
	return activities.PreviewEnvironmentInput{PreviewID: "0198f2a4-1111-7000-8000-0000000000ee", Op: op, Stage: stage, Primary: "acme/web", BaseBranch: "main"}
}

func newEnvFixture(t *testing.T, opts ...func(*envFixture)) *envFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &envFixture{env: s.NewTestWorkflowEnvironment()}
	heads := []domain.PreviewHead{{Repo: "acme/web", Number: 7, SHA: "a1", Role: domain.PreviewRoleEntry}}
	f.deploy = func() (activities.PreviewEnvironmentDeployed, error) {
		return activities.PreviewEnvironmentDeployed{Heads: heads, State: []byte(`{"commit":"c1"}`)}, nil
	}
	f.await = func() activities.StageStatus { return activities.StageStatus{Ready: true} }
	f.seed = func() (activities.Verification, error) {
		return activities.Verification{Passed: true, Summary: "seeded"}, nil
	}
	f.verify = func() (activities.Verification, error) {
		return activities.Verification{Passed: true, Summary: "12 tests passed"}, nil
	}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.DeployPreviewEnvironment, mock.Anything, mock.Anything).Return(func(context.Context, activities.PreviewEnvironmentInput) (activities.PreviewEnvironmentDeployed, error) {
		f.log("deploy")
		return f.deploy()
	})
	f.env.OnActivity(a.AwaitPreviewEnvironment, mock.Anything, mock.Anything).After(f.awaitDelay).Return(func(_ context.Context, call activities.PreviewEnvironmentCall) (activities.StageStatus, error) {
		f.log("await")
		return f.await(), nil
	})
	f.env.OnActivity(a.RunPreviewEnvironmentSuite, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewSuiteRequest) (activities.Verification, error) {
		f.mu.Lock()
		f.suites = append(f.suites, req)
		f.mu.Unlock()
		f.log(req.Kind)
		if req.Kind == activities.PreviewSuiteSeed {
			return f.seed()
		}
		return f.verify()
	})
	f.env.OnActivity(a.FinishPreviewEnvironment, mock.Anything, mock.Anything).Return(func(_ context.Context, res activities.PreviewEnvironmentResult) error {
		f.mu.Lock()
		f.finished = append(f.finished, res)
		f.mu.Unlock()
		f.log("finish " + res.Outcome)
		return nil
	})
	f.env.OnActivity(a.RemovePreviewEnvironment, mock.Anything, mock.Anything).Return(func(context.Context, activities.PreviewEnvironmentInput) error {
		f.log("remove")
		return nil
	})
	return f
}

func (f *envFixture) run(t *testing.T, in activities.PreviewEnvironmentInput) {
	t.Helper()
	f.env.ExecuteWorkflow(PreviewEnvironment, in)
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
}

func (f *envFixture) result(t *testing.T) activities.PreviewEnvironmentResult {
	t.Helper()
	if len(f.finished) != 1 {
		t.Fatalf("finished %d times, calls %v", len(f.finished), f.calls)
	}
	return f.finished[0]
}

// M20.1 (D262): a deployment publishes, waits for the stage to run the heads,
// seeds, verifies and marks the preview ready, with the heads and state it
// published.
func TestPreviewEnvironmentDeploysSeedsAndVerifies(t *testing.T) {
	f := newEnvFixture(t)
	f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
	if err := f.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"deploy", "await", "seed", "verify", "finish ready"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	res := f.result(t)
	if res.Summary != "12 tests passed" || string(res.State) != `{"commit":"c1"}` || len(res.Heads) != 1 || res.Heads[0].SHA != "a1" {
		t.Errorf("result = %+v", res)
	}
	if s := f.suites[0]; s.Kind != activities.PreviewSuiteSeed || len(s.Heads) != 1 || string(s.State) != `{"commit":"c1"}` {
		t.Errorf("seed request = %+v", s)
	}
}

// With no seed in the stage, none runs; with no verification, the preview is
// ready as soon as it runs.
func TestPreviewEnvironmentWithoutSeedOrVerify(t *testing.T) {
	f := newEnvFixture(t)
	in := previewEnvironmentInput(activities.PreviewOpDeploy, false)
	in.Stage.Verify = config.StageVerify{}
	f.run(t, in)
	if want := []string{"deploy", "await", "finish ready"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

// A stage with no room puts the preview back in the queue, and nothing else runs.
func TestPreviewEnvironmentWithoutRoomIsQueued(t *testing.T) {
	f := newEnvFixture(t, func(f *envFixture) {
		f.deploy = func() (activities.PreviewEnvironmentDeployed, error) {
			return activities.PreviewEnvironmentDeployed{NoRoom: "no room for a preview on preview"}, nil
		}
	})
	f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
	if want := []string{"deploy", "finish queued"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if res := f.result(t); res.Reason != "no room for a preview on preview" {
		t.Errorf("result = %+v", res)
	}
}

// A preview that is no longer to be deployed ends the workflow without touching it.
func TestPreviewEnvironmentSkipsAPreviewThatMovedOn(t *testing.T) {
	f := newEnvFixture(t, func(f *envFixture) {
		f.deploy = func() (activities.PreviewEnvironmentDeployed, error) {
			return activities.PreviewEnvironmentDeployed{Skipped: "the preview is removing"}, nil
		}
	})
	f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
	if want := []string{"deploy"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

// Each way a deployment fails ends the preview failed, with the reason.
func TestPreviewEnvironmentFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opt    func(*envFixture)
		reason string
		calls  []string
	}{
		{"the driver fails", func(f *envFixture) {
			f.deploy = func() (activities.PreviewEnvironmentDeployed, error) {
				return activities.PreviewEnvironmentDeployed{}, temporal.NewNonRetryableApplicationError("git is down", "driver", nil)
			}
		}, "publishing it failed: git is down", []string{"deploy", "finish failed"}},
		{"the stage never runs the head", func(f *envFixture) {
			f.await = func() activities.StageStatus {
				return activities.StageStatus{Reason: "preview did not run a1 within 10m0s"}
			}
		}, "preview did not run a1 within 10m0s", []string{"deploy", "await", "finish failed"}},
		{"the seed fails", func(f *envFixture) {
			f.seed = func() (activities.Verification, error) {
				return activities.Verification{Summary: "1 of 3 tests failed"}, nil
			}
		}, "seeding it failed: 1 of 3 tests failed", []string{"deploy", "await", "seed", "finish failed"}},
		{"the seed cannot run", func(f *envFixture) {
			f.seed = func() (activities.Verification, error) {
				return activities.Verification{Inconclusive: true, Summary: "the suite did not run"}, nil
			}
		}, "seeding it failed: the suite did not run", []string{"deploy", "await", "seed", "finish failed"}},
		{"the seed errors", func(f *envFixture) {
			f.seed = func() (activities.Verification, error) {
				return activities.Verification{}, temporal.NewNonRetryableApplicationError("no verifier", "config", nil)
			}
		}, "seeding it failed: no verifier", []string{"deploy", "await", "seed", "finish failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEnvFixture(t, tc.opt)
			f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
			if !slices.Equal(f.calls, tc.calls) {
				t.Errorf("calls = %v, want %v", f.calls, tc.calls)
			}
			if res := f.result(t); res.Outcome != activities.PreviewDeployFailed || res.Reason != tc.reason {
				t.Errorf("result = %+v", res)
			}
		})
	}
}

// The verification is advisory: failing or not running, the preview is ready and
// the commit status carries what it found.
func TestPreviewEnvironmentVerificationIsAdvisory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verify  func() (activities.Verification, error)
		summary string
	}{
		{"it fails", func() (activities.Verification, error) {
			return activities.Verification{Summary: "2 of 9 tests failed"}, nil
		}, "its verification failed (advisory): 2 of 9 tests failed"},
		{"it cannot run", func() (activities.Verification, error) {
			return activities.Verification{}, temporal.NewNonRetryableApplicationError("no verifier", "config", nil)
		}, "its verification could not run: no verifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEnvFixture(t, func(f *envFixture) { f.verify = tc.verify })
			f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
			if res := f.result(t); res.Outcome != activities.PreviewDeployReady || res.Summary != tc.summary {
				t.Errorf("result = %+v", res)
			}
		})
	}
}

// A deployment canceled while it waits (the preview is being removed, which has
// its own workflow) ends without recording anything.
func TestPreviewEnvironmentCanceledMidDeploymentRecordsNothing(t *testing.T) {
	f := newEnvFixture(t, func(f *envFixture) { f.awaitDelay = time.Hour })
	f.env.RegisterDelayedCallback(f.env.CancelWorkflow, 10*time.Minute)
	f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, true))
	if len(f.finished) != 0 {
		t.Errorf("a canceled deployment recorded %+v", f.finished)
	}
	var canceled *temporal.CanceledError
	if err := f.env.GetWorkflowError(); !errors.As(err, &canceled) {
		t.Errorf("err = %v", err)
	}
}

// A removal takes the preview down and does nothing else.
func TestPreviewEnvironmentRemoves(t *testing.T) {
	f := newEnvFixture(t)
	f.run(t, previewEnvironmentInput(activities.PreviewOpRemove, true))
	if err := f.env.GetWorkflowError(); err != nil || !slices.Equal(f.calls, []string{"remove"}) {
		t.Errorf("calls = %v, err = %v", f.calls, err)
	}
}

// A removal that keeps failing fails the workflow, which the reconciler starts
// again.
func TestPreviewEnvironmentRemoveFailure(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	a := &activities.Activities{}
	env.RegisterActivity(a)
	env.OnActivity(a.RemovePreviewEnvironment, mock.Anything, mock.Anything).Return(temporal.NewNonRetryableApplicationError("git is down", "driver", nil))
	env.ExecuteWorkflow(PreviewEnvironment, previewEnvironmentInput(activities.PreviewOpRemove, false))
	if err := env.GetWorkflowError(); err == nil || !strings.Contains(err.Error(), "git is down") {
		t.Errorf("err = %v", err)
	}
}

// Recorded histories (record_test.go) keep replaying as the workflow changes
// (invariant 3).
func TestPreviewEnvironmentReplaysRecordedHistories(t *testing.T) {
	for _, f := range []string{"preview_environment_ready.json", "preview_environment_queued.json", "preview_environment_failed.json", "preview_environment_remove.json"} {
		t.Run(f, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(PreviewEnvironment)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
				t.Fatalf("replay %s: %v", f, err)
			}
		})
	}
}

// M20.1 (D262): a Publish that fails for good records no head as deployed (the
// result carries none, so the preview is tried again) and carries the heads it
// was for to the commit statuses; one that failed after the driver took the
// heads records them.
func TestPreviewEnvironmentFailedPublishDeploysNothing(t *testing.T) {
	tried := []domain.PreviewHead{{Repo: "acme/web", Number: 7, SHA: "a1", Role: domain.PreviewRoleEntry}}
	f := newEnvFixture(t, func(f *envFixture) {
		f.deploy = func() (activities.PreviewEnvironmentDeployed, error) {
			return activities.PreviewEnvironmentDeployed{}, temporal.NewNonRetryableApplicationError("git is down", "driver", nil, tried)
		}
	})
	f.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, false))
	res := f.result(t)
	if res.Outcome != activities.PreviewDeployFailed || len(res.Heads) != 0 || len(res.State) != 0 || !domain.PreviewHeadsEqual(res.Tried, tried) {
		t.Errorf("result = %+v", res)
	}

	g := newEnvFixture(t, func(g *envFixture) {
		g.await = func() activities.StageStatus { return activities.StageStatus{Reason: "never ran it"} }
	})
	g.run(t, previewEnvironmentInput(activities.PreviewOpDeploy, false))
	if res := g.result(t); len(res.Heads) != 1 || len(res.Tried) != 0 {
		t.Errorf("a failure after publishing: %+v", res)
	}
}

// M20.1 (D262): publishing is retried like a removal is, and a cancel (a
// removal's first step) waits for a Publish in flight, so that the driver's
// state is in the row before the rollback.
func TestPreviewDeployOptions(t *testing.T) {
	if !previewDeployOptions.WaitForCancellation || previewDeployOptions.RetryPolicy.MaximumAttempts < removeOptions.RetryPolicy.MaximumAttempts {
		t.Errorf("previewDeployOptions = %+v", previewDeployOptions)
	}
}
