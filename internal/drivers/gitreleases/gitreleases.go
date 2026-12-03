// Package gitreleases holds the `github-releases` and `gitlab-releases`
// release drivers (D185, D196, D210): a stage that tags the commit of the
// repository that declares it and publishes a Release with the release agent's
// notes, for a repository that deploys nothing, such as a mobile app whose own
// CI builds artifacts on the tag. One implementation serves both names; each
// refuses a repository on the other provider. It publishes through the git
// provider with Frankie's credential and holds no other.
package gitreleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

// Driver names, as stages name them.
const (
	NameGitHub = "github-releases"
	NameGitLab = "gitlab-releases"
)

// Repo is what the driver needs of the git provider. It is the call the core
// publishes a repository's version with (D129), so the release's own
// publishing after its last stage finds the release this driver made and only
// records its page.
type Repo interface {
	CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error)
	// RepoProviderKind is the git host of the repository's connection.
	RepoProviderKind(ctx context.Context, repo string) (domain.GitProviderKind, error)
}

// Driver implements drivers.Driver.
type Driver struct {
	repo Repo
	name string
	kind domain.GitProviderKind
	host string // for messages
}

// NewGitHub returns the `github-releases` driver.
func NewGitHub(repo Repo) *Driver {
	return &Driver{repo: repo, name: NameGitHub, kind: domain.GitProviderGitHub, host: "GitHub"}
}

// NewGitLab returns the `gitlab-releases` driver (D210).
func NewGitLab(repo Repo) *Driver {
	return &Driver{repo: repo, name: NameGitLab, kind: domain.GitProviderGitLab, host: "GitLab"}
}

// state is the driver's record of a deployment.
type state struct {
	// Version is what Publish tagged; empty when the repository had no new
	// version in the release.
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return d.name }

// Capabilities implements drivers.Driver: it wants the repository's version
// and notes. There is nothing to roll back to, a published release being
// final, and nothing that runs to check the health of.
func (d *Driver) Capabilities() drivers.Capabilities { return drivers.Capabilities{Versions: true} }

// ValidateConfig implements drivers.Driver: the driver has no configuration.
func (d *Driver) ValidateConfig(_ context.Context, config json.RawMessage) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(config, &obj); err != nil {
		return fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	for k := range obj {
		return fmt.Errorf("%w: %s takes no configuration, got %q", drivers.ErrInvalidConfig, d.name, k)
	}
	return nil
}

// Publish implements drivers.Driver: it tags the subject's commit with the
// version and publishes the release with the notes. A repository with no new
// version in the release has nothing to publish. A tag that names another
// commit is refused for good. Repeating the call finds the release it made.
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	if err := d.ValidateRepo(ctx, r.Subject.Repo); err != nil {
		return nil, fmt.Errorf("%w: %w", drivers.ErrInvalidRequest, err)
	}
	if r.Subject.Version == "" {
		return encode(state{})
	}
	url, err := d.repo.CreateRelease(ctx, r.Subject.Repo, domain.NewProviderRelease{
		Tag: r.Subject.Version, SHA: r.Subject.SHA, Name: r.Subject.Version, Body: r.Subject.Notes})
	if errors.Is(err, domain.ErrTagTaken) {
		return nil, fmt.Errorf("%w: %s: %w", drivers.ErrInvalidRequest, d.name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: publish %s of %s: %w", d.name, r.Subject.Version, r.Subject.Repo, err)
	}
	return encode(state{Version: r.Subject.Version, URL: url})
}

// Status implements drivers.Driver: ready once Publish returned, the release
// being the whole deployment. The driver publishes its own repository's
// commit and reports the others as not deployed (D180).
func (d *Driver) Status(_ context.Context, r drivers.Request) (drivers.Status, error) {
	var st state
	if err := json.Unmarshal(r.Deployment.State, &st); err != nil {
		return drivers.Status{}, fmt.Errorf("%w: %s: state: %w", drivers.ErrInvalidRequest, d.name, err)
	}
	msg := "no new version of " + r.Subject.Repo + " in the release"
	if st.Version != "" {
		msg = "published " + st.Version + " of " + r.Subject.Repo
	}
	return drivers.Status{Phase: drivers.PhaseReady, Message: msg, NotDeployed: r.Subject.OtherRepos()}, nil
}

// Promote implements drivers.Driver: the driver is not progressive.
func (d *Driver) Promote(context.Context, drivers.Request, drivers.RolloutStep) (drivers.State, error) {
	return nil, fmt.Errorf("%s: promote: %w", d.name, drivers.ErrUnsupported)
}

// Rollback implements drivers.Driver: a published release stays.
func (d *Driver) Rollback(context.Context, drivers.Request) (drivers.State, error) {
	return nil, fmt.Errorf("%s: rollback: %w", d.name, drivers.ErrUnsupported)
}

// ValidateRepo implements drivers.RepoChecker: the driver publishes on its own
// provider only (D210) and refuses a repository on another.
func (d *Driver) ValidateRepo(ctx context.Context, repo string) error {
	kind, err := d.repo.RepoProviderKind(ctx, repo)
	if err != nil {
		return fmt.Errorf("driver %s: provider of %s: %w", d.name, repo, err)
	}
	if kind != d.kind {
		return fmt.Errorf("driver %s publishes %s Releases, but %s is on %s", d.name, d.host, repo, kind)
	}
	return nil
}

func encode(s state) (drivers.State, error) {
	b, err := json.Marshal(s)
	return b, err
}

var (
	_ drivers.Driver      = (*Driver)(nil)
	_ drivers.RepoChecker = (*Driver)(nil)
)
