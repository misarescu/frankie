package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

var (
	// ErrPrimaryRepository is returned when unlinking a project's primary
	// repository, which carries its issues and its .factory/ (D172).
	ErrPrimaryRepository = errors.New("store: the primary repository cannot be unlinked")
	// ErrLastRepository is returned when unlinking a project's only repository.
	ErrLastRepository = errors.New("store: a project keeps at least one repository")
	// ErrRepositoryLinked is returned when linking a repository the project
	// already has. A repository can belong to several projects (D190), but to
	// each once.
	ErrRepositoryLinked = errors.New("store: the repository is linked to this project already")
	// ErrPrimaryElsewhere is returned when a project with no repository would
	// take as its primary one that is the primary of another project: a
	// repository's issues and .factory/ serve one project, and the others link
	// it as a member (D190).
	ErrPrimaryElsewhere = errors.New("store: the repository is the primary of another project")
	// ErrBadOrder is returned when a new order does not list each linked
	// repository exactly once.
	ErrBadOrder = errors.New("store: the order must list every linked repository once")
)

// Setting names recorded when a project's repositories change (D172), listed
// with the other changes made in the project's settings.
const (
	SettingRepositoryLinked   = "repository_linked"
	SettingRepositoryUnlinked = "repository_unlinked"
	SettingRepositoryOrder    = "repository_order"
)

// ProjectRepo is one repository linked to a project, in the project's declared
// order (D172). The merge queue and later steps follow Position; the primary is
// the one whose issues and .factory/ the project uses.
type ProjectRepo struct {
	RepositoryID   uuid.UUID
	ConnectionID   uuid.UUID
	ConnectionName string
	Provider       domain.GitProviderKind
	FullName       string
	CloneURL       string
	BaseBranch     string
	Primary        bool
	Position       int
}

func projectRepoFromRow(r db.ListProjectRepositoriesRow) ProjectRepo {
	return ProjectRepo{
		RepositoryID:   r.RepositoryID,
		ConnectionID:   r.ConnectionID,
		ConnectionName: r.ConnectionName,
		Provider:       domain.GitProviderKind(r.ConnectionProvider),
		FullName:       r.FullName,
		CloneURL:       r.CloneUrl,
		BaseBranch:     r.BaseBranch,
		Primary:        r.IsPrimary,
		Position:       int(r.Position),
	}
}

// ListProjectRepos lists a project's linked repositories in their declared order.
func (s *Store) ListProjectRepos(ctx context.Context, projectID uuid.UUID) ([]ProjectRepo, error) {
	return listProjectRepos(ctx, s.q, projectID)
}

func listProjectRepos(ctx context.Context, q *db.Queries, projectID uuid.UUID) ([]ProjectRepo, error) {
	rows, err := q.ListProjectRepositories(ctx, projectID)
	if err != nil {
		return nil, mapErr("list project repositories", err)
	}
	out := make([]ProjectRepo, len(rows))
	for i, r := range rows {
		out[i] = projectRepoFromRow(r)
	}
	return out, nil
}

// ProjectForPrimaryRepo finds the project a repository is the primary of,
// case-insensitively by full name. A repository is the primary of at most one
// project, however many projects link it (D190), so the answer is unique. A
// project named after the repository with no repository row (the
// configuration-seeded kind) is found by its name. It is for what only knows
// the repository a release was asked on, which is its project's primary;
// whatever has an issue, a run, a release or a change set takes the project
// from that.
func (s *Store) ProjectForPrimaryRepo(ctx context.Context, fullName string) (domain.Project, error) {
	fullName = strings.TrimSpace(fullName)
	row, err := s.q.GetProjectForPrimaryRepository(ctx, fullName)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.GetProjectByName(ctx, fullName)
	}
	if err != nil {
		return domain.Project{}, mapErr("get project for primary repository", err)
	}
	return projectFromRow(row), nil
}

