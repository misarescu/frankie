package githubreleases

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

const sha = "1234567890abcdef1234567890abcdef12345678"

type fakeProvider struct {
	calls []domain.NewProviderRelease
	repos []string
	err   error
}

func (f *fakeProvider) CreateRelease(_ context.Context, repo string, in domain.NewProviderRelease) (string, error) {
	f.repos = append(f.repos, repo)
	f.calls = append(f.calls, in)
	if f.err != nil {
		return "", f.err
	}
	return "https://github.com/" + repo + "/releases/tag/" + in.Tag, nil
}

func request(version string) drivers.Request {
	return drivers.Request{
		Stage: drivers.Stage{Name: "store", Config: json.RawMessage(`{}`)},
		Subject: drivers.Subject{Repo: "acme/app", SHA: sha, ReleaseID: uuid.New(), Version: version, Notes: "Fixes.",
			Commits: []drivers.Commit{{Repo: "acme/api", SHA: "a"}, {Repo: "acme/app", SHA: sha}}},
		Deployment: drivers.Deployment{ID: uuid.New(), State: drivers.EmptyState},
	}
}

// M15.1 D185, D196: the stage publishes the repository's version and notes.
func TestPublishCreatesTheRelease(t *testing.T) {
	p := &fakeProvider{}
	d := New(p)
	st, err := d.Publish(context.Background(), request("v0.2.0"))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.NewProviderRelease{Tag: "v0.2.0", SHA: sha, Name: "v0.2.0", Body: "Fixes."}
	if len(p.calls) != 1 || p.calls[0] != want || p.repos[0] != "acme/app" {
		t.Fatalf("calls = %+v on %v, want %+v on acme/app", p.calls, p.repos, want)
	}
	r := request("v0.2.0")
	r.Deployment.State = st
	status, err := d.Status(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase != drivers.PhaseReady {
		t.Fatalf("phase = %s, want ready: %s", status.Phase, status.Message)
	}
	if len(status.NotDeployed) != 1 || status.NotDeployed[0] != "acme/api" {
		t.Fatalf("NotDeployed = %v, want [acme/api]", status.NotDeployed)
	}
}

// M15.1 D185: a repository with no new version has nothing to publish.
func TestPublishWithoutVersionPublishesNothing(t *testing.T) {
	p := &fakeProvider{}
	d := New(p)
	st, err := d.Publish(context.Background(), request(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 0 {
		t.Fatalf("published %+v for a repository with no new version", p.calls)
	}
	r := request("")
	r.Deployment.State = st
	if status, err := d.Status(context.Background(), r); err != nil || status.Phase != drivers.PhaseReady {
		t.Fatalf("status = %+v, %v; want ready", status, err)
	}
}

func TestPublishRefusesATakenTag(t *testing.T) {
	d := New(&fakeProvider{err: domain.ErrTagTaken})
	_, err := d.Publish(context.Background(), request("v0.2.0"))
	if !errors.Is(err, drivers.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest (not retried)", err)
	}
}

func TestPublishRetriesOtherErrors(t *testing.T) {
	d := New(&fakeProvider{err: errors.New("boom")})
	_, err := d.Publish(context.Background(), request("v0.2.0"))
	if err == nil || errors.Is(err, drivers.ErrInvalidRequest) {
		t.Fatalf("err = %v, want a retryable error", err)
	}
}

// M15.1 D185: no rollback, no health; it wants versions.
func TestCapabilities(t *testing.T) {
	got := New(&fakeProvider{}).Capabilities()
	if got != (drivers.Capabilities{Versions: true}) {
		t.Fatalf("capabilities = %+v", got)
	}
	d := drivers.Checked(New(&fakeProvider{}))
	if _, err := d.Rollback(context.Background(), request("v0.2.0")); !errors.Is(err, drivers.ErrUnsupported) {
		t.Fatalf("rollback err = %v, want ErrUnsupported", err)
	}
}

func TestValidateConfig(t *testing.T) {
	for _, c := range []struct {
		name, config string
		ok           bool
	}{
		{"empty", `{}`, true},
		{"channel", `{"channel":"beta"}`, false},
		{"not an object", `[]`, false},
	} {
		err := New(nil).ValidateConfig(context.Background(), json.RawMessage(c.config))
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, drivers.ErrInvalidConfig)) {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}
