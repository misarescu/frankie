package workflow

import (
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

const testBreakdown = `{"summary":"search in two steps","items":[{"id":"s1","type":"story","title":"Search","body":"Find books."},{"id":"t1","type":"task","title":"Index titles","body":"Index.","parent":"s1"}]}`

// delegateSnapshot is what the built-in delegate workflow runs: its lead step,
// the built-in planner role, and the action that proposes the breakdown.
func delegateSnapshot(t *testing.T) snapshot.Snapshot {
	t.Helper()
	w, err := workflows.Get("delegate")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Snapshot{Workflow: w, Roles: rs, Source: "built-in", BaseSHA: "base"}
}

// M21 (D274): a lead step reads the code and returns a breakdown, plan.propose
// records it and the run ends delegated, with no change request, no gate and no
// push.
func TestInterpretDelegates(t *testing.T) {
	f := newInterpretFixture(t, func(f *interpretFixture) { f.breakdown = testBreakdown })
	snap := delegateSnapshot(t)
	if err := CheckSupported(snap.Workflow); err != nil {
		t.Fatalf("the delegate workflow is not supported: %v", err)
	}
	out := f.run(t, snap)
	if !out.Succeeded || !out.Delegated || out.ChangeRequestURL != "" || out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if got := f.stepIDs(); got != "lead/1 delegate/1" {
		t.Errorf("steps = %s", got)
	}
	if len(f.proposed) != 1 || f.proposed[0].Result != testBreakdown || f.proposed[0].RunID != testRun.RunID || f.proposed[0].StepRunID != "sr-delegate-1" {
		t.Errorf("proposed = %+v", f.proposed)
	}
	if f.finished == nil || !f.finished.Delegated || !f.finished.Succeeded {
		t.Errorf("FinishRun = %+v: the run does not end as delegated", f.finished)
	}
	if len(f.sessions) != 1 || f.sessions[0].Step.Contract != config.ContractIssueBreakdown {
		t.Errorf("sessions = %+v, want the lead's alone, read-only", f.sessions)
	}
	if len(f.gates) != 0 || len(f.guarded) != 0 || len(f.opens) != 0 {
		t.Errorf("a delegating run ran gates %d, guards %d, change requests %d", len(f.gates), len(f.guarded), len(f.opens))
	}
}

// M21 (D274): an issue that cannot be delegated is refused before the lead
// spends anything, and a result that is not a breakdown fails the run; neither
// leaves the issue delegated.
func TestInterpretDelegateRefusals(t *testing.T) {
	t.Run("a refused issue", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.refusal = "a bug is not delegated: it is fixed in one change request" })
		out := f.run(t, delegateSnapshot(t))
		if out.Succeeded || out.Delegated || !strings.Contains(out.Reason, "a bug is not delegated") {
			t.Fatalf("result = %+v", out)
		}
		if len(f.sessions) != 0 || len(f.proposed) != 0 {
			t.Errorf("a refused issue ran %d sessions and proposed %d plans", len(f.sessions), len(f.proposed))
		}
	})
	t.Run("a result that is not a breakdown", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) {
			f.breakdown, f.proposeReason = `{"items":[]}`, "the lead's result is not an issue breakdown: no items"
		})
		out := f.run(t, delegateSnapshot(t))
		if out.Succeeded || out.Delegated || !strings.Contains(out.Reason, "step delegate: the lead's result is not an issue breakdown") {
			t.Fatalf("result = %+v", out)
		}
		if f.finished.Delegated {
			t.Errorf("FinishRun = %+v: a failed proposal is not a delegation", f.finished)
		}
	})
	t.Run("a lead session that failed", func(t *testing.T) {
		f := newInterpretFixture(t, func(f *interpretFixture) { f.sessionStatus = "failed" })
		out := f.run(t, delegateSnapshot(t))
		if out.Succeeded || out.Delegated || len(f.proposed) != 0 {
			t.Fatalf("result = %+v, proposed %v", out, f.proposed)
		}
	})
}
