package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// CompleteIssue moves a parent whose sub-issues are all finished to merged,
// recording who completed it (D70). It fails with domain.ErrCannotClose when
// domain.CheckComplete refuses.
func (s *Store) CompleteIssue(ctx context.Context, id uuid.UUID, by string) (domain.Issue, error) {
	if by == "" {
		return domain.Issue{}, errors.New("store: complete issue: empty closer")
	}
	var out domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		// The project lock keeps a sync from adding a sub-issue meanwhile.
		row, err := s.lockIssueProject(ctx, q, id)
		if err != nil {
			return err
		}
		parent := issueFromRow(row)
		rows, err := q.ListIssueChildren(ctx, &id)
		children, err := issuesFromRows("list children", rows, err)
		if err != nil {
			return err
		}
		if err := domain.CheckComplete(parent, children); err != nil {
			return err
		}
		out, err = closeIssue(ctx, q, parent, domain.IssueMerged, by, "")
		return err
	})
	return out, err
}

// CompleteSplitStories completes, as by, the project's parents that Frankie
// delegated and whose sub-issues are all finished (D203, D273). A parent counts
// as delegated when its sub-issues are issues in one repository each (a split,
// domain.IsSplitShaped) or all were written by a planner's breakdown
// (domain.IsPlanWritten), and no plan is waiting on it, whatever its type
// (D214); a hierarchy built by hand stays manual (D70). domain.CheckComplete still decides, so a parent with an unfinished or
// only canceled sub-issue stays. It is idempotent: a completed parent is no
// longer a candidate.
func (s *Store) CompleteSplitStories(ctx context.Context, projectID uuid.UUID, by string) ([]domain.Issue, error) {
	if by == "" {
		return nil, errors.New("store: complete split stories: empty closer")
	}
	var out []domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		out = nil
		if err := q.LockProject(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		rows, err := q.ListFinishedParentsWithoutPlan(ctx, projectID)
		if err != nil {
			return mapErr("list finished parents", err)
		}
		for _, row := range rows {
			kids, err := q.ListIssueChildren(ctx, &row.ID)
			children, err := issuesFromRows("list children", kids, err)
			if err != nil {
				return err
			}
			story := issueFromRow(row)
			if !domain.IsDelegated(children) || domain.CheckComplete(story, children) != nil {
				continue
			}
			done, err := closeIssue(ctx, q, story, domain.IssueMerged, by, "")
			if err != nil {
				return err
			}
			out = append(out, done)
		}
		return nil
	})
	return out, err
}

// CancelIssue cancels an unfinished issue and every unfinished issue under it,
// recording who canceled them and why (D70); finished ones keep their status.
// It refuses, with domain.ErrCannotClose, while any of them has a run in
// progress: a person ends that run first (abort its agent step, or reject its
// gate), so no workflow keeps working on a canceled issue.
func (s *Store) CancelIssue(ctx context.Context, id uuid.UUID, by, reason string) ([]domain.Issue, error) {
	if by == "" {
		return nil, errors.New("store: cancel issue: empty closer")
	}
	reason = strings.TrimSpace(reason)
	var out []domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		out, err = s.cancelIssueTx(ctx, q, id, by, reason)
		return err
	})
	return out, err
}

// cancelIssueTx is CancelIssue inside the caller's transaction.
func (s *Store) cancelIssueTx(ctx context.Context, q *db.Queries, id uuid.UUID, by, reason string) ([]domain.Issue, error) {
	row, err := s.lockIssueProject(ctx, q, id)
	if err != nil {
		return nil, err
	}
	root := issueFromRow(row)
	if err := domain.CheckCancel(root, reason); err != nil {
		return nil, err
	}
	live, err := q.ListActiveRunsUnder(ctx, id)
	if err != nil {
		return nil, mapErr("list active runs", err)
	}
	if len(live) > 0 {
		return nil, fmt.Errorf("%w: %s has a run in progress (run %s); abort its step or decide its gate first",
			domain.ErrCannotClose, live[0].IssueKey, live[0].ID)
	}
	rows, err := q.ListIssueSubtree(ctx, id)
	subtree, err := issuesFromRows("list subtree", rows, err)
	if err != nil {
		return nil, err
	}
	var out []domain.Issue
	for _, is := range domain.ToCancel(subtree) {
		closed, err := closeIssue(ctx, q, is, domain.IssueCanceled, by, reason)
		if err != nil {
			return nil, err
		}
		out = append(out, closed)
	}
	return out, nil
}

