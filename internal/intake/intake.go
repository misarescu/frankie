// Package intake syncs issues from a project's tracker into the factory's store (D27).
// It polls, and a provider hint (D152, D155) syncs the one project it names
// before the next poll, which stays the reconciler. Since D60 it syncs whole
// trees: the labeled issues, their sub-issues and the issues they are blocked
// by, with parents and dependencies. Since D62 it starts nothing: the scheduler
// starts issues someone asked to start.
package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// Project is a repo the factory takes issues from.
type Project struct {
	ID         uuid.UUID
	Repo       string
	BaseBranch string
	Provider   domain.GitProviderKind
}

// ConfigReader reads a file of a repo at a branch: intake reads the project's
// .factory/config.yaml with it.
type ConfigReader interface {
	FileAt(ctx context.Context, repo, path, ref string) (content []byte, found bool, err error)
}

// Intake polls the issue source.
type Intake struct {
	Store *store.Store
	// Trackers finds each project's tracker (D230).
	Trackers tracker.Resolver
	// Config, when set, syncs each project's settings from its repo (D64).
	Config   ConfigReader
	Projects []Project
	// ListProjects, when set, supplies the active projects on each poll so
	// repositories added or removed in the UI take effect without a restart.
	ListProjects func(ctx context.Context) ([]Project, error)
	Label        string
	Interval     time.Duration
	// Hints, when set, wakes Run for the repositories whose issues changed (D155).
	Hints *hints.Bus
	// HintRecheck is how long after a hint Run syncs the hinted projects once
	// more (zero: 10 seconds): a provider's issue list can lag its webhook, so
	// the sync on the hint itself may not see the change yet.
	HintRecheck time.Duration
	Log         *slog.Logger

	mu     sync.Mutex
	cursor map[string]int // per repo: where the next closed-draft check resumes
}

// Run polls until ctx ends. Between polls, a hint that an issue of a project's
// repository changed syncs that project at once.
func (in *Intake) Run(ctx context.Context) {
	sub := in.Hints.Subscribe(hints.Filter{Kinds: []domain.HintKind{domain.HintIssue}})
	defer sub.Close()
	for {
		if err := in.Poll(ctx); err != nil {
			in.Log.Warn("intake poll", "error", err)
		}
		deadline := time.Now().Add(in.Interval)
		var recheck []domain.ProviderHint
		var recheckAt time.Time
		for {
			wait := time.Until(deadline)
			if recheck != nil {
				wait = min(wait, time.Until(recheckAt))
			}
			got, err := sub.Wait(ctx, wait, nil)
			if err != nil {
				return
			}
			if got == nil {
				if recheck == nil || time.Now().After(deadline) {
					break
				}
				if err := in.pollHinted(ctx, recheck); err != nil {
					in.Log.Warn("intake poll after a hint", "error", err)
				}
				recheck = nil
				continue
			}
			if err := in.pollHinted(ctx, got); err != nil {
				in.Log.Warn("intake poll after a hint", "error", err)
			}
			recheck, recheckAt = append(recheck, got...), time.Now().Add(cmp.Or(in.HintRecheck, 10*time.Second))
		}
	}
}

// Poll syncs every project's tree once. It is idempotent: an issue is created
// once per source ref.
func (in *Intake) Poll(ctx context.Context) error { return in.pollRepos(ctx, nil) }

// pollRepos syncs the projects of the named repositories (case-insensitively),
// or every project when none are named.
func (in *Intake) pollRepos(ctx context.Context, repos []string) error {
	return in.poll(ctx, func(_ context.Context, p Project) bool {
		return len(repos) == 0 || slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, p.Repo) })
	})
}

// pollHinted syncs the projects the hints name: a git host's hint names a
// repository, a tracker's (D238) the connection and scope a project takes its
// issues from.
func (in *Intake) pollHinted(ctx context.Context, hs []domain.ProviderHint) error {
	return in.poll(ctx, func(ctx context.Context, p Project) bool {
		var pt *store.ProjectTracker // read once, and only when a tracker hint is there
		for _, h := range hs {
			if h.TrackerConnection == "" {
				if strings.EqualFold(h.Repo, p.Repo) {
					return true
				}
				continue
			}
			if pt == nil {
				got, err := in.Store.GetProjectTracker(ctx, p.ID)
				if err != nil {
					in.Log.Warn("read project tracker", "project", p.Repo, "error", err)
					return false
				}
				pt = &got
			}
			if pt.ConnectionID != nil && pt.ConnectionID.String() == h.TrackerConnection && strings.EqualFold(pt.Scope, h.Scope) {
				return true
			}
		}
		return false
	})
}

