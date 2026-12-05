package workflow

import (
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// The release workflow's types live with the Activities (activities cannot
// import this package); these names keep the workflow's code short.
const ReleaseRequestSignal = activities.ReleaseRequestSignal

type (
	ReleaseInput   = activities.ReleaseInput
	ReleaseRequest = activities.ReleaseRequest
)

// ReleaseWorkflowID is the ID of repo's release workflow.
func ReleaseWorkflowID(repo string) string { return activities.ReleaseWorkflowID(repo) }

// maxReleasesPerRun bounds a release workflow's history: it continues as new,
// carrying what is pending, after this many releases.
const maxReleasesPerRun = 20

// awaitOptions cover waiting for a stage to run a release (Release.StageTimeout,
// 15 minutes by default, plus room), heartbeating at every poll.
var awaitOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 30 * time.Minute,
	HeartbeatTimeout:    2 * time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 2},
}

// verifyOptions cover a stage's verification, e.g. an end-to-end suite.
var verifyOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 60 * time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 2},
}

// Release is a repo's release workflow (D114): merges ask it to release their
// commit (signal-with-start from the merge queue), and it releases one commit
// at a time. Requests that arrive while a release runs are batched: the next
// release is of the newest commit asked for, which contains the others (D110).
// Each release moves through the project's release stages in order, as
// each repository configures them at its commit (D185), each stage deploying
// its repository's commit, and gives each repository that changed a version
// of its own (D186): for a stage with a human gate, a person's approval
// first (D139), then publish, wait until the stage runs it, verify. A
// stage that fails stops the release, rolled back when the stage allows it
// (FR-RL-2); a release that passes every stage releases its issues. The
// workflow ends when nothing is pending; the next merge starts it again.
func Release(ctx workflow.Context, in ReleaseInput) error {
	pending := in.Pending
	ch := workflow.GetSignalChannel(ctx, ReleaseRequestSignal)
	for done := 0; ; done++ {
		for {
			var r ReleaseRequest
			if !ch.ReceiveAsync(&r) {
				break
			}
			if r.SHA != "" {
				pending = &r
			}
		}
		if pending == nil {
			return nil
		}
		if done == maxReleasesPerRun {
			return workflow.NewContinueAsNewError(ctx, Release, ReleaseInput{Repo: in.Repo, Pending: pending})
		}
		req := *pending
		pending = nil
		runRelease(ctx, in.Repo, req)
	}
}

