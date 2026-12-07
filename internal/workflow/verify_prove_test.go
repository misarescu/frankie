package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow/activities"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

func verifyMapSnapshot(t *testing.T, name string) snapshot.Snapshot {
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

// proveFx answers verify.prove's Activities and the Verify run it starts as a
// child: proofs says what the n-th proof run's report held.
type proveFx struct {
	*interpretFixture
	mu       sync.Mutex
	started  []string // the branch each proof run was asked for
	children []activities.VerifyRunInput
	judged   []string
	// startErr fails making the run; childErr fails the child workflow;
	// verdict decides the n-th proof (from 1).
	startErr error
	childErr error
	verdict  func(n int) activities.VerifyProof
	finished []activities.VerifyFinish
}

func newProveFx(t *testing.T) *proveFx {
	t.Helper()
	p := &proveFx{interpretFixture: newInterpretFixture(t)}
	a := &activities.Activities{}
	p.env.RegisterWorkflow(VerifyRun)
	p.env.OnActivity(a.StartVerifyProof, mock.Anything, mock.Anything, mock.Anything).Return(func(_ context.Context, _ activities.IssueRunInput, branch string) (activities.VerifyRunInput, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.startErr != nil {
			return activities.VerifyRunInput{}, p.startErr
		}
		p.started = append(p.started, branch)
		n := len(p.started)
		return activities.VerifyRunInput{VerifyRunID: "vr-" + string(rune('0'+n)), ProjectID: "p", Target: "staging", Trigger: domain.VerifyTriggerProve, Ref: branch, MaxJourneys: 1, BudgetCapUSD: 1}, nil
	})
	p.env.OnWorkflow(VerifyRun, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in activities.VerifyRunInput) (VerifyRunResult, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.children = append(p.children, in)
		if p.childErr != nil {
			return VerifyRunResult{}, p.childErr
		}
		return VerifyRunResult{Status: domain.VerifyPassed}, nil
	})
	p.env.OnActivity(a.JudgeVerifyProof, mock.Anything, mock.Anything).Return(func(_ context.Context, id string) (activities.VerifyProof, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.judged = append(p.judged, id)
		if p.verdict != nil {
			return p.verdict(len(p.judged)), nil
		}
		return activities.VerifyProof{Passed: true, Summary: "journey passed"}, nil
	})
	p.env.OnActivity(a.FinishVerifyRun, mock.Anything, mock.Anything).Return(func(_ context.Context, in activities.VerifyFinish) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.finished = append(p.finished, in)
		return nil
	})
	return p
}

// M20, D251: verify-map writes the map, proves it with a Verify run on the
// issue's branch, is read by a reviewer, opens its change request and merges
// through the queue; the proof run is the child workflow of the branch's own
// commit, not the base branch's map.
func TestInterpretVerifyMapProves_M20(t *testing.T) {
	for _, name := range []string{"verify-map", "verify-maintain"} {
		t.Run(name, func(t *testing.T) {
			f := newProveFx(t)
			out := f.run(t, verifyMapSnapshot(t, name))
			if !out.Succeeded || !out.Merged {
				t.Fatalf("result = %+v", out)
			}
			if got := f.stepIDs(); got != "implement/1 checks/1 prove/1 code-reviewer/1 review/1 open-change-request/1 merge/1" {
				t.Errorf("steps = %s", got)
			}
			if !slices.Equal(f.started, []string{testRun.Branch}) || len(f.children) != 1 || f.children[0].Ref != testRun.Branch || f.children[0].MaxJourneys != 1 {
				t.Errorf("proof started on %v, children %+v", f.started, f.children)
			}
			if !f.ended["sr-prove-1"] {
				t.Error("the prove step did not end as succeeded")
			}
			if len(f.sessions) != 2 || f.sessions[0].Step.Role != "verify-mapper" {
				t.Errorf("sessions = %+v, want the mapper and then the reviewer", f.sessions)
			}
		})
	}
}