// poll syncs the projects for which match is true.
func (in *Intake) poll(ctx context.Context, match func(context.Context, Project) bool) error {
	projects := in.Projects
	if in.ListProjects != nil {
		var err error
		projects, err = in.ListProjects(ctx)
		if err != nil {
			return fmt.Errorf("list intake projects: %w", err)
		}
	}
	var errs []error
	for _, p := range projects {
		if !match(ctx, p) {
			continue
		}
		if err := in.syncProject(ctx, p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// syncConfig copies the project's settings from .factory/config.yaml on its base
// branch into the store (docs/spec/02: the repo copy is authoritative). A file
// that cannot be read or parsed leaves the stored settings as they are; a run
// started from it reports the problem.
func (in *Intake) syncConfig(ctx context.Context, p Project) {
	raw, found, err := in.Config.FileAt(ctx, p.Repo, config.ProjectConfigPath, p.BaseBranch)
	if err != nil {
		in.Log.Warn("read project config", "project", p.Repo, "error", err)
		return
	}
	var pc config.Project
	if found {
		if pc, err = config.ParseProject(raw, math.MaxInt); err != nil {
			in.Log.Warn("project config", "project", p.Repo, "error", err)
			return
		}
	}
	if err := in.Store.SetProjectSpecApproval(ctx, p.ID, pc.RequiresSpecApproval()); err != nil {
		in.Log.Warn("store project config", "project", p.Repo, "error", err)
	}
	if err := in.Store.SetProjectPlanApproval(ctx, p.ID, pc.PlanApprovalMode()); err != nil {
		in.Log.Warn("store project plan approval", "project", p.Repo, "error", err)
	}
	if err := in.Store.SetProjectTriageMode(ctx, p.ID, pc.TriageMode()); err != nil {
		in.Log.Warn("store project triage mode", "project", p.Repo, "error", err)
	}
	if err := in.Store.SetProjectFlagsEnabled(ctx, p.ID, pc.Flags.Enabled); err != nil {
		in.Log.Warn("store project flags", "project", p.Repo, "error", err)
	}
	if err := in.Store.SetProjectTrackerStatuses(ctx, p.ID, pc.Tracker.Statuses.Names()); err != nil {
		in.Log.Warn("store project tracker statuses", "project", p.Repo, "error", err)
	}
}

func (in *Intake) syncProject(ctx context.Context, p Project) error {
	if in.Config != nil {
		in.syncConfig(ctx, p)
	}
	tr, err := in.Trackers.ForProject(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("tracker of %s: %w", p.Repo, err)
	}
	pt, err := in.Store.GetProjectTracker(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("tracker setting of %s: %w", p.Repo, err)
	}
	t, err := collectTree(ctx, tr, tracker.Query{Label: in.Label, Filter: pt.Filter})
	if err != nil {
		return err
	}
	// The author carries where the issue lives: github, gitlab or bitbucket for
	// the primary repository's host, jira or linear for a tracker connection.
	providerPrefix := providerName(p, tr)
	ownKeys := tr.Capabilities().OwnKeys
	src := make([]store.SourceIssue, 0, len(t.order))
	for _, ref := range t.order {
		n := t.nodes[ref]
		typ := t.issueType(n)
		number := 0
		if ownKeys { // the issue's key takes the tracker's number (D231)
			number = n.issue.Number
		}
		src = append(src, store.SourceIssue{Ref: ref, Number: number, Type: typ, Title: n.issue.Title, Spec: n.issue.Body,
			Labels: n.issue.Labels, CreatedBy: providerPrefix + ":" + n.issue.Author, ParentRef: n.parent,
			BlockedBy: n.blockedBy, ClosedChildRefs: n.closed, Status: domain.IssueDraft, FileHints: domain.ExtractFileHints(n.issue.Body), UpdatedAt: n.issue.UpdatedAt})
	}
	res, err := in.Store.SyncIssues(ctx, p.ID, src)
	if err != nil {
		return fmt.Errorf("sync %s: %w", p.Repo, err)
	}
	for _, key := range res.Created {
		in.Log.Info("issue taken in", "issue", key, "project", p.Repo)
	}
	for _, w := range res.Warnings {
		in.Log.Warn("issue sync", "project", p.Repo, "problem", w)
	}
	in.cancelClosedDrafts(ctx, tr, p, t.order)
	in.completeSplitStories(ctx, p)
	return nil
}