// runRelease prepares and runs the release of one commit. Its outcome is in the
// store; the workflow goes on to the next request whatever happened.
func runRelease(ctx workflow.Context, repo string, req ReleaseRequest) {
	sha := req.SHA
	var a *activities.Activities
	log := workflow.GetLogger(ctx)
	short := workflow.WithActivityOptions(ctx, shortOptions)
	var plan activities.ReleasePlan
	if err := workflow.ExecuteActivity(short, a.PrepareRelease, activities.PrepareReleaseRequest{Repo: repo, SHA: sha, Commits: req.Commits, BaseBranch: req.BaseBranch, ProjectID: req.ProjectID}).Get(ctx, &plan); err != nil {
		// Nothing was released; the next merge asks again.
		log.Error("preparing the release failed", "sha", sha, "error", err)
		return
	}
	switch {
	case plan.Skip != "":
		log.Info("nothing to release", "sha", sha, "reason", plan.Skip)
		return
	case plan.Failed != "":
		log.Info("release failed before its stages", "release", plan.ReleaseID, "reason", plan.Failed)
		return
	}
	// Each repository declares its stages and has its own version (D185,
	// D186); a plan from before has no repositories and is the primary's alone.
	perRepo := workflow.GetVersion(ctx, "release-per-repo", workflow.DefaultVersion, 1) >= 1 && len(plan.Repos) > 0
	// The release agent prepares the notes while the stages deploy (D129).
	agent := plan.Agent && workflow.GetVersion(ctx, "release-agent", workflow.DefaultVersion, 1) >= 1
	agentReq := activities.ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: repo, SHA: sha, BaseBranch: req.BaseBranch}
	notes := workflow.NewWaitGroup(ctx)
	// notesOf waits for one repository's notes, for a stage whose driver
	// publishes them (D196).
	notesOf := map[string]workflow.WaitGroup{}
	if agent {
		if perRepo {
			// A session for each repository that changed, at once.
			for _, vr := range plan.Repos {
				if !vr.Versioned {
					continue
				}
				notes.Add(1)
				own := workflow.NewWaitGroup(ctx)
				own.Add(1)
				notesOf[vr.Repo] = own
				workflow.Go(ctx, func(c workflow.Context) {
					defer notes.Done()
					defer own.Done()
					r := agentReq
					r.Repo, r.SHA, r.BaseBranch = vr.Repo, vr.SHA, vr.BaseBranch
					r.Step = activities.ReleaseStepNotes
					prepareNotes(c, r)
				})
			}
		} else {
			notes.Add(1)
			workflow.Go(ctx, func(c workflow.Context) {
				defer notes.Done()
				r := agentReq
				r.Step = activities.ReleaseStepNotes
				prepareNotes(c, r)
			})
		}
		defer finishReleaseRun(ctx, plan.ReleaseID)
		defer notes.Wait(ctx)
	}
	gated := false
	for _, st := range plan.Stages {
		if st.Gate == config.GateHuman && workflow.GetVersion(ctx, "release-stage-gate", workflow.DefaultVersion, 1) >= 1 {
			if !agent && !gated {
				defer finishReleaseRun(ctx, plan.ReleaseID)
			}
			gated = true
			gate := stageSubject(plan, st, perRepo, repo, sha, req.BaseBranch)
			if why := approveStage(ctx, activities.ReleaseGateRequest{ReleaseID: plan.ReleaseID, Repo: gate.Repo, SHA: gate.SHA, Stage: st.Name}); why != "" {
				finishRelease(ctx, plan.ReleaseID, domain.ReleaseFailed, st.Name+": "+why)
				return
			}
		}
		stageReq := activities.StageRequest{ReleaseID: plan.ReleaseID, Repo: repo, SHA: sha, BaseBranch: req.BaseBranch, Stage: st}
		subject := stageSubject(plan, st, perRepo, repo, sha, req.BaseBranch)
		if subject.Repo != repo {
			stageReq.Subject = &subject
		}
		// A stage whose driver publishes a repository's version waits for
		// that repository's notes, which the agent writes next to the
		// stages, and has the driver publish the version they give (D196).
		if st.Versions && perRepo && workflow.GetVersion(ctx, "release-github-releases", workflow.DefaultVersion, 1) >= 1 {
			if own, ok := notesOf[subject.Repo]; ok {
				own.Wait(ctx)
				stageReq.Versioned = true
			}
		}
		// A progressive stage publishes the release's flags, off, and starts
		// their rollouts once it serves them (D161).
		rollout := st.Progressive && workflow.GetVersion(ctx, "flag-rollout", workflow.DefaultVersion, 1) >= 1
		if rollout {
			stageReq.Flags = plan.Flags
		}
		status, reason, failed, deployed := deployStage(ctx, stageReq, rollout)
		if status == domain.ReleaseSucceeded && len(st.VerifyTargets) > 0 && workflow.GetVersion(ctx, "release-verify-runs", workflow.DefaultVersion, 1) >= 1 {
			startVerifyRuns(ctx, plan.ReleaseID, st)
		}
		if status != domain.ReleaseSucceeded {
			finishRelease(ctx, plan.ReleaseID, status, reason)
			// A failed verification is a bug in what the release contains:
			// open an issue for it (D115). Other failures are the stage's.
			// So is a deployment the driver failed or found unhealthy, rolled
			// back or not (M18, D224).
			report := activities.ReleaseFailureReport{ReleaseID: plan.ReleaseID, Repo: repo, SHA: sha,
				Stage: st.Name, URL: st.URL, RolledBack: status == domain.ReleaseRolledBack}
			open := false
			switch {
			case failed != nil && workflow.GetVersion(ctx, "release-bug-issue", workflow.DefaultVersion, 1) >= 1:
				report.Verification, open = *failed, true
			case failed == nil && deployed != "" && workflow.GetVersion(ctx, "release-deployment-bug-issue", workflow.DefaultVersion, 1) >= 1:
				report.Deployment, open = deployed, true
			}
			if open {
				if agent {
					// The agent reads the failure first, in the repository of
					// the stage that failed; its analysis is a section of the
					// issue (D129).
					r := agentReq
					r.Repo, r.SHA, r.BaseBranch = subject.Repo, subject.SHA, subject.BaseBranch
					r.Step, r.Failure = activities.ReleaseStepAnalysis, &report
					report.Analysis, _ = releaseAgentSession(ctx, r)
				}
				reportReleaseFailure(ctx, report)
			}
			return
		}
	}
	if agent {
		notes.Wait(ctx)
	}
	finishRelease(ctx, plan.ReleaseID, domain.ReleaseSucceeded, "")
	if !agent {
		return
	}
	if !perRepo {
		publishVersion(ctx, plan.ReleaseID)
		return
	}
	for _, vr := range plan.Repos {
		if vr.Versioned {
			publishRepoVersion(ctx, plan.ReleaseID, vr.Repo)
		}
	}
}

