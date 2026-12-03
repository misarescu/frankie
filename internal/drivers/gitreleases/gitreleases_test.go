package gitreleases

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
	// kind is the git host of every repository; GitHub when empty.
	kind domain.GitProviderKind
}

func (f *fakeProvider) RepoProviderKind(context.Context, string) (domain.GitProviderKind, error) {
	if f.kind == "" {
		return domain.GitProviderGitHub, nil
	}
	return f.kind, nil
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
	d := NewGitHub(p)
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
	d := NewGitHub(p)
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
	d := NewGitHub(&fakeProvider{err: domain.ErrTagTaken})
	_, err := d.Publish(context.Background(), request("v0.2.0"))
	if !errors.Is(err, drivers.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest (not retried)", err)
	}
}

func TestPublishRetriesOtherErrors(t *testing.T) {
	d := NewGitHub(&fakeProvider{err: errors.New("boom")})
	_, err := d.Publish(context.Background(), request("v0.2.0"))
	if err == nil || errors.Is(err, drivers.ErrInvalidRequest) {
		t.Fatalf("err = %v, want a retryable error", err)
	}
}

// M15.1 D185: no rollback, no health; it wants versions.
func TestCapabilities(t *testing.T) {
	got := NewGitHub(&fakeProvider{}).Capabilities()
	if got != (drivers.Capabilities{Versions: true}) {
		t.Fatalf("capabilities = %+v", got)
	}
	d := drivers.Checked(NewGitHub(&fakeProvider{}))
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
		err := NewGitHub(nil).ValidateConfig(context.Background(), json.RawMessage(c.config))
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, drivers.ErrInvalidConfig)) {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// M17 D210: each name is one provider's driver.
func TestNamePerProvider(t *testing.T) {
	if got := NewGitHub(nil).Name(); got != "github-releases" {
		t.Errorf("name = %s", got)
	}
	if got := NewGitLab(nil).Name(); got != "gitlab-releases" {
		t.Errorf("name = %s", got)
	}
	if got := NewGitLab(nil).Capabilities(); got != (drivers.Capabilities{Versions: true}) {
		t.Errorf("capabilities = %+v", got)
	}
}

// M17 D210: gitlab-releases publishes a GitLab repository's release through
// the provider's CreateRelease.
func TestGitLabPublishCreatesTheRelease(t *testing.T) {
	p := &fakeProvider{kind: domain.GitProviderGitLab}
	d := drivers.Checked(NewGitLab(p))
	st, err := d.Publish(context.Background(), request("v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.NewProviderRelease{Tag: "v1.1.0", SHA: sha, Name: "v1.1.0", Body: "Fixes."}
	if len(p.calls) != 1 || p.calls[0] != want || p.repos[0] != "acme/app" {
		t.Fatalf("calls = %+v on %v, want %+v on acme/app", p.calls, p.repos, want)
	}
	var got state
	if err := json.Unmarshal(st, &got); err != nil || got.Version != "v1.1.0" || got.URL == "" {
		t.Fatalf("state = %s, %v", st, err)
	}
}

// M17 D210: a retry finds the release the first call made; the provider
// returns the existing release's page for the same tag and commit.
func TestGitLabPublishTwiceFindsTheRelease(t *testing.T) {
	p := &fakeProvider{kind: domain.GitProviderGitLab}
	d := NewGitLab(p)
	first, err := d.Publish(context.Background(), request("v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Publish(context.Background(), request("v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("state %s then %s, want the same", first, second)
	}
	if len(p.calls) != 2 || p.calls[0] != p.calls[1] {
		t.Fatalf("calls = %+v, want the same call twice", p.calls)
	}
}

// M17 D210: a driver refuses a repository of the other provider, at prepare
// time (ValidateRepo) and at publish, and publishes nothing.
func TestRefusesTheOtherProvider(t *testing.T) {
	for _, c := range []struct {
		name string
		d    func(Repo) *Driver
		kind domain.GitProviderKind
		want string
	}{
		{"gitlab-releases on github", NewGitLab, domain.GitProviderGitHub, "driver gitlab-releases publishes GitLab Releases, but acme/app is on github"},
		{"github-releases on gitlab", NewGitHub, domain.GitProviderGitLab, "driver github-releases publishes GitHub Releases, but acme/app is on gitlab"},
	} {
		p := &fakeProvider{kind: c.kind}
		d := c.d(p)
		err := drivers.ValidateRepo(context.Background(), drivers.Checked(d), "acme/app")
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: ValidateRepo = %v, want %q", c.name, err, c.want)
		}
		_, err = d.Publish(context.Background(), request("v1.0.0"))
		if !errors.Is(err, drivers.ErrInvalidRequest) {
			t.Errorf("%s: publish err = %v, want ErrInvalidRequest (not retried)", c.name, err)
		}
		if len(p.calls) != 0 {
			t.Errorf("%s: published %+v", c.name, p.calls)
		}
	}
}
