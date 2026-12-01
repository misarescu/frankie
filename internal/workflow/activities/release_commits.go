package activities

import (
	"context"
	"errors"
	"fmt"

	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// mergedCommit is a merge a release is asked for: the commit it made on its
// repository's base branch.
type mergedCommit struct {
	Repo       string
	BaseBranch string
	SHA        string
}

// requestProjectRelease asks for the release of the project the merges belong
// to (D180). A release is of the project's primary repository (D114) and
// records one commit per repository: each merge's commit where there is one,
// the base branch's head elsewhere. A merge into a member alone, which makes no
// commit of the primary, so releases the primary's current head with the
// member's new commit. A project with one repository, or none a repository row
// says, is released as before: the commit of the merge.
func (a *Activities) requestProjectRelease(ctx context.Context, merged ...mergedCommit) error {
	if len(merged) == 0 {
		return nil
	}
	first := merged[0]
	project, err := a.Store.ProjectForRepo(ctx, first.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return a.requestRelease(ctx, first.Repo, ReleaseRequest{SHA: first.SHA, BaseBranch: first.BaseBranch})
	}
	if err != nil {
		return err
	}
	repos, err := a.Store.ListProjectRepos(ctx, project.ID)
	if err != nil {
		return err
	}
	primary, ok := primaryProjectRepo(repos)
	if len(repos) < 2 || !ok {
		return a.requestRelease(ctx, first.Repo, ReleaseRequest{SHA: first.SHA, BaseBranch: first.BaseBranch})
	}
	known := make([]domain.ReleaseCommit, 0, len(merged))
	base := primary.BaseBranch
	var sha string
	for _, m := range merged {
		known = append(known, domain.ReleaseCommit{Repo: m.Repo, SHA: m.SHA})
		if m.Repo == primary.FullName {
			sha, base = m.SHA, m.BaseBranch
		}
	}
	commits, err := a.releaseCommits(ctx, repos, known)
	if err != nil {
		return err
	}
	for _, c := range commits {
		if c.Repo == primary.FullName {
			sha = c.SHA
		}
	}
	return a.requestRelease(ctx, primary.FullName, ReleaseRequest{SHA: sha, BaseBranch: base, Commits: commits})
}

// releaseCommits is the commit of each repository of a project in its order:
// the known ones, else the head of the repository's base branch. A repository
// whose base branch has no commit yet has none to record. The primary must have
// one. A project with one repository records none beyond its release's own.
func (a *Activities) releaseCommits(ctx context.Context, repos []store.ProjectRepo, known []domain.ReleaseCommit) ([]domain.ReleaseCommit, error) {
	if len(repos) < 2 {
		return nil, nil
	}
	out := make([]domain.ReleaseCommit, 0, len(repos))
	for _, r := range repos {
		var sha string
		for _, k := range known {
			if k.Repo == r.FullName {
				sha = k.SHA
			}
		}
		if sha == "" {
			head, found, err := a.GitHub.BranchHead(ctx, r.FullName, r.BaseBranch)
			if err != nil {
				return nil, err
			}
			if !found {
				if r.Primary {
					return nil, temporal.NewNonRetryableApplicationError(fmt.Sprintf("release: base branch %s of %s not found", r.BaseBranch, r.FullName), "provider", nil)
				}
				continue
			}
			sha = head
		}
		out = append(out, domain.ReleaseCommit{Repo: r.FullName, SHA: sha})
	}
	return out, nil
}

func primaryProjectRepo(repos []store.ProjectRepo) (store.ProjectRepo, bool) {
	for _, r := range repos {
		if r.Primary {
			return r, true
		}
	}
	return store.ProjectRepo{}, false
}