// startVerifyRuns starts the Verify runs of the stage's afterRelease targets
// (M20, D250). The release never waits for them, and a start that fails is
// logged and goes no further.
func startVerifyRuns(ctx workflow.Context, releaseID string, st activities.ReleaseStage) {
	var a *activities.Activities
	opts := shortOptions
	opts.RetryPolicy = &temporal.RetryPolicy{MaximumAttempts: 2}
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), a.StartVerifyRuns,
		activities.StartVerifyRunsRequest{ReleaseID: releaseID, Stage: st.Name, Targets: st.VerifyTargets}).Get(ctx, nil)
	if err != nil {
		workflow.GetLogger(ctx).Warn("starting the Verify runs after a stage failed", "release", releaseID, "stage", st.Name, "error", err)
	}
}

// stageSubject is the repository and commit a stage deploys (D185): those of
// the repository that declares it when the release is of several repositories,
// else the primary's.
func stageSubject(plan activities.ReleasePlan, st activities.ReleaseStage, perRepo bool, repo, sha, base string) activities.StageSubject {
	if perRepo && st.Repo != "" {
		for _, r := range plan.Repos {
			if r.Repo == st.Repo {
				return activities.StageSubject{Repo: r.Repo, SHA: r.SHA, BaseBranch: r.BaseBranch}
			}
		}
	}
	return activities.StageSubject{Repo: repo, SHA: sha, BaseBranch: base}
}

// deployStage deploys the release to one stage: succeeded, or failed or
// rolled back with the reason. failed is the verification when it failed;
// deployment is the reason when the deployment itself failed, before it was
// verified (M18, D224).
// With rollout, the stage is progressive (D161): it publishes req.Flags and
// waits for the stage to serve them, then starts a rollout per flag and
// passes, without waiting for the rollouts: a flag chooses who sees what is
// already deployed.
func deployStage(ctx workflow.Context, req activities.StageRequest, rollout bool) (status domain.ReleaseStatus, reason string, failed *activities.Verification, deployment string) {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	if err := workflow.ExecuteActivity(short, a.StartDeployment, req).Get(ctx, &req.DeploymentID); err != nil {
		return domain.ReleaseFailed, fmt.Sprintf("%s: recording the deployment failed: %v", req.Stage.Name, err), nil, ""
	}
	if err := workflow.ExecuteActivity(short, a.PublishStage, req).Get(ctx, nil); err != nil {
		reason = "publishing failed: " + err.Error()
	}
	if reason == "" {
		var st activities.StageStatus
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, awaitOptions), a.AwaitStage, req).Get(ctx, &st); err != nil {
			reason = "waiting for the stage failed: " + err.Error()
		} else if !st.Ready {
			reason = st.Reason
		}
	}
	if reason == "" && rollout && len(req.Flags) > 0 {
		err := workflow.ExecuteActivity(short, a.StartFlagRollouts, activities.StartFlagRolloutsRequest{
			ReleaseID: req.ReleaseID, Repo: req.Repo, Flags: req.Flags, Stage: req.Stage}).Get(ctx, nil)
		if err != nil {
			reason = "starting the flags' rollouts failed: " + err.Error()
		}
	}
	if reason != "" {
		deployment = reason
	}
	if reason == "" {
		reason, failed = verifyStage(ctx, &req)
	}
	if reason == "" {
		if err := workflow.ExecuteActivity(short, a.EndDeployment, activities.EndDeploymentRequest{DeploymentID: req.DeploymentID, Succeeded: true}).Get(ctx, nil); err != nil {
			return domain.ReleaseFailed, fmt.Sprintf("%s: recording the deployment failed: %v", req.Stage.Name, err), nil, ""
		}
		return domain.ReleaseSucceeded, "", nil, ""
	}

	reason = req.Stage.Name + ": " + reason
	defer func() {
		// The deployment's error is the whole reason, with the rollback's.
		if deployment != "" {
			deployment = reason
		}
	}()
	_ = workflow.ExecuteActivity(short, a.EndDeployment, activities.EndDeploymentRequest{DeploymentID: req.DeploymentID, Reason: reason}).Get(ctx, nil)
	if !req.Stage.Rollback {
		return domain.ReleaseFailed, reason, failed, deployment
	}
	if why := rollbackStageFlags(ctx, req); why != "" {
		reason += "; " + why
	}
	if err := workflow.ExecuteActivity(short, a.RollbackStage, req).Get(ctx, nil); err != nil {
		reason += "; rolling back failed: " + err.Error()
		return domain.ReleaseFailed, reason, failed, deployment
	}
	return domain.ReleaseRolledBack, reason, failed, deployment
}

