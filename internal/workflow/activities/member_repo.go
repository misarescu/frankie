package activities

import (
	"context"
	"errors"

	"github.com/misarescu/frankie/internal/store"
)

// isMemberRepo reports whether repo is linked to a project as a member, not as
// its primary (M15, D175). A release is of the project's primary repository
// (D114): a merge into a member asks for none until releases record every
// repository's commit. A repository no project links is no member.
func (a *Activities) isMemberRepo(ctx context.Context, repo string) (bool, error) {
	project, err := a.Store.ProjectForRepo(ctx, repo)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	repos, err := a.Store.ListProjectRepos(ctx, project.ID)
	if err != nil {
		return false, err
	}
	for _, r := range repos {
		if r.FullName == repo {
			return !r.Primary, nil
		}
	}
	return false, nil
}
