package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
	"github.com/misarescu/frankie/workflows"
)

// SchedulingState returns every issue and dependency as the scheduler plans with
// them (D62).
func (s *Store) SchedulingState(ctx context.Context) ([]domain.SchedIssue, []domain.Dependency, error) {
	rows, err := s.q.ListSchedIssues(ctx)
	if err != nil {
		return nil, nil, mapErr("list scheduling issues", err)
	}
	issues := make([]domain.SchedIssue, len(rows))
	for i, r := range rows {
		issues[i] = domain.SchedIssue{ID: r.ID, Key: r.Key, Type: domain.IssueType(r.Type), ParentID: r.ParentID,
			Status: domain.IssueStatus(r.Status), Priority: int(r.Priority), Number: int(r.Number), Requested: r.Requested, Busy: r.Busy,
			NeedsApproval: r.NeedsApproval, SpecRejected: r.SpecRejected, HasProposal: r.HasProposal, ReleaseNotNeeded: r.ReleaseNotNeeded,
			Stopped: r.Stopped, PlanWaiting: r.PlanWaiting, TriageMode: r.TriageMode, TriageState: domain.TriageState(r.TriageState),
			// A label that names the workflow skips triage (D270).
			TriageLabelled: workflows.FromLabels(r.Labels) != "" || workflows.ForLabels(r.Labels) != ""}
	}
	depRows, err := s.q.ListAllDependencies(ctx)
	if err != nil {
		return nil, nil, mapErr("list dependencies", err)
	}
	deps := make([]domain.Dependency, len(depRows))
	for i, r := range depRows {
		deps[i] = domain.Dependency{IssueID: r.IssueID, DependsOnID: r.DependsOnID, Mode: domain.DependencyMode(r.Mode)}
	}
	return issues, deps, nil
}

// StartRequester says who asked to start the issue and the key of the issue they
// asked on: the issue itself or its nearest ancestor with a request, since a
// request on a parent covers everything under it (D62). Both are empty when
// nobody asked.
func (s *Store) StartRequester(ctx context.Context, is domain.Issue) (by, via string, err error) {
	seen := map[uuid.UUID]bool{}
	for cur := is; !seen[cur.ID]; {
		seen[cur.ID] = true
		if cur.StartRequestedBy != "" {
			return cur.StartRequestedBy, cur.Key, nil
		}
		if cur.ParentID == nil {
			break
		}
		if cur, err = s.GetIssue(ctx, *cur.ParentID); err != nil {
			return "", "", fmt.Errorf("store: start requester of %s: %w", is.Key, err)
		}
	}
	return "", "", nil
}

// RequestIssueStart asks to start each issue, and so everything under it (D62).
// Asking again keeps the first request. A terminal issue (released, done or canceled)
// cannot be started, and neither can one that needs a flag and has none (D159) or
// names a repository its project does not link (D189). It lifts a stop (D226)
// on the issue and everything under it.
func (s *Store) RequestIssueStart(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error) {
	if by == "" {
		return nil, errors.New("store: request start: empty requester")
	}
	out := make([]domain.Issue, 0, len(ids))
	err := s.inTx(ctx, func(q *db.Queries) error {
		for _, id := range ids {
			is, err := q.GetIssue(ctx, id)
			if err != nil {
				return mapErr("get issue", err)
			}
			if st := domain.IssueStatus(is.Status); st == domain.IssueReleased || st == domain.IssueDone || st == domain.IssueCanceled {
				return fmt.Errorf("store: start %s: %w: it is %s", is.Key, ErrConflict, st)
			}
			if err := checkFlagsForStart(ctx, q, is); err != nil {
				return err
			}
			if err := checkReposForStart(ctx, q, is); err != nil {
				return err
			}
			if err := checkSplitForStart(ctx, q, is); err != nil {
				return err
			}
			// Starting again lifts a stop on it and everything under it (D226).
			if err := q.ClearStoppedUnder(ctx, id); err != nil {
				return mapErr("clear stopped", err)
			}
			row, err := q.RequestIssueStart(ctx, db.RequestIssueStartParams{ID: id, RequestedBy: by})
			if err != nil {
				return mapErr("request issue start", err)
			}
			out = append(out, issueFromRow(row))
		}
		return nil
	})
	return out, err
}

// checkFlagsForStart refuses to start an issue, or an issue under it, that
// would run without the flag its project needs (D159): on a project with flags
// on, a story or task that is a leaf needs a flag unless it is labelled no-flag.
// Issues that already run or finished are left alone.
func checkFlagsForStart(ctx context.Context, q *db.Queries, is db.Issue) error {
	p, err := q.GetProject(ctx, is.ProjectID)
	if err != nil {
		return mapErr("get project", err)
	}
	if !p.FlagsEnabled {
		return nil
	}
	sub, err := q.ListIssueSubtree(ctx, is.ID)
	if err != nil {
		return mapErr("list issue subtree", err)
	}
	hasChildren := make(map[uuid.UUID]bool, len(sub))
	for _, r := range sub {
		if r.ParentID != nil {
			hasChildren[*r.ParentID] = true
		}
	}
	var missing []string
	for _, r := range sub {
		switch domain.IssueStatus(r.Status) {
		case domain.IssueDraft, domain.IssueRefining, domain.IssueReady, domain.IssueFailed:
			if issueFromRow(r).MissingFlag(true, hasChildren[r.ID]) {
				missing = append(missing, r.Key)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("store: start %s: %w: %s needs a flag: this project uses feature flags, so add a line `Flag: <key>` to its text, or label it %s if it cannot be flagged",
			is.Key, ErrConflict, strings.Join(missing, ", "), domain.LabelNoFlag)
	}
	return nil
}

// FailIssueAtStart fails a ready issue the scheduler cannot start, with the
// reason shown on it, and a state_change event (D195). A person retries it
// once the cause is fixed. A concurrent move of the issue is a conflict.
func (s *Store) FailIssueAtStart(ctx context.Context, id uuid.UUID, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("store: fail issue at start: empty reason")
	}
	return s.inTx(ctx, func(q *db.Queries) error {
		if err := transitionIssueTx(ctx, q, id, domain.IssueReady, domain.IssueFailed); err != nil {
			return err
		}
		return mapErr("set start failure", q.SetIssueStartFailure(ctx, db.SetIssueStartFailureParams{ID: id, Reason: reason}))
	})
}

// RetryIssue re-arms a failed issue (failed -> ready, with its state_change event)
// and asks to start it, replacing the manual SQL of M2-M4.
func (s *Store) RetryIssue(ctx context.Context, id uuid.UUID, by string) (domain.Issue, error) {
	if _, err := s.TransitionIssue(ctx, id, domain.IssueFailed, domain.IssueReady); err != nil {
		return domain.Issue{}, err
	}
	issues, err := s.RequestIssueStart(ctx, []uuid.UUID{id}, by)
	if err != nil {
		return domain.Issue{}, err
	}
	return issues[0], nil
}

// MarkIssueScheduled records that the scheduler started the issue's run just now,
// so it holds a slot until the run exists.
func (s *Store) MarkIssueScheduled(ctx context.Context, id uuid.UUID) error {
	return mapErr("mark issue scheduled", s.q.MarkIssueScheduled(ctx, id))
}