// approveStage waits for a person to approve the release before it deploys to
// a gated stage (D139). It returns "" once approved, else why the release
// stops before the stage: rejected, no decision in time, or canceled. The
// decision arrives as the HumanDecisionSignal an Interpret gate gets.
func approveStage(ctx workflow.Context, req activities.ReleaseGateRequest) string {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	timeout := time.Duration(config.DefaultHumanTimeout)
	req.ExpiresAt = workflow.Now(ctx).Add(timeout)
	var stepRunID string
	if err := workflow.ExecuteActivity(short, a.OpenReleaseGate, req).Get(ctx, &stepRunID); err != nil {
		return "opening the human gate failed: " + err.Error()
	}
	return awaitApproval(ctx, stepRunID, timeout, "the release was canceled")
}

// awaitApproval waits for a person to decide the human gate of stepRunID, as
// a release's stage gate (D139) and a preview check's (D158) do outside an
// Interpret run. It returns "" once approved, else why not: rejected, no
// decision in time, or canceled, which the gate then records with canceled as
// its comment.
func awaitApproval(ctx workflow.Context, stepRunID string, timeout time.Duration, canceled string) string {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	decisions := workflow.GetSignalChannel(ctx, HumanDecisionSignal)
	timerCtx, cancelTimer := workflow.WithCancel(ctx)
	timer := workflow.NewTimer(timerCtx, timeout)
	var decision *HumanDecision
	expired := false
	for decision == nil && !expired && ctx.Err() == nil {
		sel := workflow.NewSelector(ctx)
		sel.AddReceive(decisions, func(c workflow.ReceiveChannel, _ bool) {
			var d HumanDecision
			c.Receive(ctx, &d)
			if d.StepRunID == stepRunID {
				decision = &d
			}
		})
		sel.AddFuture(timer, func(workflow.Future) { expired = true })
		sel.Select(ctx)
	}
	cancelTimer()

	closing := activities.HumanGateClose{StepRunID: stepRunID, Status: domain.ApprovalTimedOut}
	why := fmt.Sprintf("no human decision within %s", timeout)
	switch {
	case ctx.Err() != nil:
		ctx, _ = workflow.NewDisconnectedContext(ctx)
		short = workflow.WithActivityOptions(ctx, shortOptions)
		closing = activities.HumanGateClose{StepRunID: stepRunID, Status: domain.ApprovalRejected, By: "frankie", Comment: canceled}
		why = "canceled while waiting for a human decision"
	case decision != nil && decision.Approved:
		closing, why = activities.HumanGateClose{StepRunID: stepRunID, Status: domain.ApprovalApproved, By: decision.By, Comment: decision.Comment}, ""
	case decision != nil:
		closing = activities.HumanGateClose{StepRunID: stepRunID, Status: domain.ApprovalRejected, By: decision.By, Comment: decision.Comment}
		why = "rejected by " + decision.By
		if decision.Comment != "" {
			why += ": " + decision.Comment
		}
	}
	if err := workflow.ExecuteActivity(short, a.CloseHumanGate, closing).Get(ctx, nil); err != nil {
		return "recording the decision failed: " + err.Error()
	}
	return why
}

// reportReleaseFailure opens the bug issue of a failed verification; a failure
// to open it is logged, the release's outcome is already recorded.
func reportReleaseFailure(ctx workflow.Context, report activities.ReleaseFailureReport) {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	var ref string
	if err := workflow.ExecuteActivity(short, a.ReportReleaseFailure, report).Get(ctx, &ref); err != nil {
		workflow.GetLogger(ctx).Error("opening the release's bug issue failed", "release", report.ReleaseID, "error", err)
		return
	}
	workflow.GetLogger(ctx).Info("opened the release's bug issue", "release", report.ReleaseID, "issue", ref)
}

// finishRelease records the release's outcome, even while canceling.
func finishRelease(ctx workflow.Context, releaseID string, status domain.ReleaseStatus, reason string) {
	var a *activities.Activities
	cleanup, _ := workflow.NewDisconnectedContext(ctx)
	cleanup = workflow.WithActivityOptions(cleanup, shortOptions)
	if err := workflow.ExecuteActivity(cleanup, a.FinishRelease, activities.FinishReleaseRequest{ReleaseID: releaseID, Status: status, Reason: reason}).Get(cleanup, nil); err != nil {
		workflow.GetLogger(ctx).Error("recording the release's outcome failed", "release", releaseID, "error", err)
	}
}
