package controlplane

import (
	"context"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// revertStarter starts a person's revert of a merged issue (D228). The
// workflow ID names the change request, so a revert in flight is not started
// twice; one that ended may be asked for again.
type revertStarter struct {
	c client.Client
}

func (r revertStarter) StartRevert(ctx context.Context, in activities.RevertIssueInput) error {
	_, err := r.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       activities.RevertWorkflowID(in.ChangeRequestID),
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.RevertIssue, in)
	return err
}
