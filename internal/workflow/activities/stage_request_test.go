package activities

import (
	"errors"
	"slices"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/drivers"
)

// M7, D114: a driver's refusal is final, any other error is retried.
func TestDriverError(t *testing.T) {
	for err, final := range map[error]bool{
		drivers.ErrUnsupported:    true,
		drivers.ErrInvalidRequest: true,
		drivers.ErrInvalidConfig:  true,
		errors.New("git push"):    false,
	} {
		got := driverError("publish", err)
		var app *temporal.ApplicationError
		if isFinal := errors.As(got, &app) && app.NonRetryable(); isFinal != final {
			t.Errorf("driverError(%v) final = %v, want %v", err, isFinal, final)
		}
	}
}

func TestResolveRejectsBadRequests(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	req := f.stageRequest(t, 0)
	for name, bad := range map[string]func(*StageRequest){
		"bad deployment id": func(r *StageRequest) { r.DeploymentID = "x" },
		"unknown driver":    func(r *StageRequest) { r.Stage.Driver = "argocd" },
		"other stage":       func(r *StageRequest) { r.Stage.Name = "production" },
	} {
		r := req
		bad(&r)
		if _, err := f.a.resolve(t.Context(), r); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if c, err := f.a.resolve(t.Context(), req); err != nil || c.driver.Name() != "flux" {
		t.Errorf("resolve = %v, %v", c, err)
	}
}

// M15, D180: the stage's driver gets every commit of the release, deploys the
// primary's and reports the others as not deployed, which the deployment records.
func TestStageDriverGetsEveryCommitAndReportsWhatItDidNotDeploy(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, stagesOK, mobileHead)
	req := f.stageRequest(t, 0)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	if st := f.await(t, req); !st.Ready || !slices.Equal(st.NotDeployed, []string{mobileRepo}) {
		t.Errorf("AwaitStage = %+v, want ready with %s not deployed", st, mobileRepo)
	}
	calls := deployCalls(f.flux)
	if len(calls) == 0 {
		t.Fatal("the driver was not called")
	}
	want := []drivers.Commit{{Repo: relRepo, SHA: relSHA}, {Repo: mobileRepo, SHA: mobileHead}}
	for _, c := range calls {
		if !slices.Equal(c.Request.Subject.Commits, want) || c.Request.Subject.Repo != relRepo || c.Request.Subject.SHA != relSHA {
			t.Errorf("%s subject = %+v, want the primary's commit and commits %v", c.Op, c.Request.Subject, want)
		}
	}
	if dep := f.deployment(t, req); !slices.Equal(dep.NotDeployed, []string{mobileRepo}) {
		t.Errorf("deployment records %v not deployed, want %s", dep.NotDeployed, mobileRepo)
	}
}

// A release of one repository sends its driver no commits and records nothing
// not deployed: the driver sees what it saw before D180.
func TestStageDriverOfASingleRepositoryReleaseGetsNoCommits(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	f.flux.DeploysSubjectRepoOnly = true
	req := f.stageRequest(t, 0)
	if st := f.await(t, req); !st.Ready || len(st.NotDeployed) != 0 {
		t.Errorf("AwaitStage = %+v", st)
	}
	for _, c := range deployCalls(f.flux) {
		if len(c.Request.Subject.Commits) != 0 {
			t.Errorf("%s subject = %+v, want no commits", c.Op, c.Request.Subject)
		}
	}
	if dep := f.deployment(t, req); len(dep.NotDeployed) != 0 {
		t.Errorf("deployment records %v not deployed", dep.NotDeployed)
	}
}
