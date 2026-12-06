package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

func planFromRow(raw []byte) *domain.PlanProposal {
	if len(raw) == 0 {
		return nil
	}
	var p domain.PlanProposal
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	return &p
}

// lockPlan locks the epic and reads its plan proposal, nil when it has none.
func lockPlan(ctx context.Context, q *db.Queries, id uuid.UUID) (db.Issue, *domain.PlanProposal, error) {
	row, err := q.LockIssue(ctx, id)
	if err != nil {
		return db.Issue{}, nil, mapErr("lock issue", err)
	}
	return row, planFromRow(row.PlanProposal), nil
}

func savePlan(ctx context.Context, q *db.Queries, id uuid.UUID, p domain.PlanProposal) (db.Issue, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return db.Issue{}, fmt.Errorf("store: encode plan proposal: %w", err)
	}
	row, err := q.SetPlanProposal(ctx, db.SetPlanProposalParams{ID: id, PlanProposal: raw})
	return row, mapErr("set plan proposal", err)
}

// LinkedRepoNames are the full names of the repositories a project links, the
// ones a split's sub-issues may be made in (D198).
func (s *Store) LinkedRepoNames(ctx context.Context, projectID uuid.UUID) ([]string, error) {
	repos, err := s.ListProjectRepos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(repos))
	for i, r := range repos {
		names[i] = r.FullName
	}
	return names, nil
}

// RecordPlan stores the planner's breakdown of an epic, or its split of a story
// (kind, D198), on the issue, where it waits in the inbox for a person (D178),
// and ends the planning run as succeeded. It replaces a proposal that was sent
// back; one a person has yet to decide on, or that is being written, is kept
// and the call conflicts. Repeating it for the same run is harmless, so a
// retried Activity is safe.
func (s *Store) RecordPlan(ctx context.Context, epicID, runID uuid.UUID, kind domain.PlanKind, b domain.IssueBreakdown) error {
	if err := s.RecordProposal(ctx, epicID, runID, kind, b); err != nil {
		return err
	}
	_, err := s.TransitionRun(ctx, runID, domain.ExecRunning, domain.ExecSucceeded)
	return err
}

// RecordProposal is RecordPlan without ending the run: the proposal of a
// delegating run (D274) is made inside a run that goes on to end its own way.
func (s *Store) RecordProposal(ctx context.Context, epicID, runID uuid.UUID, kind domain.PlanKind, b domain.IssueBreakdown) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		if cur != nil && cur.State != domain.PlanRejected {
			if cur.RunID == runID.String() {
				return nil
			}
			return fmt.Errorf("store: record plan of %s: %w: a plan already waits for a decision", row.Key, ErrConflict)
		}
		_, err = savePlan(ctx, q, epicID, domain.PlanProposal{Kind: kind, State: domain.PlanProposed, Summary: b.Summary, Items: b.Items, Edges: b.Edges, RunID: runID.String()})
		return err
	})
}

// FailPlan ends a planning run that produced no usable breakdown. The epic is
// untouched: a person starts the planner again.
func (s *Store) FailPlan(ctx context.Context, runID uuid.UUID) error {
	_, err := s.TransitionRun(ctx, runID, domain.ExecRunning, domain.ExecFailed)
	return err
}

// ErrPlanWritten reports an edit or decision that the issues already written
// from a plan rule out.
var ErrPlanWritten = fmt.Errorf("%w: some of the plan's issues are already written", ErrConflict)

