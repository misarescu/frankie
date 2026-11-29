package activities

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
)

// flagdCalls are the fake driver's calls of one operation.
func (f *rolloutFixture) flagdCalls(op string) []driverstest.Call {
	var out []driverstest.Call
	for _, c := range f.flagd.Calls() {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

// M13, D161: promoting a step asks the stage's driver to move the flag, as a
// deployment whose ID is the step run's, of the release that introduced it.
func TestPromoteFlag(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	s := f.flagStep(in, started, 2) // percentage 25
	s.StepRunID = f.openStep(t, s)

	v, err := activityEnv(f.a).ExecuteActivity(f.a.PromoteFlag, s)
	if err != nil {
		t.Fatalf("PromoteFlag: %v", err)
	}
	var state json.RawMessage
	if err := v.Get(&state); err != nil || !strings.Contains(string(state), `"step":"percentage"`) {
		t.Errorf("state = %s, %v; want what the driver returned", state, err)
	}
	calls := f.flagdCalls(driverstest.OpPromote)
	if len(calls) != 1 {
		t.Fatalf("promotions = %+v", calls)
	}
	c := calls[0]
	rel := f.release(t, f.plan.ReleaseID)
	if c.Step != (drivers.RolloutStep{Name: "percentage", Percentage: 25, Flag: "new-ui"}) {
		t.Errorf("step = %+v", c.Step)
	}
	if c.Request.Deployment.ID.String() != s.StepRunID || string(c.Request.Deployment.State) != "{}" {
		t.Errorf("deployment = %+v, want the step run's ID and no state yet", c.Request.Deployment)
	}
	if c.Request.Subject.Repo != relRepo || c.Request.Subject.SHA != relSHA || c.Request.Subject.ReleaseID != rel.ID || len(c.Request.Subject.Flags) != 0 {
		t.Errorf("subject = %+v", c.Request.Subject)
	}
	if c.Request.Stage.Name != "rollout" {
		t.Errorf("stage = %+v", c.Request.Stage)
	}

	// The state the driver returned goes back to it on the next call of the step.
	s.DriverState = state
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.RollbackFlag, s); err != nil {
		t.Fatalf("RollbackFlag: %v", err)
	}
	rb := f.flagdCalls(driverstest.OpRollback)
	if len(rb) != 1 || string(rb[0].Request.Deployment.State) != string(state) || rb[0].Request.Deployment.ID.String() != s.StepRunID {
		t.Errorf("rollbacks = %+v, want the step's deployment with the state the promotion returned", rb)
	}
}

// A driver's refusal of the step is final; a failure to reach it is retried.
func TestPromoteFlagDriverErrors(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	s := f.flagStep(in, started, 0)
	s.StepRunID = f.openStep(t, s)

	f.flagd.Errs = map[string]error{driverstest.OpPromote: drivers.ErrInvalidRequest}
	_, err := activityEnv(f.a).ExecuteActivity(f.a.PromoteFlag, s)
	var nonRetryable interface{ NonRetryable() bool }
	if err == nil || !errors.As(err, &nonRetryable) || !nonRetryable.NonRetryable() || !strings.Contains(err.Error(), "promote new-ui on rollout") {
		t.Errorf("a refused promotion = %v, want a non-retryable error naming the flag and the stage", err)
	}

	f.flagd.Errs = map[string]error{driverstest.OpRollback: errors.New("the repository is down")}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.RollbackFlag, s); err == nil || !strings.Contains(err.Error(), "roll back new-ui") {
		t.Errorf("a failed rollback = %v", err)
	}

	bad := s
	bad.Index = 7
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PromoteFlag, bad); err == nil {
		t.Error("a step out of range was promoted")
	}
	bad = s
	bad.StepRunID = "not-an-id"
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PromoteFlag, bad); err == nil {
		t.Error("a promotion without a step run was made")
	}
}
