// Package flagcleanup opens the issue that removes a feature flag once the flag
// has stayed at 100% long enough (D154, D163). The issue waits on the provider
// like any other, for someone to start it (D62), and runs the flag-cleanup
// workflow. This package only polls, opens the issues and links them.
package flagcleanup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// LabelFlagCleanup marks the issue Frankie opens to remove a flag. Issues
// carrying it run the built-in flag-cleanup workflow (D163).
const LabelFlagCleanup = "flag-cleanup"

// labelTask types the issue for intake (D60): a task, started from the board.
const labelTask = "task"

// Store is what the poller reads and records.
type Store interface {
	ListFlagsDueCleanup(ctx context.Context, projectID uuid.UUID, now time.Time) ([]domain.Flag, error)
	ListFlagsAwaitingCleanupIssue(ctx context.Context, projectID uuid.UUID) ([]domain.Flag, error)
	SetFlagCleanupRef(ctx context.Context, id uuid.UUID, ref string) (domain.Flag, error)
	SetFlagCleanupIssue(ctx context.Context, id, issueID uuid.UUID) (domain.Flag, error)
	GetIssue(ctx context.Context, id uuid.UUID) (domain.Issue, error)
	GetIssueBySourceRef(ctx context.Context, projectID uuid.UUID, sourceRef string) (domain.Issue, error)
}

// Source is the project's issue source, the same one that opens release bug
// issues (D115).
type Source interface {
	ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error)
	CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error)
}

// Project is a project and the repository its issues live in.
type Project struct {
	ID   uuid.UUID
	Repo string
}

// Poller opens a cleanup issue for each flag that has been at full for its
// project's cleanup days, and links the issues intake synced back to their
// flags.
type Poller struct {
	Store  Store
	Source Source
	// Label is the deployment's intake label, which makes intake sync the issue.
	Label        string
	ListProjects func(ctx context.Context) ([]Project, error)
	// Now is the clock; nil is time.Now.
	Now      func() time.Time
	Interval time.Duration
	Log      *slog.Logger
}

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	for {
		if err := p.Poll(ctx); err != nil {
			p.Log.Warn("flag cleanup poll", "error", err)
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
	// Link first: an issue opened on an earlier pass may have been synced since.
	errs := []error{p.link(ctx, pr)}
	due, err := p.Store.ListFlagsDueCleanup(ctx, pr.ID, now)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if len(due) == 0 {
		return errors.Join(errs...)
	}
	// What an earlier pass opened but could not record, found by its marker.
	open, err := p.Source.ListLabeledIssues(ctx, pr.Repo, LabelFlagCleanup)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list the %s issues: %w", LabelFlagCleanup, err))...)
	}
	for _, f := range due {
		if err := p.open(ctx, pr, f, open, now); err != nil {
			errs = append(errs, fmt.Errorf("flag %s: %w", f.Key, err))
		}
	}
	return errors.Join(errs...)
}

// open opens the cleanup issue of a flag, or finds the one an earlier pass
// opened, and records its reference on the flag. A crash between opening and
// recording leaves an issue carrying the flag's marker, which the next pass
// finds instead of opening a second one.
func (p *Poller) open(ctx context.Context, pr Project, f domain.Flag, open []domain.ExternalIssue, now time.Time) error {
	marker := Marker(f.ID)
	for _, is := range open {
		if strings.Contains(is.Body, marker) {
			_, err := p.Store.SetFlagCleanupRef(ctx, f.ID, is.Ref)
			return err
		}
	}
	origin, err := p.Store.GetIssue(ctx, f.IssueID)
	if err != nil {
		return err
	}
	labels := []string{labelTask, domain.LabelNoFlag, LabelFlagCleanup}
	if p.Label != "" {
		labels = append([]string{p.Label}, labels...)
	}
	created, err := p.Source.CreateIssue(ctx, pr.Repo, domain.NewExternalIssue{
		Title: Title(f.Key), Body: Body(f, origin, now) + "\n" + marker + "\n", Labels: labels,
	})
	if err != nil {
		return fmt.Errorf("open the cleanup issue: %w", err)
	}
	if _, err := p.Store.SetFlagCleanupRef(ctx, f.ID, created.Ref); err != nil {
		return err
	}
	p.Log.Info("flag cleanup issue opened", "repo", pr.Repo, "flag", f.Key, "issue", created.Ref)
	return nil
}

// link sets a flag's cleanup issue once intake has synced the issue the poller
// opened. Until then the flag keeps only the provider's reference.
func (p *Poller) link(ctx context.Context, pr Project) error {
	waiting, err := p.Store.ListFlagsAwaitingCleanupIssue(ctx, pr.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range waiting {
		is, err := p.Store.GetIssueBySourceRef(ctx, pr.ID, f.CleanupIssueRef)
		if errors.Is(err, store.ErrNotFound) {
			continue // not synced yet
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("flag %s: %w", f.Key, err))
			continue
		}
		if _, err := p.Store.SetFlagCleanupIssue(ctx, f.ID, is.ID); err != nil {
			errs = append(errs, fmt.Errorf("flag %s: %w", f.Key, err))
		}
	}
	return errors.Join(errs...)
}

// Marker identifies the issue opened for a flag, so a retry finds it.
func Marker(flagID uuid.UUID) string {
	return "<!-- frankie-flag-cleanup: " + flagID.String() + " -->"
}

// Title is the cleanup issue's title.
func Title(key domain.FlagKey) string { return "Remove flag " + string(key) }

// Body is the cleanup issue's text, the spec the agent works from. It has no
// line that starts with the word the flag's own issues use to name a flag, so
// the cleanup issue is not itself taken for a flagged one (D159).
func Body(f domain.Flag, origin domain.Issue, now time.Time) string {
	since := "a while"
	days := 0
	if f.AtFullSince != nil {
		since = f.AtFullSince.UTC().Format("2006-01-02")
		days = max(0, int(now.Sub(*f.AtFullSince).Hours()/24))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Remove the feature flag `%s` from the code. It has been rolled out to 100%% since %s (%d days), so its \"on\" behavior is the product now.\n\n", f.Key, since, days)
	fmt.Fprintf(&b, "The flag was introduced by %s (%s).\n\n", origin.Key, origin.Title)
	b.WriteString("## What to do\n\n")
	fmt.Fprintf(&b, "- Replace every evaluation of the flag `%s` (an OpenFeature call that names that key) with the \"on\" behavior, and delete the evaluation.\n", f.Key)
	b.WriteString("- Delete the \"off\" code path the evaluation guarded, and the tests that only cover the \"off\" state.\n")
	b.WriteString("- Keep the tests of the \"on\" state: they stay as tests of the behavior, without the flag.\n")
	fmt.Fprintf(&b, "- If the repository keeps a registry of its flag keys in code (a constants file, a list, a type), remove `%s` from it.\n", f.Key)
	b.WriteString("- Do not change anything else, and do not edit flag definitions or deployment files: the factory owns them.\n\n")
	b.WriteString("## Acceptance criteria\n\n")
	fmt.Fprintf(&b, "- No code in the repository evaluates or lists the key `%s`.\n", f.Key)
	b.WriteString("- The \"on\" behavior is unchanged: the tests that covered it still pass.\n")
	b.WriteString("- The only tests removed are those that covered the \"off\" state alone (removing a test asks a person to confirm, as for any removed test).\n")
	b.WriteString("- `mise run lint` and `mise run test` pass, or the repository's own equivalents.\n\n")
	b.WriteString("Opened by Frankie because the flag stayed at 100% for the project's cleanup days. Start it from Frankie's board to run the flag-cleanup workflow.\n")
	return b.String()
}