// When no journey passed, the map goes back to the mapper with what the
// verifier saw, and the proof runs again on what it writes next.
func TestInterpretVerifyMapLoopsBack_M20(t *testing.T) {
	f := newProveFx(t)
	f.verdict = func(n int) activities.VerifyProof {
		if n == 1 {
			return activities.VerifyProof{Summary: "no journey of the map passed", Feedback: "the map says Log in, the page says Sign in"}
		}
		return activities.VerifyProof{Passed: true, Summary: "journey passed"}
	}
	out := f.run(t, verifyMapSnapshot(t, "verify-map"))
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "implement/1 checks/1 prove/1 implement/2 checks/2 prove/2 code-reviewer/1 review/1 open-change-request/1 merge/1" {
		t.Errorf("steps = %s", got)
	}
	if len(f.started) != 2 || len(f.children) != 2 {
		t.Errorf("proof runs = %v, children %d", f.started, len(f.children))
	}
	if len(f.sessions) < 2 || !strings.Contains(f.sessions[1].Step.Feedback, "the map says Log in, the page says Sign in") {
		t.Errorf("the mapper's second session = %+v, want the verifier's notes as feedback", f.sessions)
	}
	if !slices.Equal(f.loops, []string{"prove=1"}) || f.ended["sr-prove-1"] || !f.ended["sr-prove-2"] {
		t.Errorf("loops = %v, ended = %v", f.loops, f.ended)
	}
}

// A map that never gets followed stops after the step's loops: the run fails
// and nothing opens a change request.
func TestInterpretVerifyMapGivesUp_M20(t *testing.T) {
	f := newProveFx(t)
	f.verdict = func(int) activities.VerifyProof {
		return activities.VerifyProof{Summary: "no journey of the map passed", Feedback: "notes"}
	}
	out := f.run(t, verifyMapSnapshot(t, "verify-map"))
	if out.Succeeded || !strings.Contains(out.Reason, "step prove: the proof run: no journey of the map passed (sent back to implement 2 times, the limit)") {
		t.Fatalf("result = %+v", out)
	}
	if len(f.started) != 3 || len(f.opens) != 0 || len(f.enqueued) != 0 {
		t.Errorf("proof runs %d, change requests %d, enqueued %d", len(f.started), len(f.opens), len(f.enqueued))
	}
}

// What is not the map's fault ends the run without sending the map back: a run
// Frankie could not make, a proof that ended in error, a child that failed.
func TestInterpretVerifyMapInfrastructure_M20(t *testing.T) {
	t.Run("the proof cannot start", func(t *testing.T) {
		f := newProveFx(t)
		f.startErr = temporal.NewNonRetryableApplicationError("the project has no verify target that allows runs on demand", "config", nil)
		out := f.run(t, verifyMapSnapshot(t, "verify-map"))
		if out.Succeeded || !strings.Contains(out.Reason, "the proof run could not start") || len(f.children) != 0 || f.ended["sr-prove-1"] {
			t.Errorf("result = %+v, children %d", out, len(f.children))
		}
	})
	t.Run("the proof ended in error", func(t *testing.T) {
		f := newProveFx(t)
		f.verdict = func(int) activities.VerifyProof {
			return activities.VerifyProof{Error: true, Summary: "the proof run ended in error: the pod never started"}
		}
		out := f.run(t, verifyMapSnapshot(t, "verify-map"))
		if out.Succeeded || !strings.Contains(out.Reason, "the pod never started") || len(f.started) != 1 || len(f.loops) != 0 {
			t.Errorf("result = %+v, proofs %d, loops %v", out, len(f.started), f.loops)
		}
	})
	t.Run("the child workflow fails", func(t *testing.T) {
		f := newProveFx(t)
		f.childErr = errors.New("workflow failed")
		out := f.run(t, verifyMapSnapshot(t, "verify-map"))
		if out.Succeeded || !strings.Contains(out.Reason, "the proof run did not finish") {
			t.Fatalf("result = %+v", out)
		}
		if len(f.finished) != 1 || f.finished[0].VerifyRunID != "vr-1" || f.finished[0].Status != domain.VerifyError {
			t.Errorf("the run was not ended, so its target would stay busy: %+v", f.finished)
		}
	})
}

// verify.prove needs a pushed map to prove.
func TestInterpretVerifyMapNeedsAPush_M20(t *testing.T) {
	f := newProveFx(t)
	f.push = func(int) bool { return false }
	out := f.run(t, verifyMapSnapshot(t, "verify-map"))
	// A mapper that pushed nothing ends the run with its answer (D285, frk-13).
	if !out.Succeeded || len(f.started) != 0 {
		t.Errorf("result = %+v, proofs %d", out, len(f.started))
	}
}