// closeIssue moves one issue from its current status, recording the closer, with
// its state change event.
func closeIssue(ctx context.Context, q *db.Queries, is domain.Issue, to domain.IssueStatus, by, reason string) (domain.Issue, error) {
	row, err := q.CloseIssue(ctx, db.CloseIssueParams{ID: is.ID, FromStatus: string(is.Status), ToStatus: string(to), ClosedBy: &by, CloseReason: reason})
	if err != nil {
		if err = mapErr("close issue", err); errors.Is(err, ErrNotFound) {
			return domain.Issue{}, fmt.Errorf("store: close %s: %w: its status changed", is.Key, ErrConflict)
		}
		return domain.Issue{}, err
	}
	if err := appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: is.ID, From: string(is.Status), To: string(to)}); err != nil {
		return domain.Issue{}, err
	}
	closed := issueFromRow(row)
	// A pick waiting for a person stops waiting once the issue is canceled
	// (D280): nobody can decide it any more.
	if t := closed.Triage; to == domain.IssueCanceled && t != nil && t.State == domain.TriageAwaiting {
		ended := *t
		ended.State = domain.TriageCanceled
		if _, err := saveTriage(ctx, q, is.ID, ended); err != nil {
			return domain.Issue{}, err
		}
		closed.Triage = &ended
	}
	return closed, nil
}

// ListIssuesToCloseAtSource returns up to limit issues a person completed or
// canceled whose provider issue is still to close (D71), oldest close first.
func (s *Store) ListIssuesToCloseAtSource(ctx context.Context, limit int) ([]domain.Issue, error) {
	rows, err := s.q.ListIssuesToCloseAtSource(ctx, int32(limit))
	return issuesFromRows("list issues to close at the source", rows, err)
}

// MarkSourceClosed records that the issue's provider issue is closed (D71).
func (s *Store) MarkSourceClosed(ctx context.Context, id uuid.UUID) error {
	return mapErr("mark source closed", s.q.MarkSourceClosed(ctx, id))
}

// ListIssuesToStartAtSource returns up to limit issues whose run started and
// whose tracker has not been told (D233), oldest first.
func (s *Store) ListIssuesToStartAtSource(ctx context.Context, limit int) ([]domain.Issue, error) {
	rows, err := s.q.ListIssuesToStartAtSource(ctx, int32(limit))
	return issuesFromRows("list issues to start at the source", rows, err)
}

// MarkSourceStarted records that the tracker took the issue's start (D233).
func (s *Store) MarkSourceStarted(ctx context.Context, id uuid.UUID) error {
	return mapErr("mark source started", s.q.MarkSourceStarted(ctx, id))
}

// ListDraftsOutsideSource returns a project's drafts with a source ref that is
// not in reported, the refs the last sync saw (D176), by number.
func (s *Store) ListDraftsOutsideSource(ctx context.Context, projectID uuid.UUID, reported []string) ([]domain.Issue, error) {
	rows, err := s.q.ListDraftsOutsideSource(ctx, db.ListDraftsOutsideSourceParams{ProjectID: projectID, Reported: nonNil(reported)})
	return issuesFromRows("list drafts outside the source", rows, err)
}

// CancelDraftClosedAtSource cancels one draft whose provider issue is closed
// (D176), recording by and reason, and marks the provider issue closed so the
// write-back of D71 has nothing to do. Unlike CancelIssue it touches only this
// issue: its sub-issues are their own provider issues. It returns false, and
// changes nothing, when the issue is no longer a draft.
func (s *Store) CancelDraftClosedAtSource(ctx context.Context, id uuid.UUID, by, reason string) (bool, error) {
	if by == "" || strings.TrimSpace(reason) == "" {
		return false, errors.New("store: cancel closed draft: empty closer or reason")
	}
	canceled := false
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := s.lockIssueProject(ctx, q, id)
		if err != nil {
			return err
		}
		if row.Status != string(domain.IssueDraft) {
			return nil
		}
		if _, err := closeIssue(ctx, q, issueFromRow(row), domain.IssueCanceled, by, strings.TrimSpace(reason)); err != nil {
			return err
		}
		canceled = true
		return mapErr("mark source closed", q.MarkSourceClosed(ctx, id))
	})
	return canceled, err
}
