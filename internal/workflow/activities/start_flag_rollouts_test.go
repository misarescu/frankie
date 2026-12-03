package activities

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// fakeRolloutStarter records the rollouts an Activity starts; running names the
// flags whose workflow already runs.
type fakeRolloutStarter struct {
	started []FlagRolloutInput
	running map[domain.FlagKey]bool
}

func (s *fakeRolloutStarter) StartFlagRollout(_ context.Context, in FlagRolloutInput) error {
	if s.running[in.Key] {
		return ErrRolloutRunning
	}
	s.started = append(s.started, in)
	return nil
}

// rolloutFixture is a release of an issue that ships behind the flag new-ui,
// with a progressive stage, prepared, and a recording starter for rollouts.
type rolloutFixture struct {
	*releaseFixture
	plan    ReleasePlan
	starter *fakeRolloutStarter
}

func newRolloutFixture(t *testing.T) *rolloutFixture {
	t.Helper()
	return newRolloutFixtureWith(t, rolloutStagesYAML)
}

// newRolloutFixtureWith is newRolloutFixture for a project configuration.
func newRolloutFixtureWith(t *testing.T, cfg string) *rolloutFixture {
	t.Helper()
	f := newReleaseFixture(t, cfg)
	f.putFlag(t, "new-ui")
	plan := f.prepare(t)
	if plan.Failed != "" || len(plan.Stages) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	f.a.Rollouts = &fakeRolloutStarter{running: map[domain.FlagKey]bool{}}
	return &rolloutFixture{releaseFixture: f, plan: plan, starter: f.a.Rollouts.(*fakeRolloutStarter)}
}

func (f *rolloutFixture) startRollouts(t *testing.T) []string {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRollouts, StartFlagRolloutsRequest{
		ReleaseID: f.plan.ReleaseID, Repo: relRepo, Flags: f.plan.Flags, Stage: f.plan.Stages[1]})
	if err != nil {
		t.Fatalf("StartFlagRollouts: %v", err)
	}
	var keys []string
	if err := v.Get(&keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func (f *rolloutFixture) flag(t *testing.T) domain.Flag {
	t.Helper()
	fl, err := f.a.Store.GetFlag(t.Context(), mustProjectID(t, f.a.Store), "new-ui")
	if err != nil {
		t.Fatal(err)
	}
	return fl
}

// M13, D161: a release records its flags as off with the stage they were
// introduced at, and starts one rollout per flag, from the first step.
func TestStartFlagRollouts(t *testing.T) {
	f := newRolloutFixture(t)
	if keys := f.startRollouts(t); len(keys) != 1 || keys[0] != "new-ui" {
		t.Fatalf("started = %v, want [new-ui]", keys)
	}
	fl := f.flag(t)
	rel := f.release(t, f.plan.ReleaseID)
	if fl.State != domain.RolloutOff || fl.IssueID != f.issue.ID || fl.ReleaseID == nil || *fl.ReleaseID != rel.ID || fl.HeldReason != "" {
		t.Errorf("flag = %+v, want off, named by the release's issue and introduced by the release", fl)
	}
	stage, found, err := FlagStage(fl)
	if err != nil || !found || stage.Name != "rollout" || !stage.Progressive || len(stage.Steps) != 4 {
		t.Errorf("flag's stage = %+v, %v, %v; want the rollout stage with its four steps", stage, found, err)
	}
	if len(f.starter.started) != 1 {
		t.Fatalf("rollouts = %+v", f.starter.started)
	}
	in := f.starter.started[0]
	if in.FlagID != fl.ID.String() || in.Project != "gc" || in.Key != "new-ui" || in.Repo != relRepo || in.From != 0 || in.By != "" || len(in.Stage.Steps) != 4 {
		t.Errorf("rollout = %+v", in)
	}

	// Retried after the workflow started, it is not an error and starts nothing more.
	f.starter.running["new-ui"] = true
	if keys := f.startRollouts(t); len(keys) != 0 || len(f.starter.started) != 1 {
		t.Errorf("a retry = %v, %+v; want nothing started again", keys, f.starter.started)
	}
	if f.flag(t).ID != fl.ID {
		t.Error("a retry recorded the flag again")
	}
}

// A flag that is held for a person to resume, or further along, or whose
// rollout runs is left alone when a later release names it again, and keeps the
// stage it was introduced at.
func TestStartFlagRolloutsLeavesFlagsAlone(t *testing.T) {
	f := newRolloutFixture(t)
	f.startRollouts(t)
	fl := f.flag(t)
	first := f.starter.started[0]

	later := f.plan.Stages[1]
	later.Steps = later.Steps[:1] // the project changed its steps since
	call := func() []string {
		t.Helper()
		v, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRollouts, StartFlagRolloutsRequest{
			ReleaseID: f.plan.ReleaseID, Repo: relRepo, Flags: f.plan.Flags, Stage: later})
		if err != nil {
			t.Fatalf("StartFlagRollouts: %v", err)
		}
		var keys []string
		_ = v.Get(&keys)
		return keys
	}

	// Still off and not held: started again, from the stage it was introduced at.
	if keys := call(); len(keys) != 1 || len(f.starter.started) != 2 || len(f.starter.started[1].Stage.Steps) != len(first.Stage.Steps) {
		t.Fatalf("an off flag = %v, %+v; want a start with its own stage", keys, f.starter.started)
	}
	if _, err := f.a.Store.HoldFlag(t.Context(), fl.ID, "step internal: rejected by mihai"); err != nil {
		t.Fatal(err)
	}
	if keys := call(); len(keys) != 0 || len(f.starter.started) != 2 {
		t.Errorf("a held flag was started: %v", keys)
	}
	if _, err := f.a.Store.SetFlagState(t.Context(), fl.ID, domain.RolloutTestPool, 0); err != nil {
		t.Fatal(err)
	}
	if keys := call(); len(keys) != 0 || len(f.starter.started) != 2 {
		t.Errorf("a flag at the test pool was started: %v", keys)
	}
}

// Without a Temporal client the flags are recorded and nothing starts; a flag
// no issue of the release names is a mistake of the plan.
func TestStartFlagRolloutsEdges(t *testing.T) {
	f := newRolloutFixture(t)
	f.a.Rollouts = nil
	if keys := f.startRollouts(t); len(keys) != 0 || f.flag(t).State != domain.RolloutOff {
		t.Errorf("without a starter = %v", keys)
	}

	_, err := activityEnv(f.a).ExecuteActivity(f.a.StartFlagRollouts, StartFlagRolloutsRequest{
		ReleaseID: f.plan.ReleaseID, Repo: relRepo, Flags: []string{"other-flag"}, Stage: f.plan.Stages[1]})
	if err == nil || !strings.Contains(err.Error(), "no issue of release") {
		t.Errorf("a flag no issue names = %v", err)
	}
	f.a.Rollouts = &failingStarter{}
	_, err = activityEnv(f.a).ExecuteActivity(f.a.StartFlagRollouts, StartFlagRolloutsRequest{
		ReleaseID: f.plan.ReleaseID, Repo: relRepo, Flags: f.plan.Flags, Stage: f.plan.Stages[1]})
	if err == nil || !strings.Contains(err.Error(), "temporal is down") {
		t.Errorf("a starter that fails = %v", err)
	}
}

type failingStarter struct{}

func (failingStarter) StartFlagRollout(context.Context, FlagRolloutInput) error {
	return errors.New("temporal is down")
}
