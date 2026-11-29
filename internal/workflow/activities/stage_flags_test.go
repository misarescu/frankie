package activities

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
)

const stagesWithFlags = `
e2e: {command: mise run e2e}
stages:
  - name: staging
    driver: flux
    config: {path: apps/goodreads/staging}
    url: https://goodreads-stg.example.ts.net
    verify: e2e-suite
    flags: {driver: flagd, config: {path: apps/goodreads/staging/flags.json}}
  - name: production
    driver: plain
`

// newFlagFixture is a release of an issue that ships behind flag (when set),
// with a fake flagd next to the flux and plain fakes.
func newFlagFixture(t *testing.T, flag string) (*releaseFixture, *driverstest.Fake) {
	t.Helper()
	st, in := readyIssue(t)
	flux := &driverstest.Fake{DriverName: "flux", Caps: drivers.Capabilities{Rollback: true, Health: true}}
	flagd := &driverstest.Fake{DriverName: "flagd", Caps: drivers.Capabilities{Rollback: true, Progressive: true, Health: true}}
	f := &releaseFixture{flux: flux, plain: &driverstest.Fake{DriverName: "plain"}, verdict: Verification{Passed: true, Summary: "12 tests passed"}}
	reg, err := drivers.NewRegistry(flux, f.plain, flagd)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{relSHA + ":" + config.ProjectConfigPath: stagesWithFlags}
	f.a = &Activities{Store: st, GitHub: fakeRepo(t, files), Drivers: reg, Verifier: f, Log: quietLog(),
		Release: ReleaseConfig{StageTimeout: 200 * time.Millisecond, PollInterval: 10 * time.Millisecond}}
	id := uuid.MustParse(in.IssueID)
	if flag != "" {
		if _, _, err := st.EditSpecCopy(t.Context(), id, "Flag: "+flag+"\nbody", "test"); err != nil {
			t.Fatal(err)
		}
	}
	f.issue = mergeIssue(t, st, id, relSHA)
	return f, flagd
}

// M13, D162: a stage's flag driver and config, and the release's flags, are on
// the planned stage when the release has flags.
func TestPrepareReleaseCarriesStageFlags(t *testing.T) {
	f, _ := newFlagFixture(t, "new-ui")
	plan := f.prepare(t)
	if !slices.Equal(plan.Flags, []string{"new-ui"}) || len(plan.Stages) != 2 {
		t.Fatalf("plan = %+v, want flag new-ui and two stages", plan)
	}
	got := plan.Stages[0].Flags
	if got == nil || got.Driver != "flagd" || !slices.Equal(got.Keys, []string{"new-ui"}) ||
		string(got.Config) != `{"path":"apps/goodreads/staging/flags.json"}` {
		t.Errorf("staging flags = %+v, want flagd with its config and new-ui", got)
	}
	if plan.Stages[1].Flags != nil {
		t.Errorf("production flags = %+v, want none", plan.Stages[1].Flags)
	}
}

// A release of unflagged issues has the stage's driver but no keys: nothing
// for the workflow to verify in two states.
func TestPrepareReleaseWithoutFlags(t *testing.T) {
	f, _ := newFlagFixture(t, "")
	plan := f.prepare(t)
	got := plan.Stages[0].Flags
	if len(plan.Flags) != 0 || got == nil || len(got.Keys) != 0 {
		t.Errorf("plan flags %v, staging flags %+v; want the stage's driver without keys", plan.Flags, got)
	}
}

