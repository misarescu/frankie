// Package registry holds the `registry` release driver (D209): a stage whose
// meaning is "this image is published". It copies the release's image by
// digest from the repository its build pushed to, to a target repository and
// tags, over the OCI distribution API, and reports the digest as the stage's
// version. It holds only the credential the stage names (D207).
package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/drivers"
)

// Name is how stages name the driver.
const Name = "registry"

// Driver implements drivers.Driver.
type Driver struct {
	creds drivers.Credentials
	http  *http.Client
}

// New returns the driver, which looks its stages' credentials up in creds and
// talks through h (the default client when nil).
func New(creds drivers.Credentials, h *http.Client) *Driver { return &Driver{creds: creds, http: h} }

// state is the driver's record of a deployment.
type state struct {
	// Source is the source image the driver resolved, with its digest; empty
	// when nothing was published because the repository had no new version.
	Source string `json:"source,omitempty"`
	Digest string `json:"digest,omitempty"`
	// Target is the repository (host/name) the tags are in.
	Target string   `json:"target,omitempty"`
	Tags   []string `json:"tags,omitempty"`
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// Capabilities implements drivers.Driver: it wants the repository's version
// for its tags. There is no rollback, a version tag being final, and no health
// to check, the stage being ready once the tags point to the image.
func (d *Driver) Capabilities() drivers.Capabilities { return drivers.Capabilities{Versions: true} }

// ValidateConfig implements drivers.Driver.
func (d *Driver) ValidateConfig(_ context.Context, config json.RawMessage) error {
	_, err := parseConfig(config)
	return err
}

// Publish implements drivers.Driver: it copies the source image to the target
// repository and points every tag at it. A repository with no new version has
// nothing to publish when a tag names {version}. A version tag that already
// names another image is refused for good; a tag without a placeholder moves.
// Repeating the call finds the image and the tags in place.
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	cfg, err := parseConfig(r.Stage.Config)
	if err != nil {
		return nil, err
	}
	vals := tagValues{Version: r.Subject.Version, SHA: r.Subject.SHA}
	srcTag, needs := vals.render(cfg.SourceTag)
	tags := make([]string, len(cfg.Tags))
	for i, t := range cfg.Tags {
		var n bool
		tags[i], n = vals.render(t)
		needs = needs || n
	}
	if needs && r.Subject.Version == "" {
		return encode(state{})
	}
	cred, err := drivers.Lookup(ctx, d.creds, cfg.Credential, drivers.CredentialRegistry)
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	c := newClient(d.http, cred)
	srcHost, srcRepo, _ := splitRepo(cfg.Source)
	dstHost, dstRepo, _ := splitRepo(cfg.Target)
	src, dst := repoRef{srcHost, srcRepo}, repoRef{dstHost, dstRepo}

	m, err := c.getManifest(ctx, src, srcTag)
	if err != nil {
		return nil, fmt.Errorf("registry: source %s:%s: %w", src, srcTag, err)
	}
	for i, tag := range tags {
		have, err := c.headManifest(ctx, dst, tag, dst.push())
		if err != nil {
			return nil, fmt.Errorf("registry: %w", err)
		}
		if have != "" && have != m.Digest && !moving(cfg.Tags[i]) {
			return nil, fmt.Errorf("%w: registry: %s:%s is at %s, not %s, and a version tag is final",
				drivers.ErrInvalidRequest, dst, tag, have, m.Digest)
		}
	}
	if err := c.copyImage(ctx, src, dst, m); err != nil {
		return nil, fmt.Errorf("registry: copy %s:%s to %s: %w", src, srcTag, dst, err)
	}
	for _, tag := range tags {
		if have, err := c.headManifest(ctx, dst, tag, dst.push()); err != nil {
			return nil, fmt.Errorf("registry: %w", err)
		} else if have == m.Digest {
			continue
		}
		if err := c.putManifest(ctx, dst, tag, m); err != nil {
			return nil, fmt.Errorf("registry: tag %s:%s: %w", dst, tag, err)
		}
	}
	return encode(state{Source: src.String() + ":" + srcTag, Digest: m.Digest, Target: dst.String(), Tags: tags})
}

// Status implements drivers.Driver: ready once every tag of the target has the
// image's digest. The driver publishes its own repository's image and reports
// the release's other repositories as not deployed (D180).
func (d *Driver) Status(ctx context.Context, r drivers.Request) (drivers.Status, error) {
	var st state
	if err := json.Unmarshal(r.Deployment.State, &st); err != nil {
		return drivers.Status{}, fmt.Errorf("%w: registry: state: %w", drivers.ErrInvalidRequest, err)
	}
	other := r.Subject.OtherRepos()
	if st.Digest == "" {
		return drivers.Status{Phase: drivers.PhaseReady, Message: "no new version of " + r.Subject.Repo + " in the release", NotDeployed: other}, nil
	}
	cfg, err := parseConfig(r.Stage.Config)
	if err != nil {
		return drivers.Status{}, err
	}
	cred, err := drivers.Lookup(ctx, d.creds, cfg.Credential, drivers.CredentialRegistry)
	if err != nil {
		return drivers.Status{}, fmt.Errorf("registry: %w", err)
	}
	c := newClient(d.http, cred)
	host, repo, _ := splitRepo(st.Target)
	dst := repoRef{host, repo}
	var waiting []string
	for _, tag := range st.Tags {
		have, err := c.headManifest(ctx, dst, tag, dst.push())
		if err != nil {
			return drivers.Status{}, fmt.Errorf("registry: %w", err)
		}
		if have != st.Digest {
			waiting = append(waiting, tag)
		}
	}
	if len(waiting) > 0 {
		return drivers.Status{Phase: drivers.PhaseProgressing,
			Message: fmt.Sprintf("%s: waiting for %s to be at %s", dst, strings.Join(waiting, ", "), st.Digest), NotDeployed: other}, nil
	}
	msgs := make([]string, len(st.Tags))
	for i, tag := range st.Tags {
		msgs[i] = fmt.Sprintf("%s:%s at %s", dst, tag, st.Digest)
	}
	slices.Sort(msgs)
	return drivers.Status{Phase: drivers.PhaseReady, Message: strings.Join(msgs, "; "), NotDeployed: other}, nil
}

// Promote implements drivers.Driver: the driver is not progressive.
func (d *Driver) Promote(context.Context, drivers.Request, drivers.RolloutStep) (drivers.State, error) {
	return nil, fmt.Errorf("registry: promote: %w", drivers.ErrUnsupported)
}

// Rollback implements drivers.Driver: a version tag is final.
func (d *Driver) Rollback(context.Context, drivers.Request) (drivers.State, error) {
	return nil, fmt.Errorf("registry: rollback: %w", drivers.ErrUnsupported)
}

func encode(s state) (drivers.State, error) {
	b, err := json.Marshal(s)
	return b, err
}

var _ drivers.Driver = (*Driver)(nil)
