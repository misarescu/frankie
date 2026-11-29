package activities

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// flagStep is step i of the rollout the fixture started.
func (f *rolloutFixture) flagStep(in FlagRolloutInput, started FlagRolloutStarted, i int) FlagStep {
	return FlagStep{FlagID: in.FlagID, RunID: started.RunID, Repo: in.Repo, Stage: in.Stage, Index: i, ExpiresAt: time.Now().Add(time.Hour)}
}

func (f *rolloutFixture) openStep(t *testing.T, s FlagStep) string {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.OpenFlagStep, s)
	var id string
	if err != nil || v.Get(&id) != nil {
		t.Fatalf("OpenFlagStep: %v", err)
	}
	return id
}

// M13, D161: a step that asks for a person is a human gate of the flag's run,
// in the approvals inbox under the flag's name, and says what approving does.
func TestOpenFlagStepOpensAGate(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	s := f.flagStep(in, started, 2) // percentage 25
	id := f.openStep(t, s)
	if again := f.openStep(t, s); again != id {
		t.Errorf("retry opened %s, want %s", again, id)
	}

	pending, err := f.a.Store.ListPendingApprovals(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	p := pending[0]
	if p.StepRunID.String() != id || p.StepID != "percentage-25" || p.IssueKey != "flag-new-ui" || p.FlagProject != "gc" ||
		p.CommitSHA != relSHA || p.TemporalWorkflowID != "default-test-workflow-id" || p.RunID.String() != started.RunID {
		t.Errorf("pending approval = %+v", p)
	}
	for _, want := range []string{"Roll flag `new-ui` out to 25% of users", f.issue.Key, "Add search", "released in ccccccc",
		"shown to nobody now", "25% of all users, besides the internal users and the test pool", "resume it from the project's Flags page"} {
		if !strings.Contains(p.Reason, want) {
			t.Errorf("reason lacks %q:\n%s", want, p.Reason)
		}
	}
	steps, err := f.a.Store.ListStepRuns(t.Context(), uuid.MustParse(started.RunID))
	if err != nil || len(steps) != 1 || steps[0].Kind != domain.StepGate || steps[0].Status != domain.ExecRunning {
		t.Errorf("steps = %+v, %v; want one running gate", steps, err)
	}
}

// A step that needs no person is recorded as an action, with no approval.
func TestOpenFlagStepWithoutAGate(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	id := f.openStep(t, f.flagStep(in, started, 1)) // test-pool, gate: none

	if pending, _ := f.a.Store.ListPendingApprovals(t.Context()); len(pending) != 0 {
		t.Errorf("pending = %+v, want none", pending)
	}
	steps, err := f.a.Store.ListStepRuns(t.Context(), uuid.MustParse(started.RunID))
	if err != nil || len(steps) != 1 || steps[0].ID.String() != id || steps[0].StepID != "test-pool" || steps[0].Kind != domain.StepAction {
		t.Errorf("steps = %+v, %v", steps, err)
	}

	bad := f.flagStep(in, started, 9)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.OpenFlagStep, bad); err == nil {
		t.Error("a step out of range was opened")
	}
}

// The gate's wording follows where the flag stands now.
func TestFlagGateReasonStates(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	if _, err := f.a.Store.SetFlagState(t.Context(), uuid.MustParse(in.FlagID), domain.RolloutTestPool, 0); err != nil {
		t.Fatal(err)
	}
	f.openStep(t, f.flagStep(in, started, 3)) // full
	pending, _ := f.a.Store.ListPendingApprovals(t.Context())
	if len(pending) != 1 || !strings.Contains(pending[0].Reason, "Roll flag `new-ui` out to everyone") ||
		!strings.Contains(pending[0].Reason, "shown to the internal users and the test pool now") {
		t.Errorf("reason = %+v", pending)
	}
}
