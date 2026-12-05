//go:build record

// Records VerifyRun histories (M20, D249) for the replay tests. It needs a
// Temporal dev server; see record_test.go.
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordVerifyRunHistories
package workflow

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// verifyStub answers for VerifyRun's Activities. prepareErr makes the run
// end before its session; outcome is what filing the findings decided.
type verifyStub struct {
	prepareErr error
	outcome    activities.VerifyOutcome
}

func (s *verifyStub) PrepareVerifySession(context.Context, activities.VerifyRunInput) (activities.VerifySession, error) {
	if s.prepareErr != nil {
		return activities.VerifySession{}, s.prepareErr
	}
	return verifySessionFixture, nil
}

func (s *verifyStub) EnsureVerifierImage(context.Context, activities.VerifySession) (string, error) {
	return "registry/verifiers/acme/web@sha256:abc", nil
}

func (s *verifyStub) LaunchAgentPod(context.Context, activities.IssueRunInput, activities.StartRunResult) (activities.AgentPod, error) {
	return activities.AgentPod{Name: "verify-pod", IP: "10.0.0.9"}, nil
}

func (s *verifyStub) RunAgentSession(context.Context, activities.IssueRunInput, activities.StartRunResult, activities.AgentPod) (activities.SessionResult, error) {
	return activities.SessionResult{Status: "succeeded", Result: `{"journeys":[],"findings":[],"uncovered":[],"summary":"ok"}`}, nil
}

func (s *verifyStub) DeleteAgentPod(context.Context, string) error { return nil }

func (s *verifyStub) FinishStep(context.Context, activities.StepEnd) error { return nil }

func (s *verifyStub) FileVerifyFindings(context.Context, activities.VerifyFilingRequest) (activities.VerifyOutcome, error) {
	return s.outcome, nil
}

func (s *verifyStub) FinishVerifyRun(context.Context, activities.VerifyFinish) error { return nil }

func TestRecordVerifyRunHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, tc := range []struct {
		file string
		stub *verifyStub
		want domain.VerifyRunStatus
	}{
		{"verify_run_passed.json", &verifyStub{outcome: activities.VerifyOutcome{Status: domain.VerifyPassed, Summary: "ok"}}, domain.VerifyPassed},
		{"verify_run_failed_filed.json", &verifyStub{outcome: activities.VerifyOutcome{Status: domain.VerifyFailed, Summary: "the cover overlaps the title",
			Report: []byte(`{"journeys":[],"findings":[],"uncovered":[],"summary":"x"}`)}}, domain.VerifyFailed},
		{"verify_run_error.json", &verifyStub{prepareErr: temporal.NewNonRetryableApplicationError("target gone", "config", nil)}, domain.VerifyError},
	} {
		t.Run(tc.file, func(t *testing.T) {
			queue := fmt.Sprintf("record-verify-%d", time.Now().UnixNano())
			w := worker.New(c, queue, worker.Options{})
			w.RegisterWorkflow(VerifyRun)
			w.RegisterActivity(tc.stub)
			if err := w.Start(); err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			run, err := c.ExecuteWorkflow(t.Context(), client.StartWorkflowOptions{ID: "verify/" + tc.file + "-" + queue, TaskQueue: queue},
				VerifyRun, verifyInput)
			if err != nil {
				t.Fatal(err)
			}
			var out VerifyRunResult
			if err := run.Get(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Status != tc.want {
				t.Fatalf("result = %+v, want status %s", out, tc.want)
			}
			writeHistory(t, c, run, tc.file)
		})
	}
}
