package workflow

import (
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// previewDeployOptions cover publishing a preview's heads to the stage's
// driver: reading and committing to a GitOps repository.
var previewDeployOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 10 * time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 10, MaximumInterval: 2 * time.Minute},
	// A removal cancels a deployment and waits for it to close, so that a
	// Publish in flight finishes (and its state is in the row) before the
	// driver is asked to roll back.
	WaitForCancellation: true,
}

// PreviewEnvironment deploys or removes one preview environment (M20.1, D219,
// D262). The reconciler starts it with the preview in the status the operation
// follows: deploying for a deploy, removing for a remove. The preview's row in
// Postgres is its state; this workflow only drives the driver and records how
// each step ended.
//
// A deploy publishes the preview's desired heads (a stage with no room puts it
// back in the queue), waits until the stage runs them, runs the stage's seed
// suite against the entry point, which fails the preview when it fails, and the
// stage's verification, which is advisory: its result goes in the commit
// status. It then marks the preview ready and sets the frankie/preview status of
// each change request head. A remove rolls the deployment back and marks the
// preview removed.
func PreviewEnvironment(ctx workflow.Context, in activities.PreviewEnvironmentInput) error {
	workflow.GetVersion(ctx, "preview-environment", workflow.DefaultVersion, 1)
	if in.Op == activities.PreviewOpRemove {
		return removePreviewEnvironment(ctx, in)
	}
	return deployPreviewEnvironment(ctx, in)
}

func removePreviewEnvironment(ctx workflow.Context, in activities.PreviewEnvironmentInput) error {
	var a *activities.Activities
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, removeOptions), a.RemovePreviewEnvironment, in).Get(ctx, nil); err != nil {
		return fmt.Errorf("removing the preview: %w", err)
	}
	return nil
}

func deployPreviewEnvironment(ctx workflow.Context, in activities.PreviewEnvironmentInput) error {
	var a *activities.Activities
	var dep activities.PreviewEnvironmentDeployed
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, previewDeployOptions), a.DeployPreviewEnvironment, in).Get(ctx, &dep); err != nil {
		return failPreviewEnvironment(ctx, activities.PreviewEnvironmentCall{PreviewEnvironmentInput: in}, "publishing it failed: "+errText(err), err, activities.TriedHeadsOf(err))
	}
	call := activities.PreviewEnvironmentCall{PreviewEnvironmentInput: in, Heads: dep.Heads, State: dep.State}
	switch {
	case dep.Skipped != "":
		return nil
	case dep.NoRoom != "":
		return finishPreviewEnvironment(ctx, activities.PreviewEnvironmentResult{PreviewEnvironmentCall: call, Outcome: activities.PreviewDeployQueued, Reason: dep.NoRoom})
	}

	var status activities.StageStatus
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, previewOptions), a.AwaitPreviewEnvironment, call).Get(ctx, &status); err != nil {
		return failPreviewEnvironment(ctx, call, "waiting for it failed: "+errText(err), err, nil)
	}
	if !status.Ready {
		return failPreviewEnvironment(ctx, call, status.Reason, nil, nil)
	}

	// The seed fills the application with what the people who open it need; a
	// preview that could not be seeded is not ready.
	if in.Stage.PreviewSettings(in.Primary).Seed != "" {
		seed, err := previewSuite(ctx, call, activities.PreviewSuiteSeed)
		switch {
		case err != nil:
			return failPreviewEnvironment(ctx, call, "seeding it failed: "+errText(err), err, nil)
		case !seed.Passed:
			return failPreviewEnvironment(ctx, call, "seeding it failed: "+seed.Summary, nil, nil)
		}
	}

	summary := ""
	if in.Stage.Verify.Set() {
		v, err := previewSuite(ctx, call, activities.PreviewSuiteVerify)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			summary = "its verification could not run: " + errText(err)
		case v.Passed:
			summary = v.Summary
		default:
			summary = "its verification failed (advisory): " + v.Summary
		}
	}
	return finishPreviewEnvironment(ctx, activities.PreviewEnvironmentResult{PreviewEnvironmentCall: call, Outcome: activities.PreviewDeployReady, Summary: summary})
}

func previewSuite(ctx workflow.Context, call activities.PreviewEnvironmentCall, kind string) (activities.Verification, error) {
	var a *activities.Activities
	var v activities.Verification
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, previewOptions), a.RunPreviewEnvironmentSuite,
		activities.PreviewSuiteRequest{PreviewEnvironmentCall: call, Kind: kind}).Get(ctx, &v)
	return v, err
}

// failPreviewEnvironment records a deployment that failed, or ends quietly when
// the workflow was canceled (the preview is being removed, which has its own
// workflow). cause is the Activity's error, if the failure came from one.
func failPreviewEnvironment(ctx workflow.Context, call activities.PreviewEnvironmentCall, reason string, cause error, tried []domain.PreviewHead) error {
	if ctx.Err() != nil || errors.Is(cause, workflow.ErrCanceled) || temporal.IsCanceledError(cause) {
		return ctx.Err()
	}
	return finishPreviewEnvironment(ctx, activities.PreviewEnvironmentResult{PreviewEnvironmentCall: call, Outcome: activities.PreviewDeployFailed, Reason: reason, Tried: tried})
}

// finishPreviewEnvironment records how a deployment ended, even when the
// workflow is being canceled.
func finishPreviewEnvironment(ctx workflow.Context, res activities.PreviewEnvironmentResult) error {
	var a *activities.Activities
	done, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(done, removeOptions), a.FinishPreviewEnvironment, res).Get(done, nil); err != nil {
		return fmt.Errorf("recording the preview's deployment: %w", err)
	}
	return nil
}

// errText is what an Activity's error says, without Temporal's wrapping.
func errText(err error) string {
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}