// ProjectsForRepo lists every project that links a repository, primary or
// member, by name (D190). Empty when none does.
func (s *Store) ProjectsForRepo(ctx context.Context, fullName string) ([]domain.Project, error) {
	rows, err := s.q.ListProjectsForRepository(ctx, strings.TrimSpace(fullName))
	if err != nil {
		return nil, mapErr("list projects for repository", err)
	}
	out := make([]domain.Project, len(rows))
	for i, r := range rows {
		out[i] = projectFromRow(r)
	}
	return out, nil
}

// LinkRepositoryToProject links a registered repository to a project, last in
// the project's order, and records who did it. It is the primary only when the
// project has no repository yet, and then only if no other project has it as
// its primary (ErrPrimaryElsewhere). A repository can belong to several
// projects (D190), the primary of one and a member of the others: linking one
// the project has already fails with ErrRepositoryLinked. It returns the
// project's repositories.
func (s *Store) LinkRepositoryToProject(ctx context.Context, projectID, repositoryID uuid.UUID, by string) ([]ProjectRepo, error) {
	if strings.TrimSpace(by) == "" {
		return nil, errors.New("store: link repository: empty actor")
	}
	var out []ProjectRepo
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		repo, err := q.GetRepository(ctx, repositoryID)
		if err != nil {
			return mapErr("get repository", err)
		}
		if err := appendRepository(ctx, q, projectID, repo.ID, repo.FullName); err != nil {
			return err
		}
		if err := recordChange(ctx, q, projectID, SettingRepositoryLinked, "", repo.FullName, by); err != nil {
			return err
		}
		out, err = listProjectRepos(ctx, q, projectID)
		return err
	})
	return out, err
}

// appendRepository links a repository to a project last in its order, as the
// primary when the project has none. It refuses one the project has, and one
// that is another project's primary as this project's own.
func appendRepository(ctx context.Context, q *db.Queries, projectID, repositoryID uuid.UUID, fullName string) error {
	if _, err := q.GetProjectRepositoryLink(ctx, db.GetProjectRepositoryLinkParams{ProjectID: projectID, RepositoryID: repositoryID}); err == nil {
		return fmt.Errorf("store: link repository %s: %w", fullName, ErrRepositoryLinked)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return mapErr("get repository link", err)
	}
	existing, err := q.CountProjectRepositories(ctx, projectID)
	if err != nil {
		return mapErr("count project repositories", err)
	}
	if existing == 0 {
		if _, err := q.GetPrimaryLinkOfRepository(ctx, repositoryID); err == nil {
			return fmt.Errorf("store: link repository %s: %w", fullName, ErrPrimaryElsewhere)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return mapErr("get repository primary link", err)
		}
	}
	position, err := q.NextProjectRepositoryPosition(ctx, projectID)
	if err != nil {
		return mapErr("next repository position", err)
	}
	return mapErr("link project repository", q.LinkProjectRepository(ctx, db.LinkProjectRepositoryParams{
		ProjectID:    projectID,
		RepositoryID: repositoryID,
		IsPrimary:    existing == 0,
		Position:     position,
	}))
}

