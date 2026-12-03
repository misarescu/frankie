// Package argocd holds the `argocd` release driver (D208). It deploys a release
// to a stage the way the flux driver does, by committing the stage's image tag
// to a GitOps repository through the git provider (D117), and learns whether
// the stage runs it from Argo CD's API instead of an app-reported version: the
// stage's Application must be synced and healthy with the release's image
// deployed. The API token is a driver credential the stage names (D207).
package argocd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// Name is how stages name the driver.
const Name = "argocd"

// Repo is what the driver needs of the git provider; *github.Client is one.
type Repo = gitops.Repo

// Driver implements drivers.Driver.
type Driver struct {
	repo  Repo
	creds drivers.Credentials
	http  *http.Client
}

// New returns the driver; client reaches Argo CD (default: 10-second timeout).
func New(repo Repo, creds drivers.Credentials, client *http.Client) *Driver {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Driver{repo: repo, creds: creds, http: client}
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// Capabilities implements drivers.Driver: rollback by a commit, health from
// Argo CD.
func (d *Driver) Capabilities() drivers.Capabilities {
	return drivers.Capabilities{Rollback: true, Health: true}
}

// ValidateConfig implements drivers.Driver. It checks the shape only; whether
// the credential and the Application exist shows when a stage runs.
func (d *Driver) ValidateConfig(_ context.Context, config json.RawMessage) error {
	if _, err := parseConfig(config); err != nil {
		return fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	return nil
}

func (d *Driver) deployer() gitops.Deployer { return gitops.Deployer{Name: Name, Repo: d.repo} }

// Publish implements drivers.Driver: it commits the release's tag (see gitops)
// and asks Argo CD to look at the repository now rather than at its next poll.
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	cred, err := drivers.Lookup(ctx, d.creds, cfg.Credential, drivers.CredentialArgoCD)
	if err != nil {
		return nil, err
	}
	st, err = d.deployer().Publish(ctx, cfg.Target, st, r)
	if err != nil {
		return nil, err
	}
	d.refresh(ctx, cred, cfg.Application)
	return gitops.Encode(Name, st)
}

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
	// A rollback does not need the credential: without it Argo CD notices the
	// commit at its next poll.
	if cred, err := drivers.Lookup(ctx, d.creds, cfg.Credential, drivers.CredentialArgoCD); err == nil {
		d.refresh(ctx, cred, cfg.Application)
	}
	return gitops.Encode(Name, st)
}

// Promote implements drivers.Driver: the driver is not progressive.
func (d *Driver) Promote(context.Context, drivers.Request, drivers.RolloutStep) (drivers.State, error) {
	return nil, fmt.Errorf("argocd: promote: %w", drivers.ErrUnsupported)
}

var _ drivers.Driver = (*Driver)(nil)

