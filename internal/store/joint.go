package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// ErrInvalidJointGroup marks a change set across issues that cannot be made as
// declared, which its sub-issues' author must fix (D199).
var ErrInvalidJointGroup = errors.New("invalid change set across issues")

// JointGroupFor returns the change set across issues an issue belongs to
// (D199): the sub-issues of its story joined to it by `together` dependencies,
// transitively, each with its repository and its place in the project's merge
// order, in that order. Nil when the issue has no such partner. Two members in
// one repository are an error: the second could never hold its queue's head
// while the first does (D179), so the change set would wait for nothing.
func (s *Store) JointGroupFor(ctx context.Context, is domain.Issue) (*domain.JointGroup, error) {
	if is.ParentID == nil {
		return nil, nil
	}
	rows, err := s.q.ListDependenciesUnder(ctx, is.ParentID)
	if err != nil {
		return nil, mapErr("list dependencies under a story", err)
	}
	deps := make([]domain.Dependency, len(rows))
	for i, r := range rows {
		deps[i] = domain.Dependency{IssueID: r.IssueID, DependsOnID: r.DependsOnID, Mode: domain.DependencyMode(r.Mode)}
	}
	ids := domain.TogetherComponent(is.ID, deps)
	if len(ids) < 2 {
		return nil, nil
	}
	wait := make([]domain.WaitEdge, len(deps))
	for i, d := range deps {
		wait[i] = domain.WaitEdge{Waiter: d.IssueID.String(), Blocker: d.DependsOnID.String(), Mode: d.WaitMode()}
	}
	if cycle := domain.JointDeadlock(wait, is.ID.String()); cycle != nil {
		return nil, s.deadlockError(ctx, cycle)
	}
	repos, err := s.ListProjectRepos(ctx, is.ProjectID)
	if err != nil {
		return nil, err
	}
	group := &domain.JointGroup{StoryID: *is.ParentID}
	byRepo := map[string]string{}
	for _, id := range ids {
		m := is
		if id != is.ID {
			if m, err = s.GetIssue(ctx, id); err != nil {
				return nil, err
			}
		}
		if m.Status == domain.IssueCanceled {
			return nil, fmt.Errorf("store: %w: %s is in a change set with %s, which is canceled, so the set could never merge", ErrInvalidJointGroup, is.Key, m.Key)
		}
		pr, ok := projectRepoOf(repos, m)
		if !ok {
			return nil, fmt.Errorf("store: %w: %s is in a change set across issues, but its repository is not one of its project's", ErrInvalidJointGroup, m.Key)
		}
		if other, dup := byRepo[pr.FullName]; dup {
			return nil, fmt.Errorf("store: %w: %s and %s are in one change set but both change %s: a change set has one change request per repository", ErrInvalidJointGroup, other, m.Key, pr.FullName)
		}
		byRepo[pr.FullName] = m.Key
		group.Members = append(group.Members, domain.JointMember{IssueID: m.ID, Key: m.Key, Repo: pr.FullName, Position: pr.Position})
	}
	slices.SortFunc(group.Members, func(a, b domain.JointMember) int {
		return cmp.Or(cmp.Compare(a.Position, b.Position), strings.Compare(a.Key, b.Key))
	})
	return group, nil
}

// deadlockError words a cycle of change sets in issue keys.
func (s *Store) deadlockError(ctx context.Context, cycle [][]string) error {
	named := make([][]string, len(cycle))
	for i, g := range cycle {
		for _, id := range g {
			key := id
			if u, err := uuid.Parse(id); err == nil {
				if is, err := s.GetIssue(ctx, u); err == nil {
					key = is.Key
				}
			}
			named[i] = append(named[i], key)
		}
	}
	return fmt.Errorf("store: %w: %w", ErrInvalidJointGroup, domain.DeadlockError(named))
}

// projectRepoOf is the project repository an issue's change is made in: the one
// it names, else the primary.
func projectRepoOf(repos []ProjectRepo, is domain.Issue) (ProjectRepo, bool) {
	for _, r := range repos {
		if (is.RepositoryID != nil && r.RepositoryID == *is.RepositoryID) || (is.RepositoryID == nil && r.Primary) {
			return r, true
		}
	}
	return ProjectRepo{}, false
}

// ReleasedDependencies tells what an issue that waits for the release of others
// (`released` dependencies, D191) is to move to: for each such blocker the
// repositories its change merged in, each with the version the first release
// that carried it gave it, or, where no version was made (no release agent, or
// a repository that declares no stage, D199), the commit the merge made.
func (s *Store) ReleasedDependencies(ctx context.Context, issueID uuid.UUID) ([]domain.ReleasedDependency, error) {
	modes, err := s.q.ListIssueDependencyModes(ctx, issueID)
	if err != nil {
		return nil, mapErr("list issue dependency modes", err)
	}
	var out []domain.ReleasedDependency
	for _, m := range modes {
		if domain.DependencyMode(m.Mode) != domain.DependencyReleased {
			continue
		}
		blocker, err := s.GetIssue(ctx, m.DependsOnID)
		if err != nil {
			return nil, err
		}
		crs, err := s.ListChangeRequestsForIssue(ctx, blocker.ID)
		if err != nil {
			return nil, err
		}
		versions, err := s.q.ListIssueReleasedVersions(ctx, blocker.ID)
		if err != nil {
			return nil, mapErr("list released versions", err)
		}
		var merged []domain.ReleasedDependency
		for _, cr := range crs {
			if cr.Status != string(domain.ChangeRequestMerged) || slices.ContainsFunc(merged, func(d domain.ReleasedDependency) bool { return d.Repo == cr.Repo }) {
				continue
			}
			d := domain.ReleasedDependency{Key: blocker.Key, Title: blocker.Title, Repo: cr.Repo, SHA: cr.MergeSHA}
			if i := slices.IndexFunc(versions, func(v db.ListIssueReleasedVersionsRow) bool { return v.Repo == cr.Repo }); i >= 0 {
				d.Version, d.SHA = versions[i].Version, cmp.Or(versions[i].Sha, cr.MergeSHA)
			}
			merged = append(merged, d)
		}
		if len(merged) == 0 {
			merged = append(merged, domain.ReleasedDependency{Key: blocker.Key, Title: blocker.Title})
		}
		out = append(out, merged...)
	}
	return out, nil
}

// HasReleasedDependentsWaiting says whether an issue that is not merged waits
// for this one's release (a `released` dependency, D191, D199).
func (s *Store) HasReleasedDependentsWaiting(ctx context.Context, issueID uuid.UUID) (bool, error) {
	waiting, err := s.q.HasReleasedDependentsWaiting(ctx, issueID)
	if err != nil {
		return false, mapErr("check released dependents", err)
	}
	return waiting, nil
}

// MarkReleaseNotNeeded records that the project's merged issues whose merged
// change requests all are in repos need no release (D199): the release that
// would carry them declares no stage for those repositories. It returns the
// issues marked. Marking again marks nothing.
func (s *Store) MarkReleaseNotNeeded(ctx context.Context, projectID uuid.UUID, repos []string) ([]uuid.UUID, error) {
	if len(repos) == 0 {
		return nil, errors.New("store: mark release not needed: no repositories")
	}
	ids, err := s.q.MarkReleaseNotNeeded(ctx, db.MarkReleaseNotNeededParams{ProjectID: projectID, Repos: repos})
	if err != nil {
		return nil, mapErr("mark release not needed", err)
	}
	return ids, nil
}
