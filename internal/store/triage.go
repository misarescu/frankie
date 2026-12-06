package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

func triageFromRow(raw []byte) *domain.TriageDecision {
	if len(raw) == 0 {
		return nil
	}
	var d domain.TriageDecision
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	return &d
}

// SetProjectTriageMode records the project's triage setting, as intake read it
// from the repo: domain.TriageOff, TriageAuto or TriageConfirm (D270).
func (s *Store) SetProjectTriageMode(ctx context.Context, id uuid.UUID, mode string) error {
	return mapErr("set project triage mode", s.q.SetProjectTriageMode(ctx, db.SetProjectTriageModeParams{ID: id, TriageMode: mode}))
}

// lockTriage locks the issue and reads its triage decision, nil when it has none.
func lockTriage(ctx context.Context, q *db.Queries, id uuid.UUID) (db.Issue, *domain.TriageDecision, error) {
	row, err := q.LockIssue(ctx, id)
	if err != nil {
		return db.Issue{}, nil, mapErr("lock issue", err)
	}
	return row, triageFromRow(row.Triage), nil
}

func saveTriage(ctx context.Context, q *db.Queries, id uuid.UUID, d domain.TriageDecision) (domain.TriageDecision, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return domain.TriageDecision{}, fmt.Errorf("store: encode triage: %w", err)
	}
	_, err = q.SetIssueTriage(ctx, db.SetIssueTriageParams{ID: id, Triage: raw})
	return d, mapErr("set issue triage", err)
}

// BeginTriage records that triage runs on the issue, with the workflows it
// chooses among (D270). Repeating it for the same run is harmless, so a
// retried Activity is safe. A decision that is awaiting or ended is kept, and
// the call conflicts: an issue is triaged once.
func (s *Store) BeginTriage(ctx context.Context, issueID, runID uuid.UUID, candidates []domain.TriageCandidate) (domain.TriageDecision, error) {
	var out domain.TriageDecision
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockTriage(ctx, q, issueID)
		if err != nil {
			return err
		}
		if cur != nil && cur.State == domain.TriageRunning && cur.RunID != nil && *cur.RunID == runID {
			out = *cur
			return nil
		}
		// A running decision of another run lost its workflow (the scheduler
		// counts it as none); anything else is the issue's decision already.
		if cur != nil && cur.State != domain.TriageRunning {
			return fmt.Errorf("store: begin triage of %s: %w: it is %s", row.Key, ErrConflict, cur.State)
		}
		out, err = saveTriage(ctx, q, issueID, domain.TriageDecision{State: domain.TriageRunning, Candidates: candidates, RunID: &runID, CreatedAt: time.Now().UTC()})
		return err
	})
	return out, err
}

// RecordTriagePick records triage's pick of a workflow among the decision's
// candidates and ends its run as succeeded (D270). With confirm the pick
// awaits a person; otherwise the issue runs it. Repeating it for the same run
// is harmless.
func (s *Store) RecordTriagePick(ctx context.Context, issueID, runID uuid.UUID, pick domain.TriagePick, confirm bool) (domain.TriageDecision, error) {
	var out domain.TriageDecision
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockTriage(ctx, q, issueID)
		if err != nil {
			return err
		}
		switch {
		case cur == nil || cur.RunID == nil || *cur.RunID != runID:
			return fmt.Errorf("store: record triage of %s: %w: no triage of run %s", row.Key, ErrConflict, runID)
		case cur.State != domain.TriageRunning:
			out = *cur // recorded already
			return nil
		case !cur.IsCandidate(pick.Workflow):
			return fmt.Errorf("store: record triage of %s: %w: %q is not one of the candidates", row.Key, ErrConflict, pick.Workflow)
		}
		next := *cur
		next.Picked, next.Reason = pick.Workflow, pick.Reason
		if confirm {
			next.State = domain.TriageAwaiting
		} else {
			next.State, next.Workflow = domain.TriagePicked, pick.Workflow
		}
		out, err = saveTriage(ctx, q, issueID, next)
		return err
	})
	if err != nil {
		return domain.TriageDecision{}, err
	}
	_, err = s.TransitionRun(ctx, runID, domain.ExecRunning, domain.ExecSucceeded)
	return out, err
}

