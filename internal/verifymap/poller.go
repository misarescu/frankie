package verifymap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/store"
)

// Repo reads a project's primary repository; the git connections' router
// satisfies it.
type Repo interface {
	ResolveRef(ctx context.Context, repo, ref string) (string, error)
	FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error)
}

// Schedules records when each project's maintenance last fired; *store.Store
// satisfies it.
type Schedules interface {
	VerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind store.VerifyScheduleKind) (time.Time, error)
	SetVerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind store.VerifyScheduleKind, at time.Time) error
}

// Project is a project whose map the poller keeps.
type Project struct {
	ID         uuid.UUID
	Repo       string
	BaseBranch string
}

// Poller writes a verify-maintain issue for each project whose maintenance
// schedule (`verify.maintain.schedule`, weekly by default) came due, when the
// project has a feature map and none is being maintained (D251). It reads the
// schedule from the project's config at the base branch head on every pass, so
// a change merges into effect without a restart.
type Poller struct {
	Schedules    Schedules
	Service      *Service
	Repo         Repo
	ListProjects func(ctx context.Context) ([]Project, error)
	// Now is the clock; nil is time.Now.
	Now      func() time.Time
	Interval time.Duration
	Log      *slog.Logger
}

// By names the poller in the issues it writes.
const By = "Frankie (verify maintenance)"

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	for {
		if err := p.Poll(ctx); err != nil {
			p.Log.Warn("verify maintenance poll", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.Interval):
		}
	}
}

// Poll looks at every project once.
func (p *Poller) Poll(ctx context.Context) error {
	projects, err := p.ListProjects(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, pr := range projects {
		if err := p.pollProject(ctx, pr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pr.Repo, err))
		}
	}
	return errors.Join(errs...)
}

func (p *Poller) pollProject(ctx context.Context, pr Project) error {
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	sha, err := p.Repo.ResolveRef(ctx, pr.Repo, pr.BaseBranch)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", pr.BaseBranch, err)
	}
	raw, found, err := p.Repo.FileAt(ctx, pr.Repo, config.ProjectConfigPath, sha)
	if err != nil || !found {
		return err
	}
	project, err := config.ParseProject(raw, math.MaxInt)
	if err != nil {
		return nil // the project's config is invalid; its page says so
	}
	spec := project.Verify.MaintainSchedule()
	if !project.Verify.Configured() || spec == "" {
		return nil
	}
	sched, err := config.ParseSchedule(spec)
	if err != nil {
		return nil
	}
	last, err := p.Schedules.VerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain)
	if err != nil {
		return err
	}
	if last.IsZero() {
		// First sighting: record it and wait for the next slot, rather than
		// opening an issue the moment a project turns Verify on.
		return p.Schedules.SetVerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain, now)
	}
	if next := sched.Next(last); next.IsZero() || next.After(now) {
		return nil
	}
	// The slot is recorded before anything is written, so a failure below does
	// not repeat every pass; slots missed while Frankie was down count once.
	if err := p.Schedules.SetVerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain, now); err != nil {
		return err
	}
	if _, found, err := p.Repo.FileAt(ctx, pr.Repo, config.VerifyMapDir+"/README.md", sha); err != nil || !found {
		return err // no map yet: a person asks for it from the Verify page
	}
	issue, err := p.Service.Open(ctx, pr.ID, KindMaintain, By)
	switch {
	case errors.Is(err, ErrOpen):
		return nil
	case err != nil:
		return fmt.Errorf("write the maintenance issue: %w", err)
	}
	p.Log.Info("verify maintenance issue written", "repo", pr.Repo, "issue", issue.Key)
	return nil
}
