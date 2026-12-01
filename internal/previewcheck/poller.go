// Package previewcheck finds the open change requests of a project that no run
// opened, and starts a preview check of each one's head (D151, D158). The
// check is the PreviewCheck workflow; this package only polls, decides which
// heads need one and which running checks a newer head supersedes.
package previewcheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// DefaultMaxRunning bounds the checks of one repository that run at once.
// A preview stage has room for a few previews (maxPreviews), and a check
// that finds none waits for it up to 30 minutes, so more checks than that
// would make most of them inconclusive. A check waiting for a person does not
// count, since it holds no preview.
const DefaultMaxRunning = 2

// maxChecksRead bounds the checks read per repository: the newest ones cover
// every change request still open.
const maxChecksRead = 1000

// Source lists a repository's open change requests.
type Source interface {
	ListOpenChangeRequests(ctx context.Context, repo string) ([]domain.OpenChangeRequest, error)
}

// Statuser sets a commit status on the provider.
type Statuser interface {
	SetCommitStatus(ctx context.Context, repo, sha, statusContext string, state domain.CheckState, description, targetURL string) error
}

// ErrNotRunning is what a Starter says of a check whose workflow is not
// running (any more), so the poller can end the check it recorded.
var ErrNotRunning = errors.New("the check's workflow is not running")

// Starter runs and cancels the PreviewCheck workflows.
type Starter interface {
	// StartPreviewCheck starts the check of one head; a check already started
	// for that head, finished or not, is left as it is.
	StartPreviewCheck(ctx context.Context, in activities.PreviewCheckInput) error
	// CancelPreviewCheck cancels a running check, which removes its preview;
	// ErrNotRunning when there is no such running workflow.
	CancelPreviewCheck(ctx context.Context, workflowID string) error
}

// Repo is a project's repository the poller looks at: any repository linked to
// the project, not only its primary one (D172).
type Repo struct {
	Name       string
	BaseBranch string
	Provider   domain.GitProviderKind
	// ConfigRepo and ConfigBranch name where the project's .factory/config.yaml
	// is read: the primary repository, whichever repository the change request
	// is in. Empty means Name and BaseBranch.
	ConfigRepo   string
	ConfigBranch string
	// NotDeployed is set when the project's preview stage does not deploy this
	// repository: its driver deploys the primary only today, so a member's head
	// would run the primary's image at a commit that is not the primary's
	// (D181). Its change requests are not previewed.
	NotDeployed bool
}

// Poller starts a preview check for each head of each open change request no
// run opened, on projects with a preview stage.
type Poller struct {
	Store   *store.Store
	Source  Source
	Files   snapshot.FileReader
	Drivers config.StageDrivers
	Starter Starter
	// Statuses sets the frankie/preview status of a change request in a
	// repository the stage does not deploy.
	Statuses Statuser
	// ListRepos lists the repositories of the projects to look at.
	ListRepos func(ctx context.Context) ([]Repo, error)
	// MaxRunning is how many checks of one repository run at once; zero is
	// DefaultMaxRunning.
	MaxRunning int
	Interval   time.Duration
	Log        *slog.Logger

	// complained remembers the configuration error last logged per
	// repository, so an invalid project does not log at every pass.
	complained map[string]string
	// notPreviewed remembers the heads already given the not-previewed status.
	notPreviewed map[string]bool
}

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	for {
		if err := p.Poll(ctx); err != nil {
			p.Log.Warn("preview check poll", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.Interval):
		}
	}
}

