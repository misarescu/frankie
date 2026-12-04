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

// SourceIssue is one issue of the tree an issue source reported, as intake hands
// it to SyncIssues (D60).
type SourceIssue struct {
	Ref string // source_ref, e.g. the GitHub issue URL
	// Number is the tracker's number of the issue, set only when the project's
	// tracker keys issues with its own numbers (Capabilities.OwnKeys, D231); a
	// new issue then takes it as its number. Zero allocates the next one.
	Number    int
	Type      domain.IssueType
	Title     string
	Spec      string
	Labels    []string
	CreatedBy string
	// ParentRef is the source's parent; empty, or a ref outside the tree, means a root.
	ParentRef string
	// BlockedBy are the refs this issue waits for; refs outside the tree are ignored.
	BlockedBy []string
	// Status is the status of a new issue (draft or ready); existing issues keep theirs.
	Status domain.IssueStatus
	// ClosedChildRefs are the refs of the sub-issues the source lists as closed.
	// The tree leaves them out, but one Frankie already finished and lost the
	// parent of gets it back (D203).
	ClosedChildRefs []string
	// FileHints are the paths the source's text names (D63); they follow the text.
	FileHints []string
	// UpdatedAt is the source issue's updated_at (zero when the source gives
	// none); a draft keeps it as the precondition of an in-page edit (D153).
	UpdatedAt time.Time
}

// SyncResult reports what SyncIssues did.
type SyncResult struct {
	Issues   map[string]domain.Issue // every synced issue by ref, as stored afterwards
	Created  []string                // keys of new issues
	Warnings []string                // links the sync could not apply
}

