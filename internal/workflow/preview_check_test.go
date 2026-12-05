package workflow

import (
	"context"
	"errors"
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

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// checkFixture records what PreviewCheck asked its Activities to do (D151,
// D158).
type checkFixture struct {
	env *testsuite.TestWorkflowEnvironment

	mu       sync.Mutex
	calls    []string
	statuses []activities.PreviewStatusRequest
	records  []activities.PreviewCheckUpdate
	ciReqs   []activities.ProviderChecksRequest
	closed   []activities.HumanGateClose

	ci      func() activities.GateOutcome
	publish func() (activities.PreviewPublished, error)
	verify  func() activities.Verification
	// statusErr makes setting the commit status fail.
	statusErr error
	// verifyDelay makes the suite take this long, so a cancel arrives in it.
	verifyDelay time.Duration
}

func (f *checkFixture) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func previewCheckInput(mode string) activities.PreviewCheckInput {
	return activities.PreviewCheckInput{Repo: "misarescu/Goodreads-Clone", Number: 7, ChangeRequestURL: "https://github.com/misarescu/Goodreads-Clone/pull/7",
		Title: "Add shelves", Branch: "feature/shelves", BaseBranch: "main", HeadSHA: fmt.Sprintf("%040d", 3), Mode: mode,
		Stage: config.Stage{Name: "preview", Driver: "flux-preview", URL: "http://previews.example/pr-{changeRequest}", Verify: config.StageVerify{Suite: config.SuiteE2E}}}
}

func newCheckFixture(t *testing.T, opts ...func(*checkFixture)) *checkFixture {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	f := &checkFixture{env: s.NewTestWorkflowEnvironment()}
	f.ci = func() activities.GateOutcome {
		return activities.GateOutcome{Passed: true, Summary: "the repo's CI passed (2 checks)"}
	}
	f.publish = func() (activities.PreviewPublished, error) {
		return activities.PreviewPublished{ChangeRequest: 7, State: []byte(`{"commit":"c1"}`)}, nil
	}
	f.verify = func() activities.Verification {
		return activities.Verification{Passed: true, Summary: "219 tests passed"}
	}
	for _, o := range opts {
		o(f)
	}
	a := &activities.Activities{}
	f.env.RegisterActivity(a)
	f.env.OnActivity(a.StartPreviewCheck, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.PreviewCheckInput) (activities.PreviewCheckStarted, error) {
		f.log("start check")
		return activities.PreviewCheckStarted{CheckID: "check-1", RunID: "run-1"}, nil
	})
	f.env.OnActivity(a.SetPreviewStatus, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewStatusRequest) error {
		f.mu.Lock()
		f.statuses = append(f.statuses, req)
		f.mu.Unlock()
		f.log("status " + string(req.State))
		return f.statusErr
	})
	f.env.OnActivity(a.StartStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepStart) (string, error) {
		f.log("step " + in.StepID)
		return "sr-" + in.StepID, nil
	})
	f.env.OnActivity(a.FinishStep, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.StepEnd) error {
		f.log(fmt.Sprintf("end %s %v", in.StepRunID, in.Succeeded))
		return nil
	})
	f.env.OnActivity(a.AwaitProviderChecks, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.ProviderChecksRequest) (activities.GateOutcome, error) {
		f.mu.Lock()
		f.ciReqs = append(f.ciReqs, req)
		f.mu.Unlock()
		f.log("ci")
		out := f.ci()
		out.StepRunID = req.StepRunID
		return out, nil
	})
	f.env.OnActivity(a.PublishPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) (activities.PreviewPublished, error) {
		f.log("publish")
		return f.publish()
	})
	f.env.OnActivity(a.AwaitPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) (activities.StageStatus, error) {
		f.log("await")
		return activities.StageStatus{Ready: true}, nil
	})
	f.env.OnActivity(a.VerifyPreview, mock.Anything, mock.Anything).After(f.verifyDelay).Return(func(_ context.Context, req activities.PreviewRequest) (activities.Verification, error) {
		f.log("verify")
		return f.verify(), nil
	})
	f.env.OnActivity(a.RemovePreview, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewRequest) error {
		f.log("remove")
		return nil
	})
	f.env.OnActivity(a.FinishPreview, mock.Anything, mock.Anything).Return(func(_ context.Context, res activities.PreviewResult) (activities.GateOutcome, error) {
		f.log("finish preview")
		return activities.PreviewOutcome(res.StepRunID, res.Details), nil
	})
	f.env.OnActivity(a.RecordPreviewCheck, mock.Anything, mock.Anything).Return(func(_ context.Context, up activities.PreviewCheckUpdate) error {
		f.mu.Lock()
		f.records = append(f.records, up)
		f.mu.Unlock()
		f.log("record " + string(up.Status))
		return nil
	})
	f.env.OnActivity(a.OpenPreviewGate, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.PreviewGateRequest) (string, error) {
		f.log("gate")
		return "sr-approve", nil
	})
	f.env.OnActivity(a.CloseHumanGate, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.HumanGateClose) error {
		f.mu.Lock()
		f.closed = append(f.closed, in)
		f.mu.Unlock()
		f.log("close " + string(in.Status))
		return nil
	})
	return f
}