// EditPlan replaces the items of a proposal that waits for a decision, as a
// person changed them in the inbox (D178), and the edges of a split (D198).
// Issues already written from the proposal cannot change or go. It returns the
// proposal as saved.
func (s *Store) EditPlan(ctx context.Context, epicID uuid.UUID, items []domain.PlanItem, edges []domain.PlanEdge, by string) (domain.PlanProposal, error) {
	if strings.TrimSpace(by) == "" {
		return domain.PlanProposal{}, errors.New("store: edit plan: empty editor")
	}
	var out domain.PlanProposal
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		if cur == nil || cur.State != domain.PlanProposed {
			return fmt.Errorf("store: edit plan of %s: %w: no plan waits for a decision", row.Key, ErrConflict)
		}
		if err := validateEdit(ctx, q, row, cur.Kind, items, edges); err != nil {
			return err
		}
		if !slices.Equal(writtenEdges(cur.Edges, cur.Written), writtenEdges(edges, cur.Written)) {
			return fmt.Errorf("store: edit plan of %s: %w: an edge into a sub-issue already written changed", row.Key, ErrPlanWritten)
		}
		for _, w := range cur.Written {
			was, _ := planItem(cur.Items, w.ID)
			now, ok := planItem(items, w.ID)
			if !ok || !reflect.DeepEqual(normalizeItem(was), normalizeItem(now)) {
				return fmt.Errorf("store: edit plan of %s: %w: %s was written as %s", row.Key, ErrPlanWritten, w.ID, w.Key)
			}
		}
		next := *cur
		next.Items, next.Edges, next.EditedBy = items, edges, by
		if _, err = savePlan(ctx, q, epicID, next); err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

// validateEdit checks the items and edges a person saved against the kind of
// the proposal: a breakdown has no edges, and a split's sub-issues are in
// repositories the project links now (D198).
func validateEdit(ctx context.Context, q *db.Queries, row db.Issue, kind domain.PlanKind, items []domain.PlanItem, edges []domain.PlanEdge) error {
	if kind != domain.PlanSplit {
		if len(edges) > 0 {
			return errors.New("issue breakdown: only the split of a story has edges")
		}
		if slices.ContainsFunc(items, func(it domain.PlanItem) bool { return it.Repository != "" || it.Contract != "" }) {
			return errors.New("issue breakdown: only the split of a story has repositories and contracts")
		}
		return domain.ValidatePlanItems(items)
	}
	repos, err := listProjectRepos(ctx, q, row.ProjectID)
	if err != nil {
		return err
	}
	linked := make([]string, len(repos))
	for i, r := range repos {
		linked[i] = r.FullName
	}
	return domain.ValidateSplit(items, edges, linked)
}

// writtenEdges are the edges into sub-issues already written, whose
// dependencies the source has, in a fixed order.
func writtenEdges(edges []domain.PlanEdge, written []domain.PlanWritten) []domain.PlanEdge {
	var out []domain.PlanEdge
	for _, e := range edges {
		if slices.ContainsFunc(written, func(w domain.PlanWritten) bool { return w.ID == e.To }) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b domain.PlanEdge) int {
		return strings.Compare(a.From+"|"+a.To+"|"+string(a.Mode), b.From+"|"+b.To+"|"+string(b.Mode))
	})
	return out
}

func planItem(items []domain.PlanItem, id string) (domain.PlanItem, bool) {
	i := slices.IndexFunc(items, func(it domain.PlanItem) bool { return it.ID == id })
	if i < 0 {
		return domain.PlanItem{}, false
	}
	return items[i], true
}

// normalizeItem makes equal items compare equal whether a list is nil or empty.
func normalizeItem(it domain.PlanItem) domain.PlanItem {
	it.Title = strings.TrimSpace(it.Title)
	it.Repository = strings.TrimSpace(it.Repository)
	if len(it.BlockedBy) == 0 {
		it.BlockedBy = nil
	}
	return it
}

