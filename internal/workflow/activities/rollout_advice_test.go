package activities

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// adviceFor asks whether step i of the rollout the fixture started is advised.
func (f *rolloutFixture) adviceFor(t *testing.T, i int) RolloutAdvicePlan {
	t.Helper()
	in, started := f.startRun(t)
	v, err := activityEnv(f.a).ExecuteActivity(f.a.PlanRolloutAdvice, f.flagStep(in, started, i))
	if err != nil {
		t.Fatalf("PlanRolloutAdvice: %v", err)
	}
	var plan RolloutAdvicePlan
	if err := v.Get(&plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

// M17, D212: with release.agent on at the release's commit, a step with a human
// gate is advised, in the release's repository, naming the flag, the stage and
// the step.
func TestPlanRolloutAdviceWithTheReleaseAgent(t *testing.T) {
	f := newRolloutFixtureWith(t, rolloutStagesYAML+"release: {agent: true}\n")
	plan := f.adviceFor(t, 2) // percentage 25
	r := plan.Request
	if !plan.Advise || r.ReleaseID != f.plan.ReleaseID || r.Repo != relRepo || r.SHA != relSHA || r.Step != ReleaseStepAdvice ||
		r.Advice == nil || r.Advice.Flag != "new-ui" || r.Advice.Stage != "rollout" || r.Advice.Step != (config.RolloutStep{Name: "percentage", Percentage: 25}) {
		t.Errorf("plan = %+v", plan)
	}
}

// Without release.agent, and for a step with no gate, nothing is advised.
func TestPlanRolloutAdviceNeedsTheAgentAndAGate(t *testing.T) {
	if plan := newRolloutFixture(t).adviceFor(t, 0); plan.Advise {
		t.Errorf("a project without the release agent is advised: %+v", plan)
	}
	f := newRolloutFixtureWith(t, rolloutStagesYAML+"release: {agent: true}\n")
	if plan := f.adviceFor(t, 1); plan.Advise { // test-pool, gate: none
		t.Errorf("a step without a gate is advised: %+v", plan)
	}
}

// A flag no release introduced has no release agent to ask.
func TestPlanRolloutAdviceNeedsARelease(t *testing.T) {
	f := newRolloutFixtureWith(t, rolloutStagesYAML+"release: {agent: true}\n")
	in, started := f.startRun(t)
	if _, err := f.a.Store.Pool().Exec(t.Context(), `UPDATE flags SET release_id = NULL WHERE id = $1`, uuid.MustParse(in.FlagID)); err != nil {
		t.Fatal(err)
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.PlanRolloutAdvice, f.flagStep(in, started, 0))
	var plan RolloutAdvicePlan
	if err != nil || v.Get(&plan) != nil || plan.Advise {
		t.Errorf("plan = %+v, %v; want none", plan, err)
	}
}

// The task names the flag, the stage, the step and what to read and record.
func TestAdviceTask(t *testing.T) {
	task := adviceTask(domain.Release{SHA: relSHA, Repo: relRepo}, relRepo, relSHA,
		RolloutAdviceTarget{Flag: "new-ui", Stage: "rollout", Step: config.RolloutStep{Name: "percentage", Percentage: 25}}, nil)
	for _, want := range []string{"flag `new-ui` goes to 25% of users", "Flag: new-ui", "Rollout stage: rollout", "Step: percentage-25",
		"`flag_rollout_status`", "`stage_status`", "`release_status`", "`propose_rollout_step` exactly once, with flag `new-ui`, step `percentage-25`",
		"`advance` or `hold`", "commit " + relSHA + " of " + relRepo} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q:\n%s", want, task)
		}
	}
}

// finish ends a step the way the workflow does.
func (f *releaseFixture) finish(t *testing.T, end StepEnd) {
	t.Helper()
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishStep, end); err != nil {
		t.Fatalf("FinishStep: %v", err)
	}
}

// A rollout step's advice session is a step of the release's run, named for the
// flag and the step. A retry of its preparation gets the same step, and once it
// finished, the step's next gate (a resumed rollout opens it again) gets
// another attempt.
func TestPrepareAdviceSession(t *testing.T) {
	f := newReleaseFixture(t, agentOn+"flags: {enabled: true}\n")
	plan := f.prepare(t)
	target := RolloutAdviceTarget{Flag: "new-ui", Stage: "rollout", Step: config.RolloutStep{Name: "internal"}}
	req := ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, BaseBranch: "main", Step: ReleaseStepAdvice, Advice: &target}
	id := AdviceStepID(target)
	if id != "advice-new-ui-internal" {
		t.Errorf("step id = %s", id)
	}

	s := f.session(t, req)
	if s.Run.Step.StepID != id || s.Run.Step.Contract != config.ContractRolloutAdvice || !s.Run.Step.FactoryDriver || s.Run.Branch != "agent/release-ccccccc/"+id ||
		!strings.Contains(s.Issue.Spec, "`propose_rollout_step` exactly once") || !strings.HasSuffix(releasePrompt(s.Issue, s.Run.Step.Contract), "your final message is not read.") ||
		strings.Contains(s.Run.Step.SystemPrompt, "JSON Schema") || !strings.Contains(s.Run.Step.SystemPrompt, "Your final message is not read") {
		t.Fatalf("advice session = %+v\n%s", s.Run.Step, s.Issue.Spec)
	}
	if again := f.session(t, req); again.Run.StepRunID != s.Run.StepRunID {
		t.Errorf("a retry made step %s, want %s", again.Run.StepRunID, s.Run.StepRunID)
	}

	f.finish(t, StepEnd{StepRunID: s.Run.StepRunID, Canceled: true})
	st, err := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(s.Run.StepRunID))
	if err != nil || st.Status != domain.ExecCanceled {
		t.Errorf("finished step = %+v, %v; want canceled", st, err)
	}
	if next := f.session(t, req); next.Run.StepRunID == s.Run.StepRunID {
		t.Error("the step of a finished session was used again")
	}

	for _, bad := range []ReleaseAgentRequest{
		{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, Step: ReleaseStepAdvice}, // no step to advise
	} {
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.PrepareReleaseSession, bad); err == nil {
			t.Errorf("%+v was prepared", bad)
		}
	}
}

// The advice sessions of a rollout are no part of what the release prepared: a
// failed or canceled one does not fail the release's run.
func TestFinishReleaseRunIgnoresAdvice(t *testing.T) {
	f := newReleaseFixture(t, agentOn+"flags: {enabled: true}\n")
	plan := f.prepare(t)
	target := RolloutAdviceTarget{Flag: "new-ui", Stage: "rollout", Step: config.RolloutStep{Name: "internal"}}
	notes := f.session(t, ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, BaseBranch: "main", Step: ReleaseStepNotes})
	advice := f.session(t, ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, BaseBranch: "main", Step: ReleaseStepAdvice, Advice: &target})
	f.finish(t, StepEnd{StepRunID: notes.Run.StepRunID, Succeeded: true})
	f.finish(t, StepEnd{StepRunID: advice.Run.StepRunID})
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishReleaseRun, plan.ReleaseID); err != nil {
		t.Fatal(err)
	}
	runs, err := f.a.Store.ListReleaseRuns(t.Context(), uuid.MustParse(plan.ReleaseID))
	if err != nil || len(runs) != 1 || runs[0].Status != domain.ExecSucceeded {
		t.Errorf("runs = %+v, %v; want the run succeeded", runs, err)
	}
}
