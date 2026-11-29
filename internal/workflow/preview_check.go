package workflow

import (
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// PreviewCheck checks the head of an open change request no run opened in a
// preview of it, and sets the frankie/preview commit status to the result
// (D151, D158). One execution checks one head: a newer head is another
// execution, and the poller cancels this one, which removes its preview.
//
// In order: set the status pending; with previewChecks: human, wait for a
// person's decision; wait for the head's provider checks, whose CI publishes
// the image the preview runs; publish the head to the preview stage, wait
// until it runs it, verify it and remove it, as the preview gate of an issue's
// run does (checkPreview); record the result and set the status. A check that
// could not judge the head (no room, the preview never ran it, CI that did
// not finish) is inconclusive and sets the status to failure with the reason,
// since a status that stays pending would block a merge forever.
func PreviewCheck(ctx workflow.Context, in activities.PreviewCheckInput) error {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	var started activities.PreviewCheckStarted
	if err := workflow.ExecuteActivity(short, a.StartPreviewCheck, in).Get(ctx, &started); err != nil {
		return fmt.Errorf("starting the preview check: %w", err)
	}
	pc := &previewCheck{in: in, started: started}
	waiting := "Frankie is checking this change request in a preview"
	if in.Mode == config.PreviewChecksHuman {
		waiting = "Waiting for a person to approve the preview check in Frankie"
	}
	pc.setStatus(ctx, domain.CheckPending, waiting)

	res := pc.check(ctx)
	if ctx.Err() != nil {
		res = previewCheckResult{status: domain.PreviewCheckCanceled, summary: "superseded by a newer commit, or canceled", previewURL: res.previewURL}
	}

	// Record the outcome even when the check was canceled.
	done, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(done, shortOptions), a.RecordPreviewCheck, activities.PreviewCheckUpdate{
		CheckID: started.CheckID, Status: res.status, Summary: res.summary, PreviewURL: res.previewURL}).Get(done, nil); err != nil {
		workflow.GetLogger(ctx).Error("recording the preview check failed", "check", started.CheckID, "error", err)
	}
	state := domain.CheckFailure
	if res.status == domain.PreviewCheckPassed {
		state = domain.CheckSuccess
	}
	pc.setStatus(done, state, res.statusDescription())
	return nil
}

// previewCheck is one execution of PreviewCheck.
type previewCheck struct {
	in      activities.PreviewCheckInput
	started activities.PreviewCheckStarted
}

// previewCheckResult is how a check ended.
type previewCheckResult struct {
	status     domain.PreviewCheckStatus
	summary    string
	previewURL string
}

// statusDescription is what the commit status says: the provider shows it
// beside the status.
func (r previewCheckResult) statusDescription() string {
	switch r.status {
	case domain.PreviewCheckPassed:
		return "The change request passed in a preview: " + r.summary
	case domain.PreviewCheckInconclusive:
		return "The preview check could not judge this commit: " + r.summary
	case domain.PreviewCheckRejected:
		return "The preview check was not approved: " + r.summary
	case domain.PreviewCheckCanceled:
		return "The preview check ended early: " + r.summary
	}
	return "The change request failed in a preview: " + r.summary
}

// setStatus sets the commit status. A provider that refuses it (a token
// without the right, a host that has none) does not stop the check, which
// shows in Frankie either way.
func (pc *previewCheck) setStatus(ctx workflow.Context, state domain.CheckState, description string) {
	var a *activities.Activities
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.SetPreviewStatus, activities.PreviewStatusRequest{
		Repo: pc.in.Repo, SHA: pc.in.HeadSHA, State: state, Description: description, RunID: pc.started.RunID}).Get(ctx, nil)
	if err != nil {
		workflow.GetLogger(ctx).Warn("setting the commit status failed", "repo", pc.in.Repo, "sha", pc.in.HeadSHA, "error", err)
	}
}

// startStep creates the StepRun of one step of the check's run.
func (pc *previewCheck) startStep(ctx workflow.Context, id string) (string, error) {
	var a *activities.Activities
	var stepRunID string
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.StartStep,
		activities.StepStart{RunID: pc.started.RunID, StepID: id, Kind: domain.StepGate, Attempt: 1}).Get(ctx, &stepRunID)
	return stepRunID, err
}

// finishStep ends a step's execution even when the workflow is being canceled.
func (pc *previewCheck) finishStep(ctx workflow.Context, stepRunID string, succeeded bool) {
	var a *activities.Activities
	cleanup, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	_ = workflow.ExecuteActivity(workflow.WithActivityOptions(cleanup, shortOptions), a.FinishStep,
		activities.StepEnd{StepRunID: stepRunID, Succeeded: succeeded}).Get(cleanup, nil)
}

