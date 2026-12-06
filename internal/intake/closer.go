package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// closeBatch bounds the tracker calls of one pass for each of the two writes.
const closeBatch = 20

// Closer is the one write-back loop (D71, D233): an outbox that tells each
// issue's tracker what happened in Frankie. The store lists what is still to
// write and an issue is marked once its tracker took the write, so a failed
// call is retried on the next pass.
//
//   - start: an issue whose run started is moved to its tracker's in-progress
//     status, once. A git host has none, so the call changes nothing there and
//     the issue is marked all the same.
//   - completion: an issue a person completed or canceled is closed with a
//     comment saying who and why; an issue that merged in a repository other
//     than the project's primary is closed with a comment saying where (D195);
//     in a project that takes its issues from a tracker connection every merged
//     or released issue is completed, without a comment, since no change request
//     closes a Jira or Linear issue. In the primary repository of a git host
//     project the change request's "Closes #n" closes the issue.
//   - an issue that is done without a change (D271) has its report on the
//     tracker already: it is closed as completed, without another comment, in
//     any project.
type Closer struct {
	Store    *store.Store
	Trackers tracker.Resolver
	Interval time.Duration
	Log      *slog.Logger
}

// Run writes what is due until ctx ends.
func (c *Closer) Run(ctx context.Context) {
	for {
		if err := c.Poll(ctx); err != nil {
			c.Log.Warn("write issues back to the source", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.Interval):
		}
	}
}

// Poll writes back what happened since the last pass: starts, then closes.
func (c *Closer) Poll(ctx context.Context) error {
	var errs []error
	starts, err := c.Store.ListIssuesToStartAtSource(ctx, closeBatch)
	if err != nil {
		return err
	}
	for _, is := range starts {
		if err := c.start(ctx, is); err != nil {
			errs = append(errs, fmt.Errorf("%s: start: %w", is.Key, err))
		}
	}
	due, err := c.Store.ListIssuesToCloseAtSource(ctx, closeBatch)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, is := range due {
		if err := c.close(ctx, is); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", is.Key, err))
		}
	}
	return errors.Join(errs...)
}

// start moves a tracker's issue to its in-progress status. An issue already
// closed on the tracker (a person closed it there) or gone is left as it is.
func (c *Closer) start(ctx context.Context, is domain.Issue) error {
	tr, err := c.Trackers.ForProject(ctx, is.ProjectID)
	if err != nil {
		return err
	}
	if !tracker.IsGitHost(tr.Kind()) {
		ext, err := tr.Get(ctx, is.SourceRef)
		switch {
		case errors.Is(err, domain.ErrExternalIssueGone):
			c.Log.Warn("source issue is gone; nothing to start", "issue", is.Key, "ref", is.SourceRef)
			return c.Store.MarkSourceStarted(ctx, is.ID)
		case err != nil:
			return err
		case !ext.Open:
			return c.Store.MarkSourceStarted(ctx, is.ID)
		}
	}
	if err := tr.UpdateStatus(ctx, is.SourceRef, domain.IssueRunning); err != nil {
		return err
	}
	c.Log.Info("source issue started", "issue", is.Key, "ref", is.SourceRef)
	return c.Store.MarkSourceStarted(ctx, is.ID)
}

// close closes an open source issue as completed or canceled, with a comment
// saying who closed it and why where a person did, or where it merged where
// the change request could not say. A source issue already closed (by an
// earlier pass, or by a person) or gone is left as it is.
func (c *Closer) close(ctx context.Context, is domain.Issue) error {
	tr, err := c.Trackers.ForProject(ctx, is.ProjectID)
	if err != nil {
		return err
	}
	ext, err := tr.Get(ctx, is.SourceRef)
	switch {
	case errors.Is(err, domain.ErrExternalIssueGone):
		c.Log.Warn("source issue is gone; nothing to close", "issue", is.Key, "ref", is.SourceRef)
	case err != nil:
		return err
	case ext.Open:
		// A merge on a tracker connection is told by the status alone, and so
		// is an issue done with its report posted (D271).
		if is.Status != domain.IssueDone && (is.ClosedAt != nil || tracker.IsGitHost(tr.Kind())) {
			repo := ""
			if is.ClosedAt == nil && is.RepositoryID != nil {
				r, err := c.Store.GetRepository(ctx, *is.RepositoryID)
				if err != nil {
					return err
				}
				repo = r.FullName
			}
			if err := tr.Comment(ctx, is.SourceRef, CloseComment(is, repo)); err != nil {
				return err
			}
		}
		if err := tr.UpdateStatus(ctx, is.SourceRef, trackerStatus(is.Status)); err != nil {
			return err
		}
		c.Log.Info("source issue closed", "issue", is.Key, "ref", is.SourceRef, "status", is.Status, "by", is.ClosedBy)
	}
	return c.Store.MarkSourceClosed(ctx, is.ID)
}

// trackerStatus is the status a tracker is told for an issue's: the trackers
// know what merged and released mean, completed, and an issue done without a
// change (D271) is completed the same way.
func trackerStatus(s domain.IssueStatus) domain.IssueStatus {
	if s == domain.IssueDone {
		return domain.IssueMerged
	}
	return s
}

// CloseComment is what the provider issue says about its closing: who closed it
// in the factory, and why. An issue nobody closed merged in repo, a repository
// other than the primary's, where its change request could not close this issue
// itself (D195).
func CloseComment(is domain.Issue, repo string) string {
	if is.ClosedAt == nil {
		return fmt.Sprintf("Merged in Frankie (%s): its change was merged in %s.", is.Key, repo)
	}
	by := is.ClosedBy
	if by == "" {
		by = "someone"
	}
	if is.Status == domain.IssueCanceled {
		return fmt.Sprintf("Canceled in Frankie by %s (%s): %s", by, is.Key, strings.TrimSpace(is.CloseReason))
	}
	return fmt.Sprintf("Completed in Frankie by %s (%s): all its sub-issues are finished.", by, is.Key)
}
