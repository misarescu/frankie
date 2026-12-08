package workflow

import (
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// VerifyRunInput is what a Verify run starts with (M20, D249).
type VerifyRunInput = activities.VerifyRunInput

// VerifyRunResult is how a Verify run ended.
type VerifyRunResult struct {
	Status  domain.VerifyRunStatus
	Summary string
}

// VerifyRun is a Verify run (M20, D217, D249): an agent session in a sandbox
// pod drives a deployed target like a user, saves evidence, and reports what it
// found; each finding becomes an issue, or a comment on the one already open.
// It runs as a Run of the Verify run, with one agent step, like a release's
// agent (D129). It never gates a merge or rolls back: the outcome is the run's
// status, passed, failed, inconclusive or error, and the issues it filed.
//
// Its steps: resolve (the config, the verifier role and the feature map at the
// run's commit, the budget; the run starts), make the image, launch the pod,
// run the session, delete the pod, file the findings, finish. A failure of
// Frankie's own steps (the image, the pod, the session) ends the run in error,
// never in failed, which says the target has problems. A run that is canceled
// ends in error too, with the reason.
func VerifyRun(ctx workflow.Context, in VerifyRunInput) (VerifyRunResult, error) {
	var a *activities.Activities
	var s activities.VerifySession
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.PrepareVerifySession, in).Get(ctx, &s); err != nil {
		return finishVerifyRun(ctx, in, activities.VerifyOutcome{Status: domain.VerifyError, Summary: "the run could not be prepared: " + err.Error()})
	}
	session, failed := verifySession(ctx, s)
	if failed != "" {
		return finishVerifyRun(ctx, in, activities.VerifyOutcome{Status: domain.VerifyError, Summary: failed})
	}
	var out activities.VerifyOutcome
	req := activities.VerifyFilingRequest{VerifyRunID: in.VerifyRunID, Status: session.Status, Reason: session.Reason, Result: session.Result,
		BudgetUsed: session.BudgetUsed, BudgetUSD: s.Run.Step.BudgetUSD, ReleaseID: in.ReleaseID, Changes: in.Changes}
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.FileVerifyFindings, req).Get(ctx, &out); err != nil {
		out = activities.VerifyOutcome{Status: domain.VerifyError, Summary: "filing the findings failed: " + err.Error()}
	}
	return finishVerifyRun(ctx, in, out)
}

// verifySession makes the session's image, launches its pod, runs the session
// and deletes the pod, and ends the step. It returns the session's result, or
// why Frankie could not run it.
func verifySession(ctx workflow.Context, s activities.VerifySession) (session activities.SessionResult, failed string) {
	var a *activities.Activities
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, toolchainOptions), a.EnsureVerifierImage, s).Get(ctx, &s.Run.ToolchainImage)
	var pod activities.AgentPod
	if err == nil {
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, launchOptions), a.LaunchAgentPod, s.Issue, s.Run).Get(ctx, &pod)
	}
	if err == nil {
		opts := sessionOptions
		if s.Run.Step != nil && s.Run.Step.Timeout > 0 {
			opts.StartToCloseTimeout = s.Run.Step.Timeout + sessionGrace
		}
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), a.RunAgentSession, s.Issue, s.Run, pod).Get(ctx, &session)
	}
	canceled := ctx.Err() != nil
	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	if pod.Name != "" {
		_ = workflow.ExecuteActivity(cleanup, a.DeleteAgentPod, pod.Name).Get(cleanup, nil)
	}
	switch {
	case canceled:
		failed = "the run was canceled"
	case err != nil:
		failed = "the agent step failed: " + err.Error()
	}
	succeeded := failed == "" && session.Status == "succeeded"
	_ = workflow.ExecuteActivity(cleanup, a.FinishStep, activities.StepEnd{StepRunID: s.Run.StepRunID, Succeeded: succeeded, Canceled: canceled}).Get(cleanup, nil)
	return session, failed
}

// finishVerifyRun records the run's end, even while it is canceled.
func finishVerifyRun(ctx workflow.Context, in VerifyRunInput, out activities.VerifyOutcome) (VerifyRunResult, error) {
	var a *activities.Activities
	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	end := activities.VerifyFinish{VerifyRunID: in.VerifyRunID, Status: out.Status, Summary: out.Summary, Report: out.Report,
		ReleaseID: in.ReleaseID, Changes: in.Changes}
	res := VerifyRunResult{Status: out.Status, Summary: out.Summary}
	if err := workflow.ExecuteActivity(cleanup, a.FinishVerifyRun, end).Get(cleanup, nil); err != nil {
		return res, err
	}
	return res, nil
}