// UnlinkRepositoryFromProject unlinks a non-primary repository from a project
// and records who did it. The primary cannot be unlinked (ErrPrimaryRepository),
// nor can the project's last repository (ErrLastRepository). The remaining
// repositories keep their order, renumbered from 0. It returns them.
func (s *Store) UnlinkRepositoryFromProject(ctx context.Context, projectID, repositoryID uuid.UUID, by string) ([]ProjectRepo, error) {
	if strings.TrimSpace(by) == "" {
		return nil, errors.New("store: unlink repository: empty actor")
	}
	var out []ProjectRepo
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		cur, err := listProjectRepos(ctx, q, projectID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(cur, func(r ProjectRepo) bool { return r.RepositoryID == repositoryID })
		if i < 0 {
			return fmt.Errorf("store: unlink repository: %w", ErrNotFound)
		}
		switch {
		case cur[i].Primary:
			return fmt.Errorf("store: unlink repository %s: %w", cur[i].FullName, ErrPrimaryRepository)
		case len(cur) == 1:
			return fmt.Errorf("store: unlink repository %s: %w", cur[i].FullName, ErrLastRepository)
		}
		if err := checkRepositoryFree(ctx, q, repositoryID, &projectID); err != nil {
			return fmt.Errorf("store: unlink repository %s: %w", cur[i].FullName, err)
		}
		if _, err := q.UnlinkProjectRepository(ctx, db.UnlinkProjectRepositoryParams{ProjectID: projectID, RepositoryID: repositoryID}); err != nil {
			return mapErr("unlink project repository", err)
		}
		if err := recordChange(ctx, q, projectID, SettingRepositoryUnlinked, cur[i].FullName, "", by); err != nil {
			return err
		}
		if err := setPositions(ctx, q, projectID, slices.Delete(slices.Clone(cur), i, i+1)); err != nil {
			return err
		}
		out, err = listProjectRepos(ctx, q, projectID)
		return err
	})
	return out, err
}

// ReorderProjectRepositories sets a project's repository order from a list of
// every linked repository's ID, first to last, and records who did it. A list
// that misses or repeats one, or names one the project does not have, is
// ErrBadOrder. Changing nothing records nothing. It returns the new order.
func (s *Store) ReorderProjectRepositories(ctx context.Context, projectID uuid.UUID, ids []uuid.UUID, by string) ([]ProjectRepo, error) {
	if strings.TrimSpace(by) == "" {
		return nil, errors.New("store: reorder repositories: empty actor")
	}
	var out []ProjectRepo
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		cur, err := listProjectRepos(ctx, q, projectID)
		if err != nil {
			return err
		}
		next := make([]ProjectRepo, 0, len(cur))
		for _, id := range ids {
			i := slices.IndexFunc(cur, func(r ProjectRepo) bool { return r.RepositoryID == id })
			if i < 0 || slices.ContainsFunc(next, func(r ProjectRepo) bool { return r.RepositoryID == id }) {
				return fmt.Errorf("store: reorder repositories: %w", ErrBadOrder)
			}
			next = append(next, cur[i])
		}
		if len(next) != len(cur) {
			return fmt.Errorf("store: reorder repositories: %w", ErrBadOrder)
		}
		if slices.EqualFunc(cur, next, func(a, b ProjectRepo) bool { return a.RepositoryID == b.RepositoryID }) {
			out = cur
			return nil
		}
		if err := setPositions(ctx, q, projectID, next); err != nil {
			return err
		}
		if err := recordChange(ctx, q, projectID, SettingRepositoryOrder, repoNames(cur), repoNames(next), by); err != nil {
			return err
		}
		out, err = listProjectRepos(ctx, q, projectID)
		return err
	})
	return out, err
}

func setPositions(ctx context.Context, q *db.Queries, projectID uuid.UUID, in []ProjectRepo) error {
	for i, r := range in {
		if _, err := q.SetProjectRepositoryPosition(ctx, db.SetProjectRepositoryPositionParams{
			ProjectID: projectID, RepositoryID: r.RepositoryID, Position: int32(i),
		}); err != nil {
			return mapErr("set repository position", err)
		}
	}
	return nil
}

func repoNames(in []ProjectRepo) string {
	names := make([]string, len(in))
	for i, r := range in {
		names[i] = r.FullName
	}
	return strings.Join(names, ", ")
}

func recordChange(ctx context.Context, q *db.Queries, projectID uuid.UUID, setting, from, to, by string) error {
	_, err := q.CreateProjectSettingChange(ctx, db.CreateProjectSettingChangeParams{
		ID: domain.NewID(), ProjectID: projectID, Setting: setting, OldValue: from, NewValue: to, ChangedBy: by,
	})
	return mapErr("record setting change", err)
}