// Poll looks at every repository once.
func (p *Poller) Poll(ctx context.Context) error {
	repos, err := p.ListRepos(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range repos {
		if err := p.pollRepo(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
		}
	}
	return errors.Join(errs...)
}

// pollRepo checks a repository's open change requests, when its project has a
// preview stage and does not turn the checks off. A provider that cannot
// list them or set a status is left alone.
func (p *Poller) pollRepo(ctx context.Context, r Repo) error {
	if !domain.CapabilitiesFor(r.Provider).PreviewChecks {
		return nil
	}
	configRepo, configBranch := r.Name, r.BaseBranch
	if r.ConfigRepo != "" {
		configRepo, configBranch = r.ConfigRepo, r.ConfigBranch
	}
	cfg, ok, err := snapshot.ResolvePreviewCheck(ctx, p.Files, configRepo, configBranch, p.Drivers)
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		if msg := err.Error(); p.complained[r.Name] != msg {
			if p.complained == nil {
				p.complained = map[string]string{}
			}
			p.complained[r.Name] = msg
			p.Log.Warn("preview checks skipped: the project's configuration is invalid", "repo", r.Name, "error", err)
		}
		return nil
	case err != nil:
		return err
	case !ok:
		return p.cancelAll(ctx, r.Name) // the project turned the checks off or has no preview stage
	}
	delete(p.complained, r.Name)

	open, err := p.Source.ListOpenChangeRequests(ctx, r.Name)
	if errors.Is(err, domain.ErrProviderUnsupported) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.NotDeployed {
		return p.markNotPreviewed(ctx, r, configRepo, open)
	}
	checks, err := p.Store.ListPreviewChecksForRepo(ctx, r.Name, maxChecksRead)
	if err != nil {
		return err
	}
	running := 0
	checked := map[string]bool{}
	var active []domain.PreviewCheck
	for _, c := range checks {
		checked[checkKey(c.Number, c.HeadSHA)] = true
		if c.Status.Active() {
			active = append(active, c)
		}
		if c.Status == domain.PreviewCheckRunning {
			running++
		}
	}
	limit := p.MaxRunning
	if limit == 0 {
		limit = DefaultMaxRunning
	}

	var errs []error
	current := map[int]string{} // the head of each change request that is open and checkable
	for _, cr := range open {
		if cr.Fork || cr.Draft || cr.BaseBranch != r.BaseBranch || cr.HeadSHA == "" {
			continue
		}
		recorded, err := p.Store.ChangeRequestRecorded(ctx, r.Name, cr.Number)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if recorded {
			continue // an issue's run opened it; its own preview gate checks it (D126)
		}
		current[cr.Number] = cr.HeadSHA
		if checked[checkKey(cr.Number, cr.HeadSHA)] {
			continue
		}
		if cfg.Mode == config.PreviewChecksAuto && running >= limit {
			continue // a later pass starts it, once a check ends
		}
		in := activities.PreviewCheckInput{Repo: r.Name, Number: cr.Number, ChangeRequestURL: cr.URL, Title: cr.Title, Branch: cr.Branch,
			BaseBranch: cr.BaseBranch, HeadSHA: cr.HeadSHA, Mode: cfg.Mode, Stage: cfg.Stage, CILogs: cfg.CILogs}
		if err := p.Starter.StartPreviewCheck(ctx, in); err != nil {
			errs = append(errs, fmt.Errorf("#%d: %w", cr.Number, err))
			continue
		}
		p.Log.Info("preview check started", "repo", r.Name, "change_request", cr.Number, "head", cr.HeadSHA, "mode", cfg.Mode)
		checked[checkKey(cr.Number, cr.HeadSHA)] = true
		if cfg.Mode == config.PreviewChecksAuto {
			running++
		}
	}

	// A check of a head the change request no longer has, or of one that is
	// closed, merged or turned into a draft, has no use.
	for _, c := range active {
		if head, open := current[c.Number]; open && head == c.HeadSHA {
			continue
		}
		if err := p.cancel(ctx, c); err != nil {
			errs = append(errs, fmt.Errorf("#%d: %w", c.Number, err))
			continue
		}
		p.Log.Info("preview check canceled", "repo", r.Name, "change_request", c.Number, "head", c.HeadSHA)
	}
	return errors.Join(errs...)
}

// markNotPreviewed gives each open change request of a repository the preview
// stage does not deploy a successful frankie/preview status that says so, so
// branch protection requiring the check still passes, and ends any check an
// earlier version started (D181). The status carries no verdict on the change.
func (p *Poller) markNotPreviewed(ctx context.Context, r Repo, configRepo string, open []domain.OpenChangeRequest) error {
	errs := []error{p.cancelAll(ctx, r.Name)}
	if p.Statuses == nil {
		return errors.Join(errs...)
	}
	desc := fmt.Sprintf("Not previewed: %s is not deployed by the preview stage of %s", r.Name, configRepo)
	for _, cr := range open {
		key := r.Name + "#" + checkKey(cr.Number, cr.HeadSHA)
		if cr.Fork || cr.Draft || cr.BaseBranch != r.BaseBranch || cr.HeadSHA == "" || p.notPreviewed[key] {
			continue
		}
		if err := p.Statuses.SetCommitStatus(ctx, r.Name, cr.HeadSHA, domain.PreviewStatusContext, domain.CheckSuccess, desc, ""); err != nil {
			if !errors.Is(err, domain.ErrProviderUnsupported) {
				errs = append(errs, fmt.Errorf("#%d: %w", cr.Number, err))
			}
			continue
		}
		if p.notPreviewed == nil {
			p.notPreviewed = map[string]bool{}
		}
		p.notPreviewed[key] = true
		p.Log.Info("preview skipped: the stage does not deploy this repository", "repo", r.Name, "change_request", cr.Number, "head", cr.HeadSHA)
	}
	return errors.Join(errs...)
}

// cancelAll cancels the checks of a repository whose project no longer asks
// for them, so none waits in the approvals inbox for good.
func (p *Poller) cancelAll(ctx context.Context, repo string) error {
	checks, err := p.Store.ListPreviewChecksForRepo(ctx, repo, maxChecksRead)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range checks {
		if !c.Status.Active() {
			continue
		}
		if err := p.cancel(ctx, c); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// cancel cancels a running check. A check whose workflow is gone, one that
// died before it recorded an outcome, is ended here, or it would count as
// running for good.
func (p *Poller) cancel(ctx context.Context, c domain.PreviewCheck) error {
	err := p.Starter.CancelPreviewCheck(ctx, c.TemporalWorkflowID)
	if errors.Is(err, ErrNotRunning) {
		_, err = p.Store.EndPreviewCheck(ctx, c.ID, domain.PreviewCheckCanceled, "its workflow is not running", "")
	}
	if err != nil {
		return fmt.Errorf("cancel %s: %w", c.TemporalWorkflowID, err)
	}
	return nil
}

func checkKey(number int, head string) string { return fmt.Sprintf("%d@%s", number, head) }