// RejectPlan sends a proposal back with feedback: it is kept, with the
// feedback, until the planner runs again and replaces it (D178). A proposal
// with issues already written cannot be sent back.
func (s *Store) RejectPlan(ctx context.Context, epicID uuid.UUID, feedback string) (domain.PlanProposal, error) {
	if strings.TrimSpace(feedback) == "" {
		return domain.PlanProposal{}, errors.New("store: reject plan: empty feedback")
	}
	var out domain.PlanProposal
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		switch {
		case cur == nil || cur.State != domain.PlanProposed:
			return fmt.Errorf("store: reject plan of %s: %w: no plan waits for a decision", row.Key, ErrConflict)
		case len(cur.Written) > 0:
			return fmt.Errorf("store: reject plan of %s: %w", row.Key, ErrPlanWritten)
		}
		next := *cur
		next.State, next.Feedback = domain.PlanRejected, feedback
		if _, err = savePlan(ctx, q, epicID, next); err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

// ClaimPlanApproval starts an approval: the proposal becomes approving, held by
// the approver while its issues are written (D178). A retry after an approval
// stopped claims it again, and so does one whose claim is older than
// domain.ApprovalLease; an approval in progress conflicts. It returns the epic
// and the proposal with what is already written.
func (s *Store) ClaimPlanApproval(ctx context.Context, epicID uuid.UUID, by string, now time.Time) (domain.Issue, domain.PlanProposal, error) {
	if strings.TrimSpace(by) == "" {
		return domain.Issue{}, domain.PlanProposal{}, errors.New("store: approve plan: empty approver")
	}
	var epic domain.Issue
	var out domain.PlanProposal
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		switch {
		case cur == nil || cur.State == domain.PlanRejected:
			return fmt.Errorf("store: approve plan of %s: %w: no plan waits for a decision", row.Key, ErrConflict)
		case cur.State == domain.PlanApproving && cur.ClaimedAt != nil && now.Sub(*cur.ClaimedAt) < domain.ApprovalLease:
			return fmt.Errorf("store: approve plan of %s: %w: %s is writing its issues", row.Key, ErrConflict, cur.ApprovedBy)
		}
		next := *cur
		next.State, next.ApprovedBy, next.ClaimedAt, next.WriteError = domain.PlanApproving, by, &now, ""
		if row, err = savePlan(ctx, q, epicID, next); err != nil {
			return err
		}
		epic, out = issueFromRow(row), next
		return nil
	})
	return epic, out, err
}

// StopPlanApproval ends an approval that could not write every issue: the
// proposal is waiting again, with the reason and what was written, and another
// approval continues after it (D178).
func (s *Store) StopPlanApproval(ctx context.Context, epicID uuid.UUID, reason string) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		if cur == nil || cur.State != domain.PlanApproving {
			return fmt.Errorf("store: stop approval of %s: %w: it is not being approved", row.Key, ErrConflict)
		}
		next := *cur
		next.State, next.WriteError, next.ApprovedBy, next.ClaimedAt = domain.PlanProposed, reason, "", nil
		_, err = savePlan(ctx, q, epicID, next)
		return err
	})
}

// FinishPlanApproval ends an approval that wrote every issue: the epic keeps
// its new children and no proposal (D178).
func (s *Store) FinishPlanApproval(ctx context.Context, epicID uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		row, cur, err := lockPlan(ctx, q, epicID)
		if err != nil {
			return err
		}
		if cur == nil || cur.State != domain.PlanApproving {
			return fmt.Errorf("store: finish approval of %s: %w: it is not being approved", row.Key, ErrConflict)
		}
		return mapErr("clear plan proposal", q.ClearPlanProposal(ctx, epicID))
	})
}

// ListPlanProposals lists the epics whose plan proposal waits for a person or
// is being written, oldest first: the plans of the approvals inbox (D178).
func (s *Store) ListPlanProposals(ctx context.Context) ([]domain.Issue, error) {
	rows, err := s.q.ListIssuesWithPlan(ctx)
	if err != nil {
		return nil, mapErr("list plan proposals", err)
	}
	out := make([]domain.Issue, len(rows))
	for i, r := range rows {
		out[i] = issueFromRow(r)
	}
	return out, nil
}

// tagPlanItem records, inside the transaction that records a written issue,
// which item of the epic's approving plan it was, so an approval that stops
// half way continues after it without writing it twice.
func tagPlanItem(ctx context.Context, q *db.Queries, tag *PlanTag, is domain.Issue) error {
	row, cur, err := lockPlan(ctx, q, tag.EpicID)
	if err != nil {
		return err
	}
	if cur == nil || cur.State != domain.PlanApproving {
		return fmt.Errorf("store: record %s for the plan of %s: %w: the plan is no longer being approved", is.Key, row.Key, ErrConflict)
	}
	if err := q.SetIssuePlanned(ctx, is.ID); err != nil {
		return mapErr("mark issue planned", err)
	}
	if _, done := cur.WrittenKey(tag.ItemID); done {
		return nil
	}
	next := *cur
	next.Written = append(slices.Clone(cur.Written), domain.PlanWritten{ID: tag.ItemID, IssueID: is.ID, Key: is.Key})
	_, err = savePlan(ctx, q, tag.EpicID, next)
	return err
}
