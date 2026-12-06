package controlplane

import (
	"context"
	"errors"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// StartTriage starts the issue's triage (D220, D270) with its snapshot and the
// workflows it chooses among, and reports whether it did. It does not when the
// repo has fewer than two selectable workflows, so there is nothing to pick,
// or when its configuration is invalid: the run that follows fails with the
// reason, visibly. A triage whose model the platform does not serve still
// starts, and fails the run it is, with the reason on it, so the issue runs the
// workflow it would have without it. A failure to read the repo returns an
// error, and the scheduler tries again.
func (t temporalStarter) StartTriage(ctx context.Context, in activities.IssueRunInput) (bool, error) {
	tr, err := snapshot.ResolveTriage(ctx, t.files, in.Repo, in.BaseBranch, in.Type)
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		return false, nil
	case err != nil:
		return false, err
	case len(tr.Candidates) < 2:
		return false, nil
	}
	snap := tr.Snapshot
	var served config.Providers
	if t.models.Providers != nil {
		if served, err = t.models.Providers.Providers(ctx); err != nil {
			return false, fmt.Errorf("read model providers: %w", err)
		}
	}
	if err := config.CheckModels(snap.Workflow, snap.Roles, t.models.Default, served); err != nil {
		snap = snapshot.Snapshot{Error: "the platform does not serve triage's model: " + err.Error()}
	}
	// Triage reads one repository, the issue's own (or the primary's): it
	// picks the workflow, which is read from there.
	in.Repos = nil
	in.TriageCandidates = tr.Candidates
	snap, in = withEgress(snap, in, t.egressAllowed)
	if snap, err = snapshotRoleSizes(ctx, snap, t.sizes, in.IssueID, t.podMax); err != nil {
		return false, err
	}
	_, err = t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       "triage-" + in.IssueKey,
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.Triage, workflow.TriageInput{Issue: in, Snapshot: snap, Fallback: tr.Fallback})
	return err == nil, err
}