// FailTriage records that triage could not pick and ends its run as failed
// (D270). The issue is not held back: it runs fallback, the workflow it would
// have run without triage. Repeating it for the same run is harmless.
func (s *Store) FailTriage(ctx context.Context, issueID, runID uuid.UUID, fallback, reason string) (domain.TriageDecision, error) {
	var out domain.TriageDecision
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockTriage(ctx, q, issueID)
		if err != nil {
			return err
		}
		switch {
		case cur == nil || cur.RunID == nil || *cur.RunID != runID:
			return fmt.Errorf("store: fail triage of %s: %w: no triage of run %s", row.Key, ErrConflict, runID)
		case cur.State != domain.TriageRunning:
			out = *cur
			return nil
		}
		next := *cur
		next.State, next.Workflow, next.Error = domain.TriageFailed, fallback, reason
		out, err = saveTriage(ctx, q, issueID, next)
		return err
	})
	if err != nil {
		return domain.TriageDecision{}, err
	}
	_, err = s.TransitionRun(ctx, runID, domain.ExecRunning, domain.ExecFailed)
	return out, err
}

// ErrTriageDecided reports a decision on a triage that is not at a point where
// a person can decide it.
var ErrTriageDecided = fmt.Errorf("%w: triage is not waiting for a decision", ErrConflict)

// ErrNotCandidate reports a decision on a workflow triage did not choose among.
var ErrNotCandidate = errors.New("not one of the workflows triage chose among")

// DecideTriage records a person's choice of the workflow an issue runs (D270):
// the one triage picked confirms it, any other candidate overrides it. A
// person can decide while the pick awaits them, and change an ended decision
// (picked, failed, or their own) until the issue's run starts. It returns the
// decision as saved.
func (s *Store) DecideTriage(ctx context.Context, issueID uuid.UUID, workflow, by string, now time.Time) (domain.TriageDecision, error) {
	if strings.TrimSpace(by) == "" {
		return domain.TriageDecision{}, errors.New("store: decide triage: empty decider")
	}
	var out domain.TriageDecision
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockTriage(ctx, q, issueID)
		if err != nil {
			return err
		}
		if cur == nil || cur.State == domain.TriageRunning {
			return fmt.Errorf("store: decide triage of %s: %w", row.Key, ErrTriageDecided)
		}
		// An ended triage can change only before the run starts: while the
		// issue still waits to start.
		if cur.State != domain.TriageAwaiting && domain.IssueStatus(row.Status) != domain.IssueReady {
			return fmt.Errorf("store: decide triage of %s: %w: it is %s", row.Key, ErrTriageDecided, row.Status)
		}
		if !cur.IsCandidate(workflow) {
			return fmt.Errorf("store: decide triage of %s: %w: %q", row.Key, ErrNotCandidate, workflow)
		}
		next := *cur
		next.Workflow, next.DecidedBy, next.DecidedAt = workflow, by, &now
		next.State = domain.TriageOverridden
		if workflow == cur.Picked {
			next.State = domain.TriageConfirmed
		}
		out, err = saveTriage(ctx, q, issueID, next)
		return err
	})
	return out, err
}

// ListAwaitingTriage returns the issues whose triage waits for a person, oldest
// first, for the approvals inbox (D270).
func (s *Store) ListAwaitingTriage(ctx context.Context) ([]domain.Issue, error) {
	rows, err := s.q.ListIssuesAwaitingTriage(ctx)
	if err != nil {
		return nil, mapErr("list issues awaiting triage", err)
	}
	out := make([]domain.Issue, len(rows))
	for i, r := range rows {
		out[i] = issueFromRow(r)
	}
	return out, nil
}
