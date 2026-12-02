package activities

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// A repository can belong to several projects (D190), so an Activity that
// knows a repository does not know a project. Each one takes the project from
// what it has that belongs to one: its issue, its release, its change set.

// issueProject is the project an issue belongs to, found by its ID, else by its
// key (a key is unique across projects, its prefix being a project's).
func (a *Activities) issueProject(ctx context.Context, issueID, issueKey string) (domain.Project, error) {
	var (
		issue domain.Issue
		err   error
	)
	if id, perr := uuid.Parse(issueID); perr == nil {
		issue, err = a.Store.GetIssue(ctx, id)
	} else {
		issue, err = a.Store.GetIssueByKey(ctx, issueKey)
	}
	if err != nil {
		return domain.Project{}, err
	}
	return a.Store.GetProject(ctx, issue.ProjectID)
}

// verifyProject is the project a verification runs for, which names the issues
// its failing tests are tagged with: the release's project for a release's
// stage, the issue's for a preview of an issue's run. A preview of a change
// request no run opened has neither, so it is the project the repository is the
// primary of; found is false when there is none (a repository that is only a
// member), and the failures are then tagged with no issue. A release or an issue
// that is gone falls back the same way: the project only names the tags.
func (a *Activities) verifyProject(ctx context.Context, req VerifyRequest) (project domain.Project, found bool, err error) {
	if id, perr := uuid.Parse(req.ReleaseID); perr == nil {
		rel, err := a.Store.GetRelease(ctx, id)
		if err == nil {
			project, err = a.Store.GetProject(ctx, rel.ProjectID)
			return project, err == nil, err
		}
		if !errors.Is(err, store.ErrNotFound) {
			return domain.Project{}, false, err
		}
	}
	if req.IssueKey != "" {
		project, err = a.issueProject(ctx, "", req.IssueKey)
		if err == nil {
			return project, true, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return domain.Project{}, false, err
		}
	}
	project, err = a.Store.ProjectForPrimaryRepo(ctx, req.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Project{}, false, nil
	}
	return project, err == nil, err
}
