package activities

import (
	"context"
	"fmt"

	"go.temporal.io/sdk/temporal"
)

// AdoptBranch reads the branch the control plane wrote for a config change
// (D169) and returns it as the work the run's later steps check: no agent
// pushed it, but the branch head is the commit the gates, the protected-path
// check and the merge queue judge. It is idempotent: it only reads.
func (a *Activities) AdoptBranch(ctx context.Context, in IssueRunInput, run StartRunResult) (SessionResult, error) {
	sha, found, err := a.GitHub.BranchHead(ctx, in.Repo, run.Branch)
	switch {
	case err != nil:
		return SessionResult{}, err
	case !found:
		return SessionResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("the config change's branch %s is not in %s", run.Branch, in.Repo), "state", nil)
	}
	return SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: sha, Pushed: true}, nil
}
