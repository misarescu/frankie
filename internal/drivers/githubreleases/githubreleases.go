// Package githubreleases holds the `github-releases` release driver (D185,
// D196): a stage that tags the commit of the repository that declares it and
// publishes a GitHub Release with the release agent's notes, for a repository
// that deploys nothing, such as a mobile app whose own CI builds artifacts on
// the tag. It publishes through the git provider with Frankie's credential and
// holds no other.
package githubreleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

// Name is how stages name the driver.
const Name = "github-releases"

// Repo is what the driver needs of the git provider. It is the call the core
// publishes a repository's version with (D129), so the release's own
// publishing after its last stage finds the release this driver made and only
// records its page.
type Repo interface {
	CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error)
}

// Driver implements drivers.Driver.
type Driver struct{ repo Repo }

// New returns the driver.
func New(repo Repo) *Driver { return &Driver{repo: repo} }

// state is the driver's record of a deployment.
type state struct {
	// Version is what Publish tagged; empty when the repository had no new
	// version in the release.
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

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
		return fmt.Errorf("%w: %s takes no configuration, got %q", drivers.ErrInvalidConfig, Name, k)
	}
	return nil
}

// Publish implements drivers.Driver: it tags the subject's commit with the
// version and publishes the release with the notes. A repository with no new
// version in the release has nothing to publish. A tag that names another
// commit is refused for good. Repeating the call finds the release it made.
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	if r.Subject.Version == "" {
		return encode(state{})
	}
	url, err := d.repo.CreateRelease(ctx, r.Subject.Repo, domain.NewProviderRelease{
		Tag: r.Subject.Version, SHA: r.Subject.SHA, Name: r.Subject.Version, Body: r.Subject.Notes})
	if errors.Is(err, domain.ErrTagTaken) {
		return nil, fmt.Errorf("%w: github-releases: %w", drivers.ErrInvalidRequest, err)
	}
	if err != nil {
		return nil, fmt.Errorf("github-releases: publish %s of %s: %w", r.Subject.Version, r.Subject.Repo, err)
	}
	return encode(state{Version: r.Subject.Version, URL: url})
}

// Status implements drivers.Driver: ready once Publish returned, the release
// being the whole deployment. The driver publishes its own repository's
// commit and reports the others as not deployed (D180).
func (d *Driver) Status(_ context.Context, r drivers.Request) (drivers.Status, error) {
	var st state
	if err := json.Unmarshal(r.Deployment.State, &st); err != nil {
		return drivers.Status{}, fmt.Errorf("%w: github-releases: state: %w", drivers.ErrInvalidRequest, err)
	}
	msg := "no new version of " + r.Subject.Repo + " in the release"
	if st.Version != "" {
		msg = "published " + st.Version + " of " + r.Subject.Repo
	}
	return drivers.Status{Phase: drivers.PhaseReady, Message: msg, NotDeployed: r.Subject.OtherRepos()}, nil
}

// Promote implements drivers.Driver: the driver is not progressive.
func (d *Driver) Promote(context.Context, drivers.Request, drivers.RolloutStep) (drivers.State, error) {
	return nil, fmt.Errorf("github-releases: promote: %w", drivers.ErrUnsupported)
}

// Rollback implements drivers.Driver: a published release stays.
func (d *Driver) Rollback(context.Context, drivers.Request) (drivers.State, error) {
	return nil, fmt.Errorf("github-releases: rollback: %w", drivers.ErrUnsupported)
}

func encode(s state) (drivers.State, error) {
	b, err := json.Marshal(s)
	return b, err
}

var _ drivers.Driver = (*Driver)(nil)
