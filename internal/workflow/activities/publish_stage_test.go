package activities

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
)

// M7, D112, D114: the driver gets the stage, the release and the deployment,
// and its state is recorded.
func TestPublishStage(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	req := f.stageRequest(t, 0)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	calls := deployCalls(f.flux)
	if len(calls) != 1 || calls[0].Op != driverstest.OpPublish {
		t.Fatalf("calls = %+v", calls)
	}
	got := calls[0].Request
	if got.Stage.Name != "staging" || string(got.Stage.Config) != `{"path":"apps/goodreads/staging"}` ||
		!reflect.DeepEqual(got.Subject, drivers.Subject{Repo: relRepo, SHA: relSHA, ReleaseID: uuid.MustParse(req.ReleaseID)}) ||
		got.Deployment.ID.String() != req.DeploymentID || string(got.Deployment.State) != "{}" {
		t.Errorf("driver saw %+v", got)
	}
	var state driverstest.FakeState
	if err := json.Unmarshal(f.deployment(t, req).DriverState, &state); err != nil || state.Op != driverstest.OpPublish || state.SHA != relSHA {
		t.Errorf("recorded state = %s, %v", f.deployment(t, req).DriverState, err)
	}
}

// M13, D161: the flags a release introduces reach the driver as the subject's
// flags, whichever stage the workflow set them on.
func TestPublishStageCarriesTheReleasesFlags(t *testing.T) {
	f := newReleaseFixture(t, rolloutStagesYAML)
	req := f.stageRequest(t, 1)
	req.Flags = []string{"new-ui"}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	calls := deployCalls(f.flagd)
	if len(calls) != 1 || calls[0].Op != driverstest.OpPublish || !reflect.DeepEqual(calls[0].Request.Subject.Flags, []string{"new-ui"}) {
		t.Fatalf("calls = %+v, want a publish of the release's flag", calls)
	}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitStage, req); err != nil {
		t.Fatal(err)
	}
	if got := f.flagd.Ops(); got[len(got)-1] != driverstest.OpStatus {
		t.Errorf("ops = %v, want the wait to ask for the status", got)
	}
}

func TestPublishStageErrors(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	req := f.stageRequest(t, 0)
	f.flux.Errs = map[string]error{driverstest.OpPublish: errors.New("git push failed")}
	_, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req)
	var app *temporal.ApplicationError
	if err == nil || (errors.As(err, &app) && app.NonRetryable()) {
		t.Errorf("transient driver error = %v, want a retryable error", err)
	}
	f.flux.Errs = map[string]error{driverstest.OpPublish: drivers.ErrInvalidConfig}
	_, err = activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req)
	if !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("driver refusal = %v, want non-retryable", err)
	}
	bad := req
	bad.Stage.Name = "production"
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, bad); !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("deployment of another stage = %v, want non-retryable", err)
	}
}

// M15.1, D185, D196: a stage whose driver publishes versions gets the
// repository's version and notes in its subject, the version the release's own
// publishing later uses, so the release is tagged once.
func TestPublishStageCarriesTheVersionAndNotes(t *testing.T) {
	f := newReleaseFixture(t, agentOn)
	req := f.stageRequest(t, 1)
	f.recordNotes(t, ReleaseNotesRequest{ReleaseID: req.ReleaseID, Repo: relRepo, Result: `{"bump":"minor","reason":"r","notes":"- gc-1 shipped"}`})
	req.Versioned = true
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	calls := deployCalls(f.plain)
	if len(calls) != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	got := calls[0].Request.Subject
	if got.Version != "v0.1.0" || got.Notes != "- gc-1 shipped" {
		t.Errorf("subject version, notes = %q, %q; want v0.1.0 and the agent's notes", got.Version, got.Notes)
	}
	if rel := f.release(t, req.ReleaseID); rel.Version != "v0.1.0" {
		t.Errorf("the release records %q, want the version the stage published", rel.Version)
	}
	// Asking again, as the wait for the stage does, gives the same version.
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	if again := deployCalls(f.plain); again[len(again)-1].Request.Subject.Version != "v0.1.0" {
		t.Errorf("a repeated call got %+v", again[len(again)-1].Request.Subject)
	}
}

// Without Versioned the subject has neither, whatever the notes are.
func TestPublishStageWithoutVersionedHasNoVersion(t *testing.T) {
	f := newReleaseFixture(t, agentOn)
	req := f.stageRequest(t, 1)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.PublishStage, req); err != nil {
		t.Fatal(err)
	}
	if got := deployCalls(f.plain)[0].Request.Subject; got.Version != "" || got.Notes != "" {
		t.Errorf("subject = %+v, want no version", got)
	}
}
