package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// Stopped is an issue a person stopped (D226) and the run whose workflow the
// caller cancels; Run is nil when the issue had none going (it waited for a
// person on its change request) and went back to ready at once.
type Stopped struct {
	Issue domain.Issue
	Run   *domain.Run
}

// StopIssues stops each issue (D226): only a running issue, or one waiting for
// a person, is stopped (domain.CheckStop). Its active run is marked as stopped
// by by, so finishing it records canceled and sends the issue back to ready;
// the issue is marked stopped and its start request goes, so the scheduler
// leaves it until someone starts it again. All or none are stopped.
func (s *Store) StopIssues(ctx context.Context, ids []uuid.UUID, by string) ([]Stopped, error) {
	if by == "" {
		return nil, errors.New("store: stop: empty requester")
	}
	out := make([]Stopped, 0, len(ids))
	err := s.inTx(ctx, func(q *db.Queries) error {
		for _, id := range ids {
			row, err := q.GetIssue(ctx, id)
			if err != nil {
				return mapErr("get issue", err)
			}
			is := issueFromRow(row)
			if err := domain.CheckStop(is); err != nil {
				return err
			}
			var run *domain.Run
			active, err := q.GetActiveRunForIssue(ctx, id)
			switch err = mapErr("get active run", err); {
			case err == nil:
				stopped, err := q.RequestRunStop(ctx, db.RequestRunStopParams{ID: active.ID, RequestedBy: by})
				if err != nil {
					return mapErr("request run stop", err)
				}
				r, err := runFromRow(stopped)
				if err != nil {
					return err
				}
				run = &r
			case errors.Is(err, ErrNotFound):
				if _, err := q.TransitionIssue(ctx, db.TransitionIssueParams{ID: id, FromStatus: string(is.Status), ToStatus: string(domain.IssueReady)}); err != nil {
					return mapErr("transition issue", err)
				}
				if err := appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: id, From: string(is.Status), To: string(domain.IssueReady)}); err != nil {
					return err
				}
			default:
				return err
			}
			row, err = q.MarkIssueStopped(ctx, db.MarkIssueStoppedParams{ID: id, StoppedBy: by})
			if err != nil {
				return mapErr("mark issue stopped", err)
			}
			out = append(out, Stopped{Issue: issueFromRow(row), Run: run})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: stop issues: %w", err)
	}
	return out, nil
}
