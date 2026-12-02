package activities

import (
	"context"
	"fmt"

	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/domain"
)

// ReleaseRequestSignal asks a repo's release workflow to release a commit
// (D114). Signals while a release runs are batched: the workflow then releases
// only the newest commit asked for.
const ReleaseRequestSignal = "release-request"

// ReleaseWorkflowID is the ID of repo's release workflow: one per repo, so its
// releases run one at a time.
func ReleaseWorkflowID(repo string) string { return "release/" + repo }

// releaseWorkflow is the release workflow's registered type name.
const releaseWorkflow = "Release"

// ReleaseInput is the release workflow's repo and the request carried over
// from its previous run.
type ReleaseInput struct {
	Repo    string
	Pending *ReleaseRequest `json:",omitempty"`
}

// ReleaseRequest asks for a release of a commit on the base branch.
type ReleaseRequest struct {
	SHA string
	// BaseBranch is the branch the commit is on; empty in requests from
	// before D116, which mean main.
	BaseBranch string `json:",omitempty"`
	// Commits are the commits of every repository of the project the release
	// records, the primary's (SHA) included, in the project's order (D180).
	// Empty for a project with one repository, and in requests from before
	// D180: the release then records the primary's commit, and the members' as
	// they are when it is prepared.
	Commits []domain.ReleaseCommit `json:",omitempty"`
	// ProjectID is the project the release is of: the one of the merged issue,
	// which is not always the one that has the merged repository as its primary
	// (a repository can belong to several projects, D190). Empty in requests
	// from before: the project the repository is the primary of.
	ProjectID string `json:",omitempty"`
}

// requestRelease signals repo's release workflow to release req, starting the
// workflow if none is running (signal-with-start). Without a Temporal client
// (some tests) nothing is requested.
func (a *Activities) requestRelease(ctx context.Context, repo string, req ReleaseRequest) error {
	if a.Queue == nil {
		return nil
	}
	id := ReleaseWorkflowID(repo)
	_, err := a.Queue.SignalWithStartWorkflow(ctx, id, ReleaseRequestSignal, req,
		client.StartWorkflowOptions{ID: id, TaskQueue: a.TaskQueue}, releaseWorkflow, ReleaseInput{Repo: repo})
	if err != nil {
		return fmt.Errorf("request release on %s: %w", id, err)
	}
	return nil
}
