package activities

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// carriedRepos is carriedOver for each repository of a multi-repository
// session (M15, D175), marking the ones that end on earlier work as pushed.
// A commit is no earlier work when this run or the change request that already
// merged it knows it, so a retry after a partial merge does not reopen the
// repositories that merged. The primary is judged as a single repository is,
// by the commits the run's steps recorded. A member is judged by Heads, the
// run's own pushes to it, which the workflow tracks, and by the commits the
// run's steps recorded, such as the queue's updates of its branch.
func (a *Activities) carriedRepos(ctx context.Context, in IssueRunInput, run StartRunResult, runID, stepID uuid.UUID, repos []RepoSessionResult) error {
	primary := primaryRepo(in)
	for i := range repos {
		r := &repos[i]
		if r.Pushed || r.CommitSHA == "" {
			continue
		}
		var carried bool
		merged, err := a.alreadyMerged(ctx, in.ForRepo(in.Repos[i]), run.Branch, r.CommitSHA)
		switch {
		case err != nil || merged:
		case i == primary:
			carried, err = a.carriedOver(ctx, in, runID, stepID, r.CommitSHA)
		default:
			carried, err = a.carriedMember(ctx, in.ForRepo(in.Repos[i]), run, runID, stepID, i, r.CommitSHA)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", r.Repo, err)
		}
		r.Pushed = carried
	}
	return nil
}

// alreadyMerged reports whether sha is a commit of the issue's branch that a
// change request in the repository already merged: its head, or a commit a step
// of the run that opened it recorded, such as the merge queue's update of the
// branch. A squash merge makes the branch look unmerged against its base, so
// the provider cannot tell.
func (a *Activities) alreadyMerged(ctx context.Context, in IssueRunInput, branch, sha string) (bool, error) {
	issueID, err := uuid.Parse(in.IssueID)
	if err != nil {
		return false, nil
	}
	crs, err := a.Store.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return false, err
	}
	for _, cr := range crs {
		if cr.Repo != in.Repo || cr.Branch != branch || cr.Status != string(domain.ChangeRequestMerged) {
			continue
		}
		if cr.HeadSHA == sha {
			return true, nil
		}
		steps, err := a.Store.ListStepRuns(ctx, cr.RunID)
		if err != nil {
			return false, err
		}
		for _, s := range steps {
			if s.CommitSHA == sha {
				return true, nil
			}
		}
	}
	return false, nil
}

// carriedMember is carriedOver for a member repository: sha is work an earlier
// run left on the branch when this run has not pushed or recorded it and it
// changes files over the base branch.
func (a *Activities) carriedMember(ctx context.Context, in IssueRunInput, run StartRunResult, runID, stepID uuid.UUID, index int, sha string) (bool, error) {
	if run.Step != nil && index < len(run.Step.Heads) && run.Step.Heads[index] == sha {
		return false, nil
	}
	known, err := a.recordedByAnotherStep(ctx, runID, stepID, sha)
	if err != nil || known {
		return false, err
	}
	files, _, err := a.GitHub.Compare(ctx, in.Repo, in.BaseBranch, sha)
	if err != nil {
		return false, err
	}
	return len(files) > 0, nil
}

// Limits on the diffs a read-only reviewer's prompt carries.
const (
	repoDiffBytes   = 60 << 10
	repoDiffsTotal  = 160 << 10
	repoDiffPerFile = 12 << 10
)

// repoDiffs reads, for a reviewer of an issue across several repositories, the
// change on the issue's branch in each repository that has the branch, as the
// provider shows it against the base branch. A repository whose change request
// merged is left out: a squash merge makes its branch look changed still.
func (a *Activities) repoDiffs(ctx context.Context, in IssueRunInput, branch string, merged []bool) ([]RepoDiff, error) {
	dirs := RepoDirs(in.Repos)
	var out []RepoDiff
	total := 0
	for i, r := range in.Repos {
		if i < len(merged) && merged[i] {
			continue
		}
		rin := in.ForRepo(r)
		head, found, err := a.GitHub.BranchHead(ctx, rin.Repo, branch)
		if err != nil {
			return nil, fmt.Errorf("look up %s in %s: %w", branch, r.FullName, err)
		}
		if !found {
			continue
		}
		files, complete, err := a.GitHub.Compare(ctx, rin.Repo, rin.BaseBranch, head)
		if err != nil {
			return nil, fmt.Errorf("compare %s: %w", r.FullName, err)
		}
		if len(files) == 0 {
			continue
		}
		d := RepoDiff{Dir: dirs[i], Repo: r.FullName, BaseBranch: r.BaseBranch, Cut: !complete}
		var b strings.Builder
		for _, f := range files {
			patch := f.Patch
			switch {
			case patch == "":
				fmt.Fprintf(&b, "--- %s (%s, no text diff)\n", f.Filename, f.Status)
				continue
			case len(patch) > repoDiffPerFile:
				patch, d.Cut = patch[:repoDiffPerFile]+"\n[...cut]", true
			}
			if b.Len()+len(patch) > repoDiffBytes || total+b.Len()+len(patch) > repoDiffsTotal {
				d.Cut = true
				fmt.Fprintf(&b, "--- %s (%s, not shown)\n", f.Filename, f.Status)
				continue
			}
			fmt.Fprintf(&b, "--- %s (%s)\n%s\n", f.Filename, f.Status, strings.TrimRight(patch, "\n"))
		}
		d.Diff = b.String()
		total += len(d.Diff)
		out = append(out, d)
	}
	return out, nil
}