// check runs the steps and says how they ended.
func (pc *previewCheck) check(ctx workflow.Context) previewCheckResult {
	var a *activities.Activities
	in := pc.in
	if in.Mode == config.PreviewChecksHuman {
		if res, ok := pc.approve(ctx); !ok {
			return res
		}
	}

	ciID, err := pc.startStep(ctx, "ci")
	if err != nil {
		return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "recording the check failed: " + err.Error()}
	}
	var ci activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, checksOptions), a.AwaitProviderChecks, activities.ProviderChecksRequest{
		Issue: in.Issue(), StepRunID: ciID, HeadSHA: in.HeadSHA, Logs: in.CILogs, Ignore: []string{domain.PreviewStatusContext},
	}).Get(ctx, &ci)
	if err != nil {
		pc.finishStep(ctx, ciID, false)
		return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "waiting for the repo's CI failed: " + err.Error()}
	}
	if !ci.Passed {
		status := domain.PreviewCheckFailed
		if ci.Inconclusive {
			status = domain.PreviewCheckInconclusive
		}
		return previewCheckResult{status: status, summary: ci.Summary}
	}

	stepRunID, err := pc.startStep(ctx, "preview")
	if err != nil {
		return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "recording the check failed: " + err.Error()}
	}
	req := activities.PreviewRequest{Issue: in.Issue(), RunID: pc.started.RunID, StepRunID: stepRunID, Branch: in.Branch,
		HeadSHA: in.HeadSHA, ChangeRequestURL: in.ChangeRequestURL, ChangeRequest: in.Number, Stage: in.Stage}
	d := checkPreview(ctx, &req)
	var outcome activities.GateOutcome
	err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.FinishPreview,
		activities.PreviewResult{StepRunID: stepRunID, Details: d}).Get(ctx, &outcome)
	if err != nil {
		pc.finishStep(ctx, stepRunID, false)
		return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "recording the preview check failed: " + err.Error(), previewURL: d.URL}
	}
	res := previewCheckResult{summary: outcome.Summary, previewURL: d.URL}
	switch {
	case outcome.Passed:
		res.status = domain.PreviewCheckPassed
	case outcome.Inconclusive:
		res.status = domain.PreviewCheckInconclusive
	default:
		res.status = domain.PreviewCheckFailed
		if names := failedTests(d); names != "" {
			res.summary += " (" + names + ")"
		}
	}
	return res
}

// failedTests names the first failing tests of a preview check.
func failedTests(d domain.PreviewDetails) string {
	const most = 3
	var names []string
	for _, f := range d.Failures {
		if len(names) == most {
			names = append(names, fmt.Sprintf("and %d more", len(d.Failures)-most))
			break
		}
		names = append(names, f.Test)
	}
	return strings.Join(names, ", ")
}

// approve waits for a person to say whether the head is checked
// (previewChecks: human, D151). It returns false with the result when the
// check stops here.
func (pc *previewCheck) approve(ctx workflow.Context) (previewCheckResult, bool) {
	var a *activities.Activities
	in := pc.in
	timeout := time.Duration(config.DefaultHumanTimeout)
	var stepRunID string
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.OpenPreviewGate, activities.PreviewGateRequest{
		CheckID: pc.started.CheckID, RunID: pc.started.RunID, Repo: in.Repo, Number: in.Number, URL: in.ChangeRequestURL,
		HeadSHA: in.HeadSHA, ExpiresAt: workflow.Now(ctx).Add(timeout)}).Get(ctx, &stepRunID)
	if err != nil {
		return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "opening the human gate failed: " + err.Error()}, false
	}
	why := awaitApproval(ctx, stepRunID, timeout, "the preview check was canceled")
	switch {
	case why == "":
		// Back from waiting to running.
		err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.RecordPreviewCheck, activities.PreviewCheckUpdate{
			CheckID: pc.started.CheckID, Status: domain.PreviewCheckRunning, Summary: "approved; checking the change request"}).Get(ctx, nil)
		if err != nil {
			return previewCheckResult{status: domain.PreviewCheckInconclusive, summary: "recording the decision failed: " + err.Error()}, false
		}
		return previewCheckResult{}, true
	case strings.HasPrefix(why, "rejected by"):
		return previewCheckResult{status: domain.PreviewCheckRejected, summary: why}, false
	}
	return previewCheckResult{status: domain.PreviewCheckCanceled, summary: why}, false
}
