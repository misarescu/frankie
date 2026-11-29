package activities

import (
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/drivers"
)

// M13, D161: the wait for a promoted step asks the driver until the stage
// serves it, fails when the driver says it will not, and ends at the stage's
// readyTimeout.
func TestAwaitFlag(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	s := f.flagStep(in, started, 0)
	s.StepRunID = f.openStep(t, s)
	s.Stage.ReadyTimeout = 100 * time.Millisecond
	await := func() StageStatus {
		t.Helper()
		v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitFlag, s)
		if err != nil {
			t.Fatalf("AwaitFlag: %v", err)
		}
		var st StageStatus
		if err := v.Get(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	if st := await(); !st.Ready {
		t.Errorf("a stage that serves the flag = %+v, want ready", st)
	}
	if calls := f.flagdCalls("status"); len(calls) != 1 || calls[0].Request.Deployment.ID.String() != s.StepRunID {
		t.Errorf("status calls = %+v, want one for the step's deployment", calls)
	}

	f.flagd.SetPhase(drivers.PhaseProgressing, `flag new-ui is served at "old"`)
	if st := await(); st.Ready || !strings.Contains(st.Reason, "rollout did not run ccccccc within 100ms") || !strings.Contains(st.Reason, `served at "old"`) {
		t.Errorf("a stage that never serves it = %+v", st)
	}
	f.flagd.SetPhase(drivers.PhaseFailed, "flagd rejected the file")
	if st := await(); st.Ready || !strings.Contains(st.Reason, "rollout failed: flagd rejected the file") {
		t.Errorf("a stage that fails = %+v", st)
	}
}
