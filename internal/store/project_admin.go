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

// SettingProjectName names the rename of a project in a change record (D183).
const SettingProjectName = "name"

// MaxProjectNameLen bounds a project's display name.
const MaxProjectNameLen = 100

// ErrProjectBusy is returned when deleting a project that still has work moving
// (D183). The error is a *ProjectBusyError that says what.
var ErrProjectBusy = errors.New("store: the project has work in progress")

// ErrBadProjectName is returned for an empty or too long project name.
var ErrBadProjectName = errors.New("store: a project name is 1 to 100 characters")

// ProjectBlockers counts what keeps a project from being deleted.
type ProjectBlockers struct {
	OpenIssues         int // not merged, released, failed or canceled
	ActiveRuns         int // pending or running, of an issue, release or flag rollout
	OpenChangeRequests int // open, so in or waiting for the merge queue
	ActiveChangeSets   int // pending, admitted, ready or merging
	ActiveReleases     int // pending or in progress
}

// Any says whether something blocks the delete.
func (b ProjectBlockers) Any() bool { return len(b.Reasons()) > 0 }

// Reasons lists what blocks, one clause each, in the order the page shows them.
func (b ProjectBlockers) Reasons() []string {
	var out []string
	add := func(n int, one, many string) {
		switch {
		case n == 1:
			out = append(out, "1 "+one)
		case n > 1:
			out = append(out, fmt.Sprintf("%d %s", n, many))
		}
	}
	add(b.OpenIssues, "issue that is not merged, released, failed or canceled", "issues that are not merged, released, failed or canceled")
	add(b.ActiveRuns, "run in progress", "runs in progress")
	add(b.OpenChangeRequests, "open change request", "open change requests")
	add(b.ActiveChangeSets, "change set being merged", "change sets being merged")
	add(b.ActiveReleases, "release in progress", "releases in progress")
	return out
}

// ProjectBusyError carries what blocked a delete.
type ProjectBusyError struct{ Blockers ProjectBlockers }

func (e *ProjectBusyError) Error() string {
	return "store: the project has work in progress: " + strings.Join(e.Blockers.Reasons(), ", ")
}

func (e *ProjectBusyError) Unwrap() error { return ErrProjectBusy }

// ProjectOverview is what the Settings > Projects page shows of a project
// beside its repositories (D183).
type ProjectOverview struct {
	ProjectID uuid.UUID
	// IssuesByStatus counts the project's issues by status.
	IssuesByStatus map[domain.IssueStatus]int
	// MemberOverrides counts the project's members (D187; the name is from D173, when only overrides were rows).
	MemberOverrides int
}

// Total counts every issue.
func (o ProjectOverview) Total() int {
	n := 0
	for _, c := range o.IssuesByStatus {
		n += c
	}
	return n
}

// Open counts the issues that are not merged, released, failed or canceled.
func (o ProjectOverview) Open() int {
	n := 0
	for s, c := range o.IssuesByStatus {
		if !isClosedIssueStatus(s) {
			n += c
		}
	}
	return n
}

func isClosedIssueStatus(s domain.IssueStatus) bool {
	switch s {
	case domain.IssueMerged, domain.IssueReleased, domain.IssueDone, domain.IssueFailed, domain.IssueCanceled:
		return true
	}
	return false
}

// ListProjectOverviews returns the issue counts and override counts of every
// project that has any, by project.
func (s *Store) ListProjectOverviews(ctx context.Context) (map[uuid.UUID]ProjectOverview, error) {
	issues, err := s.q.ListProjectIssueCounts(ctx)
	if err != nil {
		return nil, mapErr("count project issues", err)
	}
	members, err := s.q.ListProjectMemberCounts(ctx)
	if err != nil {
		return nil, mapErr("count project members", err)
	}
	out := map[uuid.UUID]ProjectOverview{}
	get := func(id uuid.UUID) ProjectOverview {
		o, ok := out[id]
		if !ok {
			o = ProjectOverview{ProjectID: id, IssuesByStatus: map[domain.IssueStatus]int{}}
		}
		return o
	}
	for _, r := range issues {
		o := get(r.ProjectID)
		o.IssuesByStatus[domain.IssueStatus(r.Status)] = int(r.N)
		out[r.ProjectID] = o
	}
	for _, r := range members {
		o := get(r.ProjectID)
		o.MemberOverrides = int(r.N)
		out[r.ProjectID] = o
	}
	return out, nil
}