// M13, D162: the flag driver gets the stage's flags config and the release's
// flags as its subject's, and its own state from one call to the next; the
// stage's own driver is not asked.
func TestStageFlagsActivities(t *testing.T) {
	f, flagd := newFlagFixture(t, "new-ui")
	req := f.stageRequest(t, 0)
	run := func(fn any, req StageRequest) json.RawMessage {
		t.Helper()
		v, err := activityEnv(f.a).ExecuteActivity(fn, req)
		if err != nil {
			t.Fatal(err)
		}
		var state json.RawMessage
		if err := v.Get(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	fluxBefore := len(deployCalls(f.flux))

	req.FlagDriverState = run(f.a.PublishStageFlags, req)
	calls := deployCalls(flagd)
	if len(calls) != 1 || calls[0].Op != driverstest.OpPublish || !slices.Equal(calls[0].Request.Subject.Flags, []string{"new-ui"}) ||
		string(calls[0].Request.Stage.Config) != `{"path":"apps/goodreads/staging/flags.json"}` ||
		string(calls[0].Request.Deployment.State) != `{}` || calls[0].Request.Deployment.ID.String() != req.DeploymentID {
		t.Errorf("publish = %+v", calls)
	}
	published := `{"op":"publish","sha":"` + relSHA + `"}`
	if string(req.FlagDriverState) != published {
		t.Errorf("flag driver state = %s", req.FlagDriverState)
	}

	req.FlagDriverState = run(f.a.PromoteStageFlags, req)
	calls = deployCalls(flagd)
	last := calls[len(calls)-1]
	if last.Op != driverstest.OpPromote || last.Step.Name != "full" || last.Step.Flag != "new-ui" || string(last.Request.Deployment.State) != published {
		t.Errorf("promote = %+v, want full for new-ui with the state publish returned", last)
	}

	v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitStageFlags, req)
	var st StageStatus
	if err != nil || v.Get(&st) != nil || !st.Ready {
		t.Errorf("await = %+v, %v", st, err)
	}
	run(f.a.RollbackStageFlags, req)
	if ops := flagd.Ops(); ops[len(ops)-1] != driverstest.OpRollback {
		t.Errorf("flag driver ops = %v, want a rollback last", ops)
	}
	if n := len(deployCalls(f.flux)); n != fluxBefore {
		t.Errorf("the stage's own driver was asked %d times", n-fluxBefore)
	}

	// A stage without flags has nothing to publish.
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStageFlags, f.stageRequest(t, 1)); err == nil {
		t.Error("publishing flags to a stage without any succeeded")
	}
	// A driver's refusal is final, not retried.
	flagd.Errs = map[string]error{driverstest.OpPublish: drivers.ErrInvalidConfig}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStageFlags, req); err == nil {
		t.Error("a refused publish succeeded")
	}
}

// M13, D162: each flag state's verification is kept on the deployment, with the
// flags and state the verifier was asked for; the verification of a stage
// without a flag state is recorded as before.
func TestVerifyStageInFlagStates(t *testing.T) {
	f, _ := newFlagFixture(t, "new-ui")
	req := f.stageRequest(t, 0)
	for _, state := range []string{domain.FlagsOff, domain.FlagsOn} {
		req.FlagState = state
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, req); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.asked) != 2 || f.asked[0].FlagState != "off" || f.asked[1].FlagState != "on" ||
		!slices.Equal(f.asked[0].Flags, []string{"new-ui"}) || !slices.Equal(f.asked[1].Flags, []string{"new-ui"}) {
		t.Errorf("verifier asked %+v, want off then on with new-ui", f.asked)
	}
	dep := f.deployment(t, req)
	if len(dep.FlagVerifications) != 2 || dep.FlagVerifications[0].FlagState != "off" || dep.FlagVerifications[1].FlagState != "on" ||
		dep.Verification == nil || dep.Verification.FlagState != "on" {
		t.Errorf("deployment verifications = %+v, latest %+v", dep.FlagVerifications, dep.Verification)
	}

	// No flag state: the verifier is asked about no flags.
	req.FlagState = ""
	f.asked = nil
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, req); err != nil {
		t.Fatal(err)
	}
	if f.asked[0].FlagState != "" || len(f.asked[0].Flags) != 0 {
		t.Errorf("verifier asked %+v without a flag state", f.asked[0])
	}
	if dep = f.deployment(t, req); dep.Verification == nil || dep.Verification.FlagState != "" || len(dep.FlagVerifications) != 2 {
		t.Errorf("verification = %+v, flag verifications %d", dep.Verification, len(dep.FlagVerifications))
	}
}