func (f *checkFixture) run(t *testing.T, mode string) {
	t.Helper()
	f.env.ExecuteWorkflow(PreviewCheck, previewCheckInput(mode))
	if !f.env.IsWorkflowCompleted() || f.env.GetWorkflowError() != nil {
		t.Fatalf("workflow: completed %v, %v", f.env.IsWorkflowCompleted(), f.env.GetWorkflowError())
	}
}

func (f *checkFixture) last(t *testing.T) (activities.PreviewCheckUpdate, activities.PreviewStatusRequest) {
	t.Helper()
	if len(f.records) == 0 || len(f.statuses) == 0 {
		t.Fatalf("records %v, statuses %v", f.records, f.statuses)
	}
	return f.records[len(f.records)-1], f.statuses[len(f.statuses)-1]
}

// D151: an outside change request is checked on its own: pending status, the
// repo's CI, then the preview (published, run, verified, removed), and the
// status ends success.
func TestPreviewCheckPasses(t *testing.T) {
	f := newCheckFixture(t)
	f.run(t, config.PreviewChecksAuto)
	want := []string{"start check", "status pending", "step ci", "ci", "step preview", "publish", "await", "verify", "remove", "finish preview",
		"record passed", "status success"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v\nwant    %v", f.calls, want)
	}
	rec, st := f.last(t)
	if rec.Status != domain.PreviewCheckPassed || rec.PreviewURL != "http://previews.example/pr-7" || rec.CheckID != "check-1" {
		t.Errorf("record = %+v", rec)
	}
	if st.State != domain.CheckSuccess || st.Repo != "misarescu/Goodreads-Clone" || st.SHA != fmt.Sprintf("%040d", 3) || st.RunID != "run-1" ||
		!strings.Contains(st.Description, "219 tests passed") {
		t.Errorf("status = %+v", st)
	}
	// The wait for the head's CI must not wait for Frankie's own pending status.
	if len(f.ciReqs) != 1 || !slices.Contains(f.ciReqs[0].Ignore, domain.PreviewStatusContext) || f.ciReqs[0].HeadSHA != fmt.Sprintf("%040d", 3) {
		t.Errorf("CI wait = %+v", f.ciReqs)
	}
}

// A suite that fails in the preview fails the check and its status, naming the
// failing tests; the preview is removed all the same.
func TestPreviewCheckFailsInThePreview(t *testing.T) {
	f := newCheckFixture(t, func(f *checkFixture) {
		f.verify = func() activities.Verification {
			return activities.Verification{Summary: "1 of 219 tests failed", Failures: []activities.TestFailure{{Test: "gc-1 search", Message: "expected 200, got 500"}}}
		}
	})
	f.run(t, config.PreviewChecksAuto)
	rec, st := f.last(t)
	if rec.Status != domain.PreviewCheckFailed || !strings.Contains(rec.Summary, "gc-1 search") || st.State != domain.CheckFailure {
		t.Errorf("record = %+v, status = %+v", rec, st)
	}
	if !slices.Contains(f.calls, "remove") {
		t.Errorf("the preview was not removed: %v", f.calls)
	}
}

// Failed CI fails the check without deploying anything; CI that did not
// finish, and no room for a preview, are inconclusive; both set the status to
// failure, since one left pending would hold a merge forever.
func TestPreviewCheckCIAndRoom(t *testing.T) {
	t.Run("CI failed", func(t *testing.T) {
		f := newCheckFixture(t, func(f *checkFixture) {
			f.ci = func() activities.GateOutcome { return activities.GateOutcome{Summary: "the repo's CI failed: test"} }
		})
		f.run(t, config.PreviewChecksAuto)
		rec, st := f.last(t)
		if rec.Status != domain.PreviewCheckFailed || rec.Summary != "the repo's CI failed: test" || st.State != domain.CheckFailure || slices.Contains(f.calls, "publish") {
			t.Errorf("record = %+v, status = %+v, calls = %v", rec, st, f.calls)
		}
	})
	t.Run("CI did not finish", func(t *testing.T) {
		f := newCheckFixture(t, func(f *checkFixture) {
			f.ci = func() activities.GateOutcome {
				return activities.GateOutcome{Inconclusive: true, Summary: "the repo's CI did not finish within 1h0m0s"}
			}
		})
		f.run(t, config.PreviewChecksAuto)
		rec, st := f.last(t)
		if rec.Status != domain.PreviewCheckInconclusive || st.State != domain.CheckFailure || !strings.Contains(st.Description, "could not judge") {
			t.Errorf("record = %+v, status = %+v", rec, st)
		}
	})
	t.Run("no room", func(t *testing.T) {
		f := newCheckFixture(t, func(f *checkFixture) {
			f.publish = func() (activities.PreviewPublished, error) {
				return activities.PreviewPublished{ChangeRequest: 7, NoRoom: "no room for a preview on preview within 30m0s"}, nil
			}
		})
		f.run(t, config.PreviewChecksAuto)
		rec, st := f.last(t)
		if rec.Status != domain.PreviewCheckInconclusive || !strings.Contains(rec.Summary, "no room") || st.State != domain.CheckFailure || slices.Contains(f.calls, "await") {
			t.Errorf("record = %+v, status = %+v, calls = %v", rec, st, f.calls)
		}
	})
}