// SyncIssues applies a source's issue tree to a project in one transaction under
// the project lock (D60). New refs become issues. A draft takes the source's
// title, spec, labels, type, file hints and flag (D64, D159); once its spec is approved or it
// is ready, the factory's copy is kept. The
// source is authoritative for the parent and the dependencies of the issues it
// reports while it is a draft: each is set to what the tree says (D203). A link that breaks the hierarchy
// rules or would make an issue wait for itself is skipped with a warning, so one
// bad link on the source does not stop the rest.
func (s *Store) SyncIssues(ctx context.Context, projectID uuid.UUID, tree []SourceIssue) (SyncResult, error) {
	res := SyncResult{Issues: make(map[string]domain.Issue, len(tree))}
	err := s.inTx(ctx, func(q *db.Queries) error {
		if err := q.LockProject(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		rows := make(map[string]db.Issue, len(tree))
		inTree := make(map[uuid.UUID]bool, len(tree))
		for _, in := range tree {
			row, created, warn, err := upsertSourceIssue(ctx, q, projectID, in)
			if err != nil {
				return err
			}
			if created {
				res.Created = append(res.Created, row.Key)
			}
			if warn != "" {
				res.Warnings = append(res.Warnings, warn)
			}
			rows[in.Ref] = row
			inTree[row.ID] = true
		}

		nodes, deps, err := projectGraph(ctx, q, projectID)
		if err != nil {
			return err
		}
		g := &syncGraph{nodes: nodes, deps: deps}

		fresh := make(map[uuid.UUID]bool, len(res.Created))
		for _, in := range tree {
			if row := rows[in.Ref]; slices.Contains(res.Created, row.Key) {
				fresh[row.ID] = true
			}
		}
		for _, in := range tree {
			row := rows[in.Ref]
			// A started, merged or released issue keeps its parent whatever the
			// source reports, as it keeps the rest of its copy (D203).
			if row.Status != string(domain.IssueDraft) && !fresh[row.ID] {
				continue
			}
			var want *uuid.UUID
			if p, ok := rows[in.ParentRef]; ok && in.ParentRef != "" && p.ID != row.ID {
				if domain.ValidParent(domain.IssueType(row.Type), domain.IssueType(p.Type)) {
					want = &p.ID
				} else {
					res.Warnings = append(res.Warnings, fmt.Sprintf("%s: a %s cannot sit under the %s %s; left without a parent", row.Key, row.Type, p.Type, p.Key))
				}
			}
			if equalID(row.ParentID, want) {
				continue
			}
			if err := g.setParent(row.ID, want); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: parent not changed: %v", row.Key, err))
				continue
			}
			updated, err := q.SetIssueParent(ctx, db.SetIssueParentParams{ID: row.ID, ParentID: want})
			if err != nil {
				return mapErr("set issue parent", err)
			}
			rows[in.Ref] = updated
		}

		for _, in := range tree {
			parent := rows[in.Ref]
			for _, ref := range in.ClosedChildRefs {
				if err := restoreFinishedChild(ctx, q, g, projectID, parent, ref, &res); err != nil {
					return err
				}
			}
		}

		// Remove stale edges first, so an edge that moved does not look like a cycle.
		want := make(map[uuid.UUID][]uuid.UUID, len(tree))
		for _, in := range tree {
			id := rows[in.Ref].ID
			for _, ref := range in.BlockedBy {
				if b, ok := rows[ref]; ok && b.ID != id && !slices.Contains(want[id], b.ID) {
					want[id] = append(want[id], b.ID)
				}
			}
		}
		// A split's together and released edges are Frankie's alone: the host
		// carries them as plain blockers, and only after the issue exists, so
		// a sync in between must not drop them (D202).
		splitRows, err := q.ListProjectSplitDependencies(ctx, projectID)
		if err != nil {
			return mapErr("list split dependencies", err)
		}
		split := make([]domain.Dependency, len(splitRows))
		for i, r := range splitRows {
			split[i] = domain.Dependency{IssueID: r.IssueID, DependsOnID: r.DependsOnID}
		}
		for _, d := range slices.Clone(g.deps) {
			if inTree[d.IssueID] && !slices.Contains(want[d.IssueID], d.DependsOnID) && !slices.Contains(split, d) {
				if err := q.RemoveIssueDependency(ctx, db.RemoveIssueDependencyParams{IssueID: d.IssueID, DependsOnID: d.DependsOnID}); err != nil {
					return mapErr("remove dependency", err)
				}
				g.removeDep(d)
			}
		}
		for _, in := range tree {
			id := rows[in.Ref].ID
			for _, b := range want[id] {
				d := domain.Dependency{IssueID: id, DependsOnID: b}
				if slices.Contains(g.deps, d) {
					continue
				}
				if err := g.addDep(d); err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("%s: dependency skipped: %v", rows[in.Ref].Key, err))
					continue
				}
				if err := q.AddIssueDependency(ctx, db.AddIssueDependencyParams{IssueID: id, DependsOnID: b, Mode: string(domain.DependencyBlocks)}); err != nil {
					return mapErr("add dependency", err)
				}
			}
		}
		for ref, row := range rows {
			res.Issues[ref] = issueFromRow(row)
		}
		return nil
	})
	if err != nil {
		return SyncResult{}, err
	}
	return res, nil
}

// restoreFinishedChild gives a sub-issue the source lists as closed its parent
// back when Frankie has it started or finished and without one: an earlier sync
// took the parent away while the closed issue was missing from the tree (D203).
func restoreFinishedChild(ctx context.Context, q *db.Queries, g *syncGraph, projectID uuid.UUID, parent db.Issue, ref string, res *SyncResult) error {
	r := ref
	child, err := q.GetIssueBySourceRef(ctx, db.GetIssueBySourceRefParams{ProjectID: projectID, SourceRef: &r})
	if err = mapErr("get issue by source ref", err); errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if child.ParentID != nil || child.ID == parent.ID || child.Status == string(domain.IssueDraft) ||
		!domain.ValidParent(domain.IssueType(child.Type), domain.IssueType(parent.Type)) {
		return nil
	}
	if err := g.setParent(child.ID, &parent.ID); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s: parent not restored: %v", child.Key, err))
		return nil
	}
	if _, err := q.SetIssueParent(ctx, db.SetIssueParentParams{ID: child.ID, ParentID: &parent.ID}); err != nil {
		return mapErr("set issue parent", err)
	}
	return nil
}

