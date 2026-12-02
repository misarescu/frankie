package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// WrittenIssue is an issue Frankie has just written to its source (D174): what
// the source holds now, with the parent and blockers as issues of the project.
type WrittenIssue struct {
	// NewIssue carries the source's copy: SourceRef, Title, Spec, Labels and
	// FileHints as the source reports them, so the next sync finds nothing to
	// change. Status is always draft.
	NewIssue
	// BlockedBy are the issues the new one waits for; BlockModes says how, for
	// the ones that are not plain blockers (D198), as of a split's edges.
	BlockedBy  []uuid.UUID
	BlockModes map[uuid.UUID]domain.DependencyMode
	// SourceUpdatedAt is the source issue's updated_at, kept as the precondition
	// of an in-page edit (D153); zero when unknown.
	SourceUpdatedAt time.Time
	// Origin is the agent request the issue was written for (D177), recorded in
	// the same transaction, so a request is never answered by two issues.
	Origin *AgentOrigin
	// Plan names the item of an epic's plan this issue is, when the planner's
	// breakdown wrote it (D178); recorded with the issue in one transaction.
	Plan *PlanTag
}

// PlanTag says which item of which epic's plan an issue was written for.
type PlanTag struct {
	EpicID uuid.UUID
	ItemID string
}

// CheckNewIssue reports whether an issue of type typ could be added under parentID
// and waiting for blockedBy: the parent must fit the hierarchy, every blocker must
// be in the project, and the result must not make anything wait for itself. It
// writes nothing, so a caller checks before it writes to the source.
func (s *Store) CheckNewIssue(ctx context.Context, projectID uuid.UUID, typ domain.IssueType, parentID *uuid.UUID, blockedBy []uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		return checkNewNode(ctx, q, projectID, typ, parentID, blockedBy)
	})
}

// checkNewNode runs the checks of CheckNewIssue inside a transaction.
func checkNewNode(ctx context.Context, q *db.Queries, projectID uuid.UUID, typ domain.IssueType, parentID *uuid.UUID, blockedBy []uuid.UUID) error {
	if parentID != nil {
		if err := checkParent(ctx, q, projectID, typ, *parentID); err != nil {
			return err
		}
	}
	for _, b := range blockedBy {
		dep, err := q.GetIssue(ctx, b)
		if err = mapErr("get blocker", err); err != nil {
			return err
		}
		if dep.ProjectID != projectID {
			return fmt.Errorf("%w: blocker %s is in another project", domain.ErrInvalidDependency, dep.Key)
		}
	}
	nodes, deps, err := projectGraph(ctx, q, projectID)
	if err != nil {
		return err
	}
	id := uuid.New()
	nodes = append(nodes, domain.IssueNode{ID: id, Type: typ, ParentID: parentID})
	for _, b := range blockedBy {
		deps = append(deps, domain.Dependency{IssueID: id, DependsOnID: b})
	}
	return domain.CheckIssueGraph(nodes, deps)
}

// RecordWrittenIssue stores an issue Frankie wrote to its source at once, as a
// draft with the next key, its parent and its dependencies, so the key exists
// before the next sync (D174). Intake finds it by source_ref and, the source
// reporting what was written, changes nothing. When the ref is already stored
// (a sync was first) the stored issue is returned and created is false.
func (s *Store) RecordWrittenIssue(ctx context.Context, in WrittenIssue) (is domain.Issue, created bool, err error) {
	in.Status = domain.IssueDraft
	err = s.inTx(ctx, func(q *db.Queries) error {
		if err := q.LockProject(ctx, in.ProjectID); err != nil {
			return mapErr("lock project", err)
		}
		ref := in.SourceRef
		if row, err := q.GetIssueBySourceRef(ctx, db.GetIssueBySourceRefParams{ProjectID: in.ProjectID, SourceRef: &ref}); err == nil {
			is = issueFromRow(row)
			// The sync read the host's blockers as plain ones; the split
			// says how this issue waits for each (D198, D201).
			for _, b := range in.BlockedBy {
				if m := modeOf(in.BlockModes, b); m != domain.DependencyBlocks {
					if err := q.SetIssueDependencyMode(ctx, db.SetIssueDependencyModeParams{IssueID: is.ID, DependsOnID: b, Mode: string(m)}); err != nil {
						return mapErr("set dependency mode", err)
					}
				}
			}
			if in.Plan != nil {
				return tagPlanItem(ctx, q, in.Plan, is)
			}
			if in.Origin != nil { // a sync read the issue first; the request still owns it
				return addAgentIssue(ctx, q, *in.Origin, is.ID)
			}
			return nil
		} else if err = mapErr("get issue by source ref", err); !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := checkNewNode(ctx, q, in.ProjectID, in.Type, in.ParentID, in.BlockedBy); err != nil {
			return fmt.Errorf("store: record written issue: %w", err)
		}
		row, err := createIssue(ctx, q, in.NewIssue)
		if err != nil {
			return err
		}
		if !in.SourceUpdatedAt.IsZero() {
			row.SourceUpdatedAt = &in.SourceUpdatedAt
			if err := q.SetIssueSourceUpdatedAt(ctx, db.SetIssueSourceUpdatedAtParams{ID: row.ID, SourceUpdatedAt: row.SourceUpdatedAt}); err != nil {
				return mapErr("set source updated at", err)
			}
		}
		var added []uuid.UUID
		for _, b := range in.BlockedBy {
			if slices.Contains(added, b) {
				continue
			}
			added = append(added, b)
			if err := q.AddIssueDependency(ctx, db.AddIssueDependencyParams{IssueID: row.ID, DependsOnID: b, Mode: string(modeOf(in.BlockModes, b))}); err != nil {
				return mapErr("add dependency", err)
			}
		}
		is, created = issueFromRow(row), true
		if in.Plan != nil {
			return tagPlanItem(ctx, q, in.Plan, is)
		}
		if in.Origin != nil {
			return addAgentIssue(ctx, q, *in.Origin, is.ID)
		}
		return nil
	})
	return is, created, err
}

// modeOf is how a blocker is waited for: blocks unless the write says otherwise.
func modeOf(modes map[uuid.UUID]domain.DependencyMode, blocker uuid.UUID) domain.DependencyMode {
	if m, ok := modes[blocker]; ok && m.Valid() {
		return m
	}
	return domain.DependencyBlocks
}
