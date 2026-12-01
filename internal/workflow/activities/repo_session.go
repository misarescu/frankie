package activities

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// carriedRepos is carriedOver for each repository of a multi-repository
// session (M15, D175), marking the ones that end on earlier work as pushed.
// The primary is judged as a single repository is, by the commits the run's
// steps recorded. A member is judged by Heads: the run's own pushes to it,
// which the workflow tracks, since a step records only the primary's commit.
func (a *Activities) carriedRepos(ctx context.Context, in IssueRunInput, run StartRunResult, runID, stepID uuid.UUID, repos []RepoSessionResult) error {
	primary := primaryRepo(in)
	for i := range repos {
		r := &repos[i]
		if r.Pushed || r.CommitSHA == "" {
			continue
		}
		var carried bool
		var err error
		if i == primary {
			carried, err = a.carriedOver(ctx, in, runID, stepID, r.CommitSHA)
		} else {
			carried, err = a.carriedMember(ctx, in.ForRepo(in.Repos[i]), run, i, r.CommitSHA)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", r.Repo, err)
		}
		r.Pushed = carried
	}
	return nil
}

// carriedMember is carriedOver for a member repository: sha is work an earlier
// run left on the branch when this run has not pushed it and it changes files
// over the base branch.
func (a *Activities) carriedMember(ctx context.Context, in IssueRunInput, run StartRunResult, index int, sha string) (bool, error) {
	if run.Step != nil && index < len(run.Step.Heads) && run.Step.Heads[index] == sha {
		return false, nil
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
// provider shows it against the base branch.
func (a *Activities) repoDiffs(ctx context.Context, in IssueRunInput, branch string) ([]RepoDiff, error) {
	dirs := RepoDirs(in.Repos)
	var out []RepoDiff
	total := 0
	for i, r := range in.Repos {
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
