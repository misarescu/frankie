package activities

import (
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// M13, D161: recording a step moves the flag to the step's state and ends the
// step; the last step starts the flag's cleanup clock.
func TestRecordFlagStep(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	flagID := uuid.MustParse(in.FlagID)
	ctx := t.Context()
	record := func(i int) FlagStep {
		t.Helper()
		s := f.flagStep(in, started, i)
		s.StepRunID = f.openStep(t, s)
		for range 2 { // a retry is harmless
			if _, err := activityEnv(f.a).ExecuteActivity(f.a.RecordFlagStep, s); err != nil {
				t.Fatalf("RecordFlagStep %d: %v", i, err)
			}
		}
		return s
	}

	s := record(1) // test-pool, no gate
	fl, _ := f.a.Store.GetFlagByID(ctx, flagID)
	if fl.State != domain.RolloutTestPool || fl.AtFullSince != nil {
		t.Errorf("flag after test-pool = %+v", fl)
	}
	step, err := f.a.Store.GetStepRun(ctx, uuid.MustParse(s.StepRunID))
	if err != nil || step.Status != domain.ExecSucceeded {
		t.Errorf("step = %+v, %v; want succeeded", step, err)
	}

	record(2) // percentage 25
	if fl, _ = f.a.Store.GetFlagByID(ctx, flagID); fl.State != domain.RolloutPercentage || fl.Percentage != 25 {
		t.Errorf("flag after 25%% = %+v", fl)
	}
	record(3) // full
	if fl, _ = f.a.Store.GetFlagByID(ctx, flagID); fl.State != domain.RolloutFull || fl.Percentage != 0 || fl.AtFullSince == nil {
		t.Errorf("flag after full = %+v, want full with its cleanup clock started", fl)
	}
}

// A gate keeps the decision it recorded when the step is recorded.
func TestRecordFlagStepKeepsTheGatesDecision(t *testing.T) {
	f := newRolloutFixture(t)
	in, started := f.startRun(t)
	s := f.flagStep(in, started, 0)
	s.StepRunID = f.openStep(t, s)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.CloseHumanGate, HumanGateClose{StepRunID: s.StepRunID, Status: domain.ApprovalApproved, By: "mihai"}); err != nil {
		t.Fatal(err)
	}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.RecordFlagStep, s); err != nil {
		t.Fatalf("RecordFlagStep: %v", err)
	}
	step, err := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(s.StepRunID))
	if err != nil || step.Status != domain.ExecSucceeded {
		t.Errorf("gate step = %+v, %v", step, err)
	}
	if fl, _ := f.a.Store.GetFlagByID(t.Context(), uuid.MustParse(in.FlagID)); fl.State != domain.RolloutInternal {
		t.Errorf("flag = %+v, want internal", fl)
	}
}
