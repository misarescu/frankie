// Package flux holds the release drivers for targets a Flux instance syncs
// from a GitOps repository. The `flux` driver (D117) deploys a release to a
// stage by committing the stage's image tag there, and rolls it back by
// committing the previous tag; the `flux-preview` driver (D124, D125) deploys a
// change request's head as a preview by committing an entry to a ResourceSet's
// inputs. Neither holds a credential for the target's cluster (D108): they
// write to the repository through the git provider and learn what a target
// runs only from the version the app reports.
package flux

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// Name is how stages name the driver.
const Name = "flux"

// Repo is what the driver needs of the git provider; *github.Client is one.
type Repo = gitops.Repo

// Driver implements drivers.Driver.
type Driver struct {
	repo Repo
	http *http.Client
}

// New returns the driver; client fetches the stages' version URLs (default:
// 10-second timeout).
func New(repo Repo, client *http.Client) *Driver {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Driver{repo: repo, http: client}
}

type state = gitops.State

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// Capabilities implements drivers.Driver: rollback by a commit, health from the
// version the app reports.
func (d *Driver) Capabilities() drivers.Capabilities {
	return drivers.Capabilities{Rollback: true, Health: true}
}

// ValidateConfig implements drivers.Driver.
func (d *Driver) ValidateConfig(_ context.Context, config json.RawMessage) error {
	if _, err := parseConfig(config); err != nil {
		return fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	return nil
}

func publishMarker(id fmt.Stringer) string  { return "Frankie-Deployment: " + id.String() }
func rollbackMarker(id fmt.Stringer) string { return "Frankie-Rollback: " + id.String() }

// Publish implements drivers.Driver: it commits the release's tag to the
// stage's kustomization unless the stage already pins it (see gitops).
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	st, err = d.deployer().Publish(ctx, cfg.Target, st, r)
	if err != nil {
		return nil, err
	}
	return gitops.Encode(Name, st)
}

func (d *Driver) deployer() gitops.Deployer { return gitops.Deployer{Name: Name, Repo: d.repo} }

// Status implements drivers.Driver: ready once the stage's version URL reports
// the release's commit. Only the version is ever quoted back. The driver
// deploys the commit of the subject's repository, whose image the stage pins;
// the commits of the release's other repositories are reported as not deployed
// by this stage (D180).
func (d *Driver) Status(ctx context.Context, r drivers.Request) (drivers.Status, error) {
	cfg, _, err := d.load(r)
	if err != nil {
		return drivers.Status{}, err
	}
	st, err := versionStatus(ctx, d.http, cfg.VersionURL, cfg.VersionField, r.Subject.SHA)
	st.NotDeployed = r.Subject.OtherRepos()
	return st, err
}

// versionStatus asks versionURL which version the target runs: ready once
// field names commit sha. Only the version is ever quoted back.
func versionStatus(ctx context.Context, client *http.Client, versionURL, field, sha string) (drivers.Status, error) {
	v, why, err := reportedVersion(ctx, client, versionURL, field)
	switch {
	case err != nil:
		return drivers.Status{}, err
	case v == "":
		return drivers.Status{Phase: drivers.PhaseProgressing, Message: why}, nil
	case versionMatches(v, sha):
		return drivers.Status{Phase: drivers.PhaseReady, Message: "version is " + v}, nil
	}
	return drivers.Status{Phase: drivers.PhaseProgressing, Message: "version is " + quoted(v)}, nil
}

// reportedVersion is the version versionURL reports in field, or empty with
// why it reports none. The error is a bad URL or an unreachable target.
func reportedVersion(ctx context.Context, client *http.Client, versionURL, field string) (version, why string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, versionURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("flux: %s: %w", versionURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Sprintf("the version URL answered %d", resp.StatusCode), nil
	}
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body); err != nil {
		return "", "the version URL did not answer JSON", nil
	}
	if v, _ := body[field].(string); v != "" {
		return v, "", nil
	}
	return "", "the version URL reports no " + field, nil
}

// quoted shortens a version the target reported for a message.
func quoted(v string) string {
	if len(v) > 64 {
		return v[:64] + "..."
	}
	return v
}

// versionMatches reports whether a reported version names commit sha: the
// full SHA or a prefix of at least 7 characters.
func versionMatches(version, sha string) bool {
	v := strings.ToLower(strings.TrimSpace(version))
	return len(v) >= 7 && strings.HasPrefix(sha, v)
}

// Promote implements drivers.Driver: the driver is not progressive.
func (d *Driver) Promote(context.Context, drivers.Request, drivers.RolloutStep) (drivers.State, error) {
	return nil, fmt.Errorf("flux: promote: %w", drivers.ErrUnsupported)
}

var _ drivers.Driver = (*Driver)(nil)

// ErrMovedOn means the stage pins another tag than the deployment set: a
// later change, which a rollback must not undo.
var ErrMovedOn = gitops.ErrMovedOn

// Rollback implements drivers.Driver: it commits the previous tag back while
// the stage still pins the deployment's (see gitops).
func (d *Driver) Rollback(ctx context.Context, r drivers.Request) (drivers.State, error) {
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	st, err = d.deployer().Rollback(ctx, cfg.Target, st, r)
	if err != nil {
		return nil, err
	}
	return gitops.Encode(Name, st)
}

func (d *Driver) load(r drivers.Request) (Config, state, error) {
	cfg, err := parseConfig(r.Stage.Config)
	if err != nil {
		return Config{}, state{}, fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	st, err := gitops.DecodeState(Name, r.Deployment.State)
	if err != nil {
		return Config{}, state{}, err
	}
	return cfg, st, nil
}
