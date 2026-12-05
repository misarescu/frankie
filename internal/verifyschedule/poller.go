// Package verifyschedule starts Verify runs on their targets' cron schedules
// (M20, D250). Every few minutes it reads each project's verify config at the
// base branch head and starts the targets whose schedule has a slot due.
package verifyschedule

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// Interval is how often the poller looks at the schedules.
const Interval = 5 * time.Minute

// Store is what the poller reads and records.
type Store interface {
	VerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind store.VerifyScheduleKind) (time.Time, error)
	SetVerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind store.VerifyScheduleKind, at time.Time) error
}

// Files reads a file of a repository at a ref.
type Files interface {
	FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error)
}

// Project is a project whose primary repository holds its verify config.
type Project struct {
	ID         uuid.UUID
	Repo       string
	BaseBranch string
}

// Maintainer keeps a project's feature map current when its maintenance
// schedule comes due (M20, D251).
type Maintainer interface {
	Maintain(ctx context.Context, projectID uuid.UUID, repo, baseBranch string) error
}

// Poller fires the schedules of Verify targets, and, with a Maintainer, each
// project's map maintenance schedule (kind maintain, target "").
type Poller struct {
	Store   Store
	Files   Files
	Starter activities.VerifyStarter
	// Maintainer, when set, is asked to maintain the map on its schedule.
	Maintainer Maintainer
	// ListProjects lists the projects, with their primary repositories.
	ListProjects func(ctx context.Context) ([]Project, error)
	// Now is the clock; nil is time.Now.
	Now      func() time.Time
	Interval time.Duration
	Log      *slog.Logger
}

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	interval := p.Interval
	if interval <= 0 {
		interval = Interval
	}
	for {
		if err := p.Poll(ctx); err != nil {
			p.Log.Warn("verify schedule poll", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// Poll looks at every project once. One project's error does not stop the
// others.
func (p *Poller) Poll(ctx context.Context) error {
	projects, err := p.ListProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	now = now.UTC()
	var errs []error
	for _, pr := range projects {
		if err := p.pollProject(ctx, pr, now); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pr.Repo, err))
		}
	}
	return errors.Join(errs...)
}

func (p *Poller) pollProject(ctx context.Context, pr Project, now time.Time) error {
	raw, found, err := p.Files.FileAt(ctx, pr.Repo, config.ProjectConfigPath, pr.BaseBranch)
	if err != nil {
		return fmt.Errorf("read %s: %w", config.ProjectConfigPath, err)
	}
	if !found {
		return nil
	}
	cfg, err := config.ParseProject(raw, math.MaxInt)
	if err != nil {
		return fmt.Errorf("%s is not valid: %w", config.ProjectConfigPath, err)
	}
	var errs []error
	for _, t := range cfg.Verify.Targets {
		if t.Schedule == "" {
			continue
		}
		if err := p.pollTarget(ctx, pr, t, now); err != nil {
			errs = append(errs, fmt.Errorf("target %s: %w", t.Name, err))
		}
	}
	if p.Maintainer != nil {
		if err := p.pollMaintain(ctx, pr, cfg.Verify, now); err != nil {
			errs = append(errs, fmt.Errorf("maintain: %w", err))
		}
	}
	return errors.Join(errs...)
}

// pollMaintain fires the project's maintenance schedule with the same rules as
// a target's: the first sighting records only, the slot is recorded before the
// Maintainer acts, and missed slots count once.
func (p *Poller) pollMaintain(ctx context.Context, pr Project, v config.Verify, now time.Time) error {
	spec := v.MaintainSchedule()
	if !v.Configured() || spec == "" {
		return nil
	}
	sched, err := config.ParseSchedule(spec)
	if err != nil {
		return fmt.Errorf("schedule: %w", err)
	}
	last, err := p.Store.VerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain)
	if err != nil {
		return fmt.Errorf("last fired: %w", err)
	}
	if last.IsZero() {
		return p.Store.SetVerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain, now)
	}
	if Due(sched, last, now).IsZero() {
		return nil
	}
	if err := p.Store.SetVerifyScheduleFired(ctx, pr.ID, "", store.VerifyScheduleMaintain, now); err != nil {
		return fmt.Errorf("record the fire: %w", err)
	}
	return p.Maintainer.Maintain(ctx, pr.ID, pr.Repo, pr.BaseBranch)
}

// Due returns the slot a schedule fires for: the first slot after last when it
// is not after now, else zero. Several missed slots are one: the first.
func Due(sched config.Schedule, last, now time.Time) time.Time {
	next := sched.Next(last)
	if next.IsZero() || next.After(now) {
		return time.Time{}
	}
	return next
}

func (p *Poller) pollTarget(ctx context.Context, pr Project, t config.VerifyTarget, now time.Time) error {
	sched, err := config.ParseSchedule(t.Schedule)
	if err != nil {
		return fmt.Errorf("schedule: %w", err)
	}
	last, err := p.Store.VerifyScheduleFired(ctx, pr.ID, t.Name, store.VerifyScheduleRun)
	if err != nil {
		return fmt.Errorf("last fired: %w", err)
	}
	if last.IsZero() {
		// First sighting: the schedule starts now, so a new one does not
		// fire for a slot that passed before it existed.
		return p.Store.SetVerifyScheduleFired(ctx, pr.ID, t.Name, store.VerifyScheduleRun, now)
	}
	if Due(sched, last, now).IsZero() {
		return nil
	}
	// Record first: this is the point that keeps a restart or a second
	// control plane from starting a second run for the slot.
	if err := p.Store.SetVerifyScheduleFired(ctx, pr.ID, t.Name, store.VerifyScheduleRun, now); err != nil {
		return fmt.Errorf("record the fire: %w", err)
	}
	id, err := p.Starter.Start(ctx, activities.VerifyStart{ProjectID: pr.ID, Target: t.Name, Trigger: domain.VerifyTriggerSchedule})
	switch {
	case errors.Is(err, activities.ErrVerifyTargetBusy):
		p.Log.Info("verify schedule: slot skipped, a run is active", "project", pr.Repo, "target", t.Name, "reason", err.Error())
		return nil
	case err != nil:
		return fmt.Errorf("start: %w", err)
	}
	p.Log.Info("verify schedule: run started", "project", pr.Repo, "target", t.Name, "run", id)
	return nil
}
