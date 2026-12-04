package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// ErrRepositoryHasIssues is returned when deleting or unlinking a repository
// that issues name with a `Repo:` line (D189): they would lose the repository
// their change is made in.
var ErrRepositoryHasIssues = errors.New("store: issues name the repository")

// syncIssueRepository sets the issue's repository from the `Repo:` line of its
// text (D189): the project's linked repository of that name, compared without
// regard to case, or none when the text names none or names one the project
// does not link (starting such an issue is refused, checkReposForStart). It
// returns the row as it is afterwards.
func syncIssueRepository(ctx context.Context, q *db.Queries, row db.Issue) (db.Issue, error) {
	var want *uuid.UUID
	if name := domain.ExtractRepo(row.Spec); name != "" {
		repos, err := listProjectRepos(ctx, q, row.ProjectID)
		if err != nil {
			return row, err
		}
		if i := slices.IndexFunc(repos, func(r ProjectRepo) bool { return strings.EqualFold(r.FullName, name) }); i >= 0 {
			want = &repos[i].RepositoryID
		}
	}
	if equalID(row.RepositoryID, want) {
		return row, nil
	}
	out, err := q.SetIssueRepository(ctx, db.SetIssueRepositoryParams{ID: row.ID, RepositoryID: want})
	if err != nil {
		return row, mapErr("set issue repository", err)
	}
	return out, nil
}

// checkReposForStart refuses to start an issue, or an issue under it, whose
// text names a repository the project does not link (D189). A repository linked
// since the issue was read is taken now. Issues that already run or finished
// are left alone, and so are parents, which only group their children (D62).
func checkReposForStart(ctx context.Context, q *db.Queries, is db.Issue) error {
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
	for _, r := range sub {
		switch domain.IssueStatus(r.Status) {
		case domain.IssueDraft, domain.IssueRefining, domain.IssueReady, domain.IssueFailed:
		default:
			continue
		}
		name := domain.ExtractRepo(r.Spec)
		if name == "" || hasChildren[r.ID] {
			continue
		}
		if r, err = syncIssueRepository(ctx, q, r); err != nil {
			return err
		}
		if r.RepositoryID != nil {
			continue
		}
		p, err := q.GetProject(ctx, r.ProjectID)
		if err != nil {
			return mapErr("get project", err)
		}
		return fmt.Errorf("store: start %s: %w: %s names the repository %q, which project %s does not link: link it in the project's settings, or fix its `Repo: <owner/name>` line",
			is.Key, ErrConflict, r.Key, name, p.Name)
	}
	return nil
}

// SplitNeededError refuses to start stories whose text names several of the
// project's repositories and chooses none with a `Repo:` line (D198): their
// work spans repositories, so a person splits them into one sub-issue per
// repository first. It wraps ErrConflict. Stories are the offending issues, as
// stored, so a caller can start the planner on those that have no proposal yet.
type SplitNeededError struct {
	Start   string // the key the start was asked on
	Stories []domain.Issue
	Names   map[string][]string // each story's key to the repositories its text names
}

func (e *SplitNeededError) Error() string {
	parts := make([]string, len(e.Stories))
	for i, st := range e.Stories {
		parts[i] = fmt.Sprintf("%s names %s", st.Key, strings.Join(e.Names[st.Key], " and "))
	}
	return fmt.Sprintf("store: start %s: %v: %s, so its work spans repositories: split it into one sub-issue per repository first (Split across repositories on its page)",
		e.Start, ErrConflict, strings.Join(parts, "; "))
}

func (e *SplitNeededError) Unwrap() error { return ErrConflict }

// checkSplitForStart refuses to start an issue, or an issue under it, that is a
// leaf (not a bug, whatever its type label, D214) whose text names several
// linked repositories and no `Repo:` line (D198). An issue already split has
// children and is not asked again; one whose split waits in the inbox is
// refused until it is decided.
func checkSplitForStart(ctx context.Context, q *db.Queries, is db.Issue) error {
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
	var linked []string
	out := &SplitNeededError{Start: is.Key, Names: map[string][]string{}}
	for _, r := range sub {
		switch domain.IssueStatus(r.Status) {
		case domain.IssueDraft, domain.IssueReady, domain.IssueFailed:
		default:
			continue
		}
		if domain.IssueType(r.Type) == domain.IssueBug || hasChildren[r.ID] || domain.ExtractRepo(r.Spec) != "" {
			continue
		}
		if linked == nil {
			repos, err := listProjectRepos(ctx, q, r.ProjectID)
			if err != nil {
				return err
			}
			for _, pr := range repos {
				linked = append(linked, pr.FullName)
			}
		}
		if names := domain.NamedRepos(r.Spec, linked); len(names) >= 2 {
			out.Stories = append(out.Stories, issueFromRow(r))
			out.Names[r.Key] = names
		}
	}
	if len(out.Stories) > 0 {
		return out
	}
	return nil
}

// checkRepositoryFree refuses to take a repository from issues that name it
// (D189): with projectID, those of that project that have not ended (unlinking
// it), else any (deleting it).
func checkRepositoryFree(ctx context.Context, q *db.Queries, repositoryID uuid.UUID, projectID *uuid.UUID) error {
	n, err := q.CountIssuesOfRepository(ctx, db.CountIssuesOfRepositoryParams{RepositoryID: &repositoryID, ProjectID: projectID, OpenOnly: projectID != nil})
	if err != nil {
		return mapErr("count issues of repository", err)
	}
	if n > 0 {
		return fmt.Errorf("store: %w: %d of them", ErrRepositoryHasIssues, n)
	}
	return nil
}
