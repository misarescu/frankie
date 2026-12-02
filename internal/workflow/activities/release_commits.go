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

// requestIssueRelease asks for the release of the project the merged issue
// belongs to: a repository can belong to several projects (D190), so the project
// is the issue's, not the merged repository's. An issue no project has, a
// repository a project was seeded for by name, is released as the commit of the
// merge alone.
func (a *Activities) requestIssueRelease(ctx context.Context, issue IssueRunInput, merged ...mergedCommit) error {
	project, err := a.issueProject(ctx, issue.IssueID, issue.IssueKey)
	if errors.Is(err, store.ErrNotFound) {
		first := merged[0]
		return a.requestRelease(ctx, first.Repo, ReleaseRequest{SHA: first.SHA, BaseBranch: first.BaseBranch})
	}
	if err != nil {
		return err
	}
	return a.requestProjectRelease(ctx, project, merged...)
}

// requestProjectRelease asks for the release of a project the merges belong
// to (D180). A release is of the project's primary repository (D114) and
// records one commit per repository: each merge's commit where there is one,
// the base branch's head elsewhere. A merge into a member alone, which makes no
// commit of the primary, so releases the primary's current head with the
// member's new commit. A project with one repository, or none a repository row
// says, is released as before: the commit of the merge.
func (a *Activities) requestProjectRelease(ctx context.Context, project domain.Project, merged ...mergedCommit) error {
	if len(merged) == 0 {
		return nil
	}
	first := merged[0]
	repos, err := a.Store.ListProjectRepos(ctx, project.ID)
	if err != nil {
		return err
	}
	primary, ok := primaryProjectRepo(repos)
	if len(repos) < 2 || !ok {
		return a.requestRelease(ctx, first.Repo, ReleaseRequest{SHA: first.SHA, BaseBranch: first.BaseBranch, ProjectID: project.ID.String()})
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
	return a.requestRelease(ctx, primary.FullName, ReleaseRequest{SHA: sha, BaseBranch: base, Commits: commits, ProjectID: project.ID.String()})
}

// RequestReleaseAfterHandMerge asks for the project's release when a person
// merged a change request on the provider (D61) and an issue waits for its
// release (D191): a merge from the queue asks for one itself (D114), but a
// hand merge does not, so a dependent would wait until the next queue merge,
// for ever where nothing deploys the change and the release is what marks it
// done (D199). The release is of the head of the repository's base branch,
// which contains the merge. Nothing is asked when no issue waits.
func (a *Activities) RequestReleaseAfterHandMerge(ctx context.Context, cr domain.ChangeRequest, is domain.Issue) error {
	if waiting, err := a.Store.HasReleasedDependentsWaiting(ctx, is.ID); err != nil || !waiting {
		return err
	}
	project, err := a.Store.GetProject(ctx, is.ProjectID)
	if err != nil {
		return err
	}
	repos, err := a.Store.ListProjectRepos(ctx, project.ID)
	if err != nil {
		return err
	}
	for _, r := range repos {
		if r.FullName != cr.Repo {
			continue
		}
		head, found, err := a.GitHub.BranchHead(ctx, r.FullName, r.BaseBranch)
		if err != nil || !found {
			return err
		}
		return a.requestProjectRelease(ctx, project, mergedCommit{Repo: r.FullName, BaseBranch: r.BaseBranch, SHA: head})
	}
	return nil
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