func (d *Driver) load(r drivers.Request) (Config, gitops.State, error) {
	cfg, err := parseConfig(r.Stage.Config)
	if err != nil {
		return Config{}, gitops.State{}, fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	st, err := gitops.DecodeState(Name, r.Deployment.State)
	if err != nil {
		return Config{}, gitops.State{}, err
	}
	return cfg, st, nil
}

// Status implements drivers.Driver: ready once Argo CD reports the stage's
// Application synced and healthy with the release's image deployed. Only what
// Argo CD reports about the Application is ever quoted back. Like the flux
// driver it deploys the subject's repository; the other repositories of the
// release are reported as not deployed by this stage (D180).
func (d *Driver) Status(ctx context.Context, r drivers.Request) (drivers.Status, error) {
	cfg, st, err := d.load(r)
	if err != nil {
		return drivers.Status{}, err
	}
	cred, err := drivers.Lookup(ctx, d.creds, cfg.Credential, drivers.CredentialArgoCD)
	if err != nil {
		return drivers.Status{}, err
	}
	app, err := d.application(ctx, cred, cfg.Application, "")
	if err != nil {
		return drivers.Status{}, err
	}
	status := judge(app, cfg.Image+":"+gitops.RenderTag(cfg.Tag, r.Subject.SHA), st)
	status.NotDeployed = r.Subject.OtherRepos()
	return status, nil
}

// application is the part of Argo CD's Application the driver reads.
type application struct {
	Status struct {
		Sync struct {
			Status string `json:"status"`
		} `json:"sync"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
		Summary struct {
			Images []string `json:"images"`
		} `json:"summary"`
		OperationState struct {
			Phase      string `json:"phase"`
			Message    string `json:"message"`
			SyncResult struct {
				Revision string `json:"revision"`
			} `json:"syncResult"`
		} `json:"operationState"`
	} `json:"status"`
}

// judge turns what Argo CD reports into a phase. image is name:tag of this
// deployment; st says which commit set it.
func judge(app application, image string, st gitops.State) drivers.Status {
	s := app.Status
	deployed := slices.Contains(s.Summary.Images, image)
	report := fmt.Sprintf("argo cd reports sync %s, health %s, images %s", orNone(s.Sync.Status), orNone(s.Health.Status), orNone(strings.Join(s.Summary.Images, ", ")))
	switch {
	case s.Sync.Status == "Synced" && s.Health.Status == "Healthy" && deployed:
		return drivers.Status{Phase: drivers.PhaseReady, Message: report}
	case s.Health.Status == "Degraded" && deployed:
		return drivers.Status{Phase: drivers.PhaseFailed, Message: report + ": the application is degraded with " + image}
	}
	op := s.OperationState
	if (op.Phase == "Failed" || op.Phase == "Error") && st.Commit != "" && op.SyncResult.Revision == st.Commit {
		return drivers.Status{Phase: drivers.PhaseFailed, Message: fmt.Sprintf("argo cd's sync of %s %s: %s", gitops.Short(st.Commit), strings.ToLower(op.Phase), quoted(op.Message))}
	}
	return drivers.Status{Phase: drivers.PhaseProgressing, Message: report + ", waiting for " + image}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// quoted shortens what Argo CD said for a message.
func quoted(v string) string {
	if len(v) > 200 {
		return v[:200] + "..."
	}
	return v
}

// application reads the Application from Argo CD; refresh asks it to look at
// the repository first ("normal" or empty).
func (d *Driver) application(ctx context.Context, cred drivers.Credential, name, refresh string) (application, error) {
	u := strings.TrimRight(cred.Endpoint, "/") + "/api/v1/applications/" + url.PathEscape(name)
	if refresh != "" {
		u += "?refresh=" + url.QueryEscape(refresh)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return application{}, fmt.Errorf("%w: argocd: credential %q endpoint: %w", drivers.ErrInvalidConfig, cred.Name, err)
	}
	req.Header.Set("Authorization", "Bearer "+cred.Secret)
	req.Header.Set("Accept", "application/json")
	resp, err := d.http.Do(req)
	if err != nil {
		return application{}, fmt.Errorf("argocd: %s: %w", cred.Endpoint, redact(err, cred.Secret))
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return application{}, fmt.Errorf("%w: argocd: %s refused credential %q (%d)", drivers.ErrInvalidConfig, cred.Endpoint, cred.Name, resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return application{}, fmt.Errorf("%w: argocd: %s has no application %q (or credential %q cannot see it)", drivers.ErrInvalidConfig, cred.Endpoint, name, cred.Name)
	case resp.StatusCode != http.StatusOK:
		return application{}, fmt.Errorf("argocd: %s answered %d", cred.Endpoint, resp.StatusCode)
	}
	var app application
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&app); err != nil {
		return application{}, fmt.Errorf("argocd: %s did not answer an application: %w", cred.Endpoint, err)
	}
	return app, nil
}

// refresh asks Argo CD to compare the repository now. It is a courtesy that
// saves waiting for Argo CD's poll: a failure is left to Status to report.
func (d *Driver) refresh(ctx context.Context, cred drivers.Credential, name string) {
	_, _ = d.application(ctx, cred, name, "normal")
}

// redact keeps the token out of a transport error.
func redact(err error, secret string) error {
	if secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), secret, "***"))
}