// RenameProject sets a project's display name and records who did it. The key
// prefix never changes: issue keys and branches use it (D22). A name another
// project has is ErrConflict; an empty or long one ErrBadProjectName. Setting
// the name it has records nothing.
func (s *Store) RenameProject(ctx context.Context, id uuid.UUID, name, by string) (domain.Project, error) {
	name = strings.TrimSpace(name)
	switch {
	case strings.TrimSpace(by) == "":
		return domain.Project{}, errors.New("store: rename project: empty actor")
	case name == "" || len([]rune(name)) > MaxProjectNameLen:
		return domain.Project{}, ErrBadProjectName
	}
	var out domain.Project
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.LockProjectRow(ctx, id)
		if err != nil {
			return mapErr("lock project", err)
		}
		out = projectFromRow(cur)
		if cur.Name == name {
			return nil
		}
		row, err := q.RenameProject(ctx, db.RenameProjectParams{ID: id, Name: name})
		if err != nil {
			return mapErr("rename project", err)
		}
		out = projectFromRow(row)
		return recordChange(ctx, q, id, SettingProjectName, cur.Name, name, by)
	})
	return out, err
}

// ProjectDeleteBlockers says what keeps the project from being deleted now.
func (s *Store) ProjectDeleteBlockers(ctx context.Context, id uuid.UUID) (ProjectBlockers, error) {
	return projectBlockers(ctx, s.q, id)
}

func projectBlockers(ctx context.Context, q *db.Queries, id uuid.UUID) (ProjectBlockers, error) {
	r, err := q.ProjectDeleteBlockers(ctx, id)
	if err != nil {
		return ProjectBlockers{}, mapErr("count what blocks a project delete", err)
	}
	return ProjectBlockers{OpenIssues: int(r.OpenIssues), ActiveRuns: int(r.ActiveRuns), OpenChangeRequests: int(r.OpenChangeRequests),
		ActiveChangeSets: int(r.ActiveChangeSets), ActiveReleases: int(r.ActiveReleases)}, nil
}

// DeleteProject removes a project with its history: its issues and their runs,
// change requests, releases, flags, members and setting changes. It is refused
// with a *ProjectBusyError (ErrProjectBusy) while anything of it is moving
// (ProjectBlockers); a run that is not active has no workflow left, so no
// Temporal workflow is orphaned (invariant 8). The repositories of the project
// are unlinked, not deleted: they stay registered, free to join a project
// (D183). The project row is locked first, so no issue is created meanwhile.
func (s *Store) DeleteProject(ctx context.Context, id uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, id); err != nil {
			return mapErr("lock project", err)
		}
		b, err := projectBlockers(ctx, q, id)
		if err != nil {
			return err
		}
		if b.Any() {
			return &ProjectBusyError{Blockers: b}
		}
		steps := []struct {
			name string
			run  func(context.Context, uuid.UUID) error
		}{
			{"run children", q.PurgeProjectRunChildren},
			{"change requests", q.PurgeProjectChangeRequests},
			{"change sets", q.PurgeProjectChangeSets},
			{"step runs", q.PurgeProjectStepRuns},
			{"runs", q.PurgeProjectRuns},
			{"flags", q.PurgeProjectFlags},
			{"verify runs", q.PurgeProjectVerify},
			{"release children", q.PurgeProjectReleaseChildren},
			{"releases", q.PurgeProjectReleases},
			{"issue links", q.PurgeProjectIssueLinks},
			{"issues", q.PurgeProjectIssues},
			{"setting changes", q.PurgeProjectSettingChanges},
			{"members", q.PurgeProjectMembers},
			{"project", q.DeleteProject},
		}
		for _, st := range steps {
			if err := st.run(ctx, id); err != nil {
				return mapErr("delete project "+st.name, err)
			}
		}
		return nil
	})
}