// A provider that refuses the commit status does not stop the check.
func TestPreviewCheckWithoutCommitStatuses(t *testing.T) {
	f := newCheckFixture(t, func(f *checkFixture) {
		f.statusErr = temporal.NewNonRetryableApplicationError("not supported by the git provider", "unsupported", errors.New("x"))
	})
	f.run(t, config.PreviewChecksAuto)
	if rec, _ := f.last(t); rec.Status != domain.PreviewCheckPassed {
		t.Errorf("record = %+v; want the check to pass without statuses", rec)
	}
}

// D151: with previewChecks: human, nothing is deployed until a person
// approves; approving runs the check, rejecting ends it unchecked.
func TestPreviewCheckHumanGate(t *testing.T) {
	decide := func(f *checkFixture, d HumanDecision) {
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(HumanDecisionSignal, d) }, time.Hour)
	}
	t.Run("approved", func(t *testing.T) {
		f := newCheckFixture(t)
		decide(f, HumanDecision{StepRunID: "sr-approve", Approved: true, By: "mihai"})
		f.run(t, config.PreviewChecksHuman)
		want := []string{"start check", "status pending", "gate", "close approved", "record running", "step ci", "ci", "step preview", "publish", "await",
			"verify", "remove", "finish preview", "record passed", "status success"}
		if !slices.Equal(f.calls, want) {
			t.Errorf("calls = %v\nwant    %v", f.calls, want)
		}
		if first := f.statuses[0]; first.State != domain.CheckPending || !strings.Contains(first.Description, "person") {
			t.Errorf("first status = %+v; want pending, saying a person decides", first)
		}
		if len(f.closed) != 1 || f.closed[0].By != "mihai" {
			t.Errorf("gate closed %+v", f.closed)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		f := newCheckFixture(t)
		decide(f, HumanDecision{StepRunID: "sr-approve", By: "mihai", Comment: "not this one"})
		f.run(t, config.PreviewChecksHuman)
		rec, st := f.last(t)
		if rec.Status != domain.PreviewCheckRejected || !strings.Contains(rec.Summary, "rejected by mihai: not this one") || st.State != domain.CheckFailure {
			t.Errorf("record = %+v, status = %+v", rec, st)
		}
		if slices.Contains(f.calls, "publish") || slices.Contains(f.calls, "ci") {
			t.Errorf("a rejected check ran: %v", f.calls)
		}
	})
	t.Run("a decision for another gate is ignored", func(t *testing.T) {
		f := newCheckFixture(t)
		decide(f, HumanDecision{StepRunID: "another", Approved: true, By: "mihai"})
		f.run(t, config.PreviewChecksHuman)
		rec, _ := f.last(t)
		if rec.Status != domain.PreviewCheckCanceled || !strings.Contains(rec.Summary, "no human decision") || slices.Contains(f.calls, "publish") {
			t.Errorf("record = %+v, calls = %v", rec, f.calls)
		}
	})
	t.Run("auto mode opens no gate", func(t *testing.T) {
		f := newCheckFixture(t)
		f.run(t, config.PreviewChecksAuto)
		if slices.Contains(f.calls, "gate") {
			t.Errorf("calls = %v", f.calls)
		}
	})
}

// D151: a newer head cancels the check of the older one. The preview it
// published is still removed, and the run and the commit status end.
func TestPreviewCheckSupersededRemovesItsPreview(t *testing.T) {
	f := newCheckFixture(t, func(f *checkFixture) { f.verifyDelay = time.Hour })
	f.env.RegisterDelayedCallback(f.env.CancelWorkflow, 30*time.Minute)
	f.env.ExecuteWorkflow(PreviewCheck, previewCheckInput(config.PreviewChecksAuto))
	if !f.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if !slices.Contains(f.calls, "remove") {
		t.Errorf("a superseded check left its preview: %v", f.calls)
	}
	rec, st := f.last(t)
	if rec.Status != domain.PreviewCheckCanceled || st.State != domain.CheckFailure || !strings.Contains(st.Description, "ended early") {
		t.Errorf("record = %+v, status = %+v", rec, st)
	}
}

// Recorded histories (record_test.go) keep replaying as the workflow changes
// (invariant 3).
func TestPreviewCheckReplaysRecordedHistories(t *testing.T) {
	for _, f := range []string{"preview_check_passed.json", "preview_check_failed.json", "preview_check_human_approved.json"} {
		t.Run(f, func(t *testing.T) {
			r := worker.NewWorkflowReplayer()
			r.RegisterWorkflow(PreviewCheck)
			if err := r.ReplayWorkflowHistoryFromJSONFile(nil, "testdata/"+f); err != nil {
				t.Fatalf("replay %s: %v", f, err)
			}
		})
	}
}
