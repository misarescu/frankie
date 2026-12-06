package controlplane

import (
	"context"
	"errors"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// planStarter starts an epic's planning when a person asks for it (D178). The
// workflow ID names the epic, so a planning in flight is not started twice.
type planStarter struct {
	c     client.Client
	files snapshot.FileReader
	// egressAllowed says whether projects may add egress hosts (D80).
	egressAllowed bool
	// sizes and podMax give the planner the pod size its project sets for
	// it, held to the platform's cap (M21, D276); nil sizes sets none.
	sizes  roleSizes
	podMax sizing.Cap
}

// StartPlan starts the Plan workflow of the epic with its snapshot. An invalid
// configuration still starts Plan, which fails the run with the reason; a
// failure to read the repo returns an error.
func (p planStarter) StartPlan(ctx context.Context, in activities.IssueRunInput) error {
	snap, err := snapshot.ResolvePlan(ctx, p.files, in.Repo, in.BaseBranch)
	if errors.Is(err, snapshot.ErrInvalid) {
		snap, err = snapshot.Snapshot{Error: err.Error()}, nil
	}
	if err != nil {
		return err
	}
	snap, in = withEgress(snap, in, p.egressAllowed)
	if snap, err = snapshotRoleSizes(ctx, snap, p.sizes, in.IssueID, p.podMax); err != nil {
		return err
	}
	_, err = p.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       "plan-" + in.IssueKey,
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.Plan, workflow.PlanInput{Issue: in, Snapshot: snap})
	return err
}