// upsertSourceIssue creates the issue for a ref, or refreshes a draft from the
// source. A type change that its existing children would not fit is not applied.
func upsertSourceIssue(ctx context.Context, q *db.Queries, projectID uuid.UUID, in SourceIssue) (row db.Issue, created bool, warn string, err error) {
	ref := in.Ref
	row, err = q.GetIssueBySourceRef(ctx, db.GetIssueBySourceRefParams{ProjectID: projectID, SourceRef: &ref})
	if err = mapErr("get issue by source ref", err); errors.Is(err, ErrNotFound) {
		row, err = createIssue(ctx, q, NewIssue{ProjectID: projectID, Type: in.Type, Title: in.Title, Spec: in.Spec,
			Status: in.Status, SourceRef: in.Ref, Number: in.Number, Labels: in.Labels, CreatedBy: in.CreatedBy, FileHints: in.FileHints})
		if err == nil && !in.UpdatedAt.IsZero() {
			row.SourceUpdatedAt = &in.UpdatedAt
			err = mapErr("set source updated at", q.SetIssueSourceUpdatedAt(ctx, db.SetIssueSourceUpdatedAtParams{ID: row.ID, SourceUpdatedAt: row.SourceUpdatedAt}))
		}
		return row, err == nil, "", err
	}
	if err != nil || row.Status != string(domain.IssueDraft) {
		return row, false, "", err
	}
	typ := in.Type
	if typ != domain.IssueType(row.Type) {
		children, err := q.ListIssueChildren(ctx, &row.ID)
		if err != nil {
			return row, false, "", mapErr("list children", err)
		}
		for _, c := range children {
			if !domain.ValidParent(domain.IssueType(c.Type), typ) {
				warn = fmt.Sprintf("%s: stays a %s: its child %s (a %s) cannot sit under a %s", row.Key, row.Type, c.Key, c.Type, typ)
				typ = domain.IssueType(row.Type)
				break
			}
		}
	}
	flag := domain.FlagFor(typ, domain.ExtractFlag(in.Spec))
	if row.Title == in.Title && row.Spec == in.Spec && slices.Equal(row.Labels, nonNil(in.Labels)) && row.Type == string(typ) &&
		slices.Equal(row.FileHints, nonNil(in.FileHints)) && row.FlagName == flag {
		if !in.UpdatedAt.IsZero() && (row.SourceUpdatedAt == nil || !row.SourceUpdatedAt.Equal(in.UpdatedAt)) {
			// Only the source's clock moved (a comment, a label elsewhere): keep the
			// edit precondition current without touching the draft.
			row.SourceUpdatedAt = &in.UpdatedAt
			err = mapErr("set source updated at", q.SetIssueSourceUpdatedAt(ctx, db.SetIssueSourceUpdatedAtParams{ID: row.ID, SourceUpdatedAt: row.SourceUpdatedAt}))
		}
		return row, false, warn, err
	}
	var at *time.Time
	if !in.UpdatedAt.IsZero() {
		at = &in.UpdatedAt
	}
	row, err = q.UpdateDraftIssueFromSource(ctx, db.UpdateDraftIssueFromSourceParams{ID: row.ID, Title: in.Title, Spec: in.Spec,
		Labels: nonNil(in.Labels), Type: string(typ), FileHints: nonNil(in.FileHints), FlagName: flag, SourceUpdatedAt: at})
	if err = mapErr("update issue from source", err); err != nil {
		return row, false, warn, err
	}
	row, err = syncIssueRepository(ctx, q, row)
	return row, false, warn, err
}

// syncGraph is the project's graph in memory, so each change is checked before
// it is written.
type syncGraph struct {
	nodes []domain.IssueNode
	deps  []domain.Dependency
}

func (g *syncGraph) setParent(id uuid.UUID, parent *uuid.UUID) error {
	for i := range g.nodes {
		if g.nodes[i].ID != id {
			continue
		}
		old := g.nodes[i].ParentID
		g.nodes[i].ParentID = parent
		if err := domain.CheckIssueGraph(g.nodes, g.deps); err != nil {
			g.nodes[i].ParentID = old
			return err
		}
	}
	return nil
}

func (g *syncGraph) addDep(d domain.Dependency) error {
	g.deps = append(g.deps, d)
	if err := domain.CheckIssueGraph(g.nodes, g.deps); err != nil {
		g.deps = g.deps[:len(g.deps)-1]
		return err
	}
	return nil
}

func (g *syncGraph) removeDep(d domain.Dependency) {
	g.deps = slices.DeleteFunc(g.deps, func(x domain.Dependency) bool { return x == d })
}

func equalID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
