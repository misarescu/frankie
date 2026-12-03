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

// FlagRolloutInput is one rollout of a flag (D161).
type FlagRolloutInput = activities.FlagRolloutInput

// FlagRolloutWorkflowID names the workflow that rolls one flag out.
func FlagRolloutWorkflowID(project string, key domain.FlagKey) string {
	return activities.FlagRolloutWorkflowID(project, key)
}

// promoteOptions cover moving a flag a step on: a commit to the flag file,
// which another rollout's commit may have made stale; the driver refuses
// then, and the Activity tries again.
var promoteOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 5 * time.Minute,
	RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 10, InitialInterval: 3 * time.Second},
}

// FlagRollout rolls one feature flag out through the steps of the progressive
// stage it was introduced at (D161). It runs as a Run of the flag. For each
// step from in.From: a step that asks for a person's approval opens a human
// gate, which the approvals inbox shows, and waits for the decision; a step
// that was approved, or needs none, moves the flag through the stage's driver
// and waits until the stage serves it, then records the flag's new state. A
// rejection or no decision in time holds the flag where it is, with the
// reason, until a person resumes the rollout. A promotion that is not served in
// time is rolled back when the driver can, and holds the flag too. The flag is
// at full once the last step is recorded, which starts its cleanup clock.
func FlagRollout(ctx workflow.Context, in FlagRolloutInput) error {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	var started activities.FlagRolloutStarted
	if err := workflow.ExecuteActivity(short, a.StartFlagRolloutRun, in).Get(ctx, &started); err != nil {
		return fmt.Errorf("starting the rollout of flag %s: %w", in.Key, err)
	}
	res := rollOut(ctx, in, started.RunID)

	// Record the outcome even when the rollout was canceled.
	done, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	end := activities.EndFlagRolloutRequest{FlagID: in.FlagID, RunID: started.RunID, StepRunID: res.stepRunID, Status: res.status, HeldReason: res.held}
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(done, shortOptions), a.EndFlagRollout, end).Get(done, nil); err != nil {
		return fmt.Errorf("recording the end of the rollout of flag %s: %w", in.Key, err)
	}
	return nil
}

// flagRolloutResult is how a rollout ended: the run's status, why the flag is
// held when the rollout stopped short, and the step that was in flight.
type flagRolloutResult struct {
	status    domain.ExecStatus
	held      string
	stepRunID string
}

// rollOut runs the steps of the rollout.
func rollOut(ctx workflow.Context, in FlagRolloutInput, runID string) flagRolloutResult {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	for i := max(in.From, 0); i < len(in.Stage.Steps); i++ {
		step := activities.FlagStep{FlagID: in.FlagID, RunID: runID, Repo: in.Repo, Stage: in.Stage, Index: i}
		name := step.StepID()
		stop := func(why string) flagRolloutResult {
			res := flagRolloutResult{status: domain.ExecFailed, held: fmt.Sprintf("step %s: %s", name, why), stepRunID: step.StepRunID}
			if ctx.Err() != nil {
				res.status = domain.ExecCanceled
			}
			return res
		}

		timeout := time.Duration(config.DefaultHumanTimeout)
		step.ExpiresAt = workflow.Now(ctx).Add(timeout)
		if err := workflow.ExecuteActivity(short, a.OpenFlagStep, step).Get(ctx, &step.StepRunID); err != nil {
			return stop("recording the step failed: " + err.Error())
		}
		if step.Step().Approval() {
			// The release agent advises the person while the gate waits (D212).
			advice := startRolloutAdvice(ctx, step)
			why := awaitApproval(ctx, step.StepRunID, timeout, "the rollout was canceled")
			advice.stop(ctx)
			if why != "" {
				return stop(why)
			}
		}

		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, promoteOptions), a.PromoteFlag, step).Get(ctx, &step.DriverState); err != nil {
			return stop("promoting the flag failed: " + err.Error())
		}
		var st activities.StageStatus
		var why string
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, awaitOptions), a.AwaitFlag, step).Get(ctx, &st); err != nil {
			why = "waiting for the stage to serve the flag failed: " + err.Error()
		} else if !st.Ready {
			why = st.Reason
		}
		if why != "" {
			if step.Stage.Rollback {
				why += rollBackFlag(ctx, step)
			}
			return stop(why)
		}
		if err := workflow.ExecuteActivity(short, a.RecordFlagStep, step).Get(ctx, nil); err != nil {
			return stop("recording the flag's new state failed: " + err.Error())
		}
	}
	return flagRolloutResult{status: domain.ExecSucceeded}
}

// rollBackFlag puts a flag back after a promotion that was not served, and
// says how that went, to append to the reason the flag is held for. It runs
// even when the rollout is being canceled.
func rollBackFlag(ctx workflow.Context, step activities.FlagStep) string {
	var a *activities.Activities
	cleanup, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(cleanup, promoteOptions), a.RollbackFlag, step).Get(cleanup, nil); err != nil {
		return "; rolling the flag back failed: " + err.Error()
	}
	return "; the flag was rolled back"
}

// rolloutAdvice is the release agent's session beside a rollout step's human
// gate (D212): it reads the stage and proposes advance or hold, which the
// gate shows. A nil one is no session.
type rolloutAdvice struct {
	cancel workflow.CancelFunc
	done   workflow.Future
}

// startRolloutAdvice starts the advice session of a step whose gate just
// opened, when the project has the release agent on, and returns at once; the
// session runs next to the wait for the decision. It never fails the rollout:
// a plan that cannot be made, or a session that fails, is logged and the
// person decides without advice.
func startRolloutAdvice(ctx workflow.Context, step activities.FlagStep) *rolloutAdvice {
	if workflow.GetVersion(ctx, "rollout-advice", workflow.DefaultVersion, 1) < 1 {
		return nil
	}
	var a *activities.Activities
	log := workflow.GetLogger(ctx)
	var plan activities.RolloutAdvicePlan
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.PlanRolloutAdvice, step).Get(ctx, &plan); err != nil {
		log.Warn("planning the advice on a rollout step failed", "step", step.StepID(), "error", err)
		return nil
	}
	if !plan.Advise {
		return nil
	}
	sessionCtx, cancel := workflow.WithCancel(ctx)
	done, settle := workflow.NewFuture(ctx)
	workflow.Go(sessionCtx, func(c workflow.Context) {
		defer settle.Set(nil, nil)
		if _, failed := releaseAgentSession(c, plan.Request); failed != "" {
			log.Info("the advice on a rollout step did not finish", "step", step.StepID(), "reason", failed)
		}
	})
	return &rolloutAdvice{cancel: cancel, done: done}
}

// stop ends the session once the gate is decided: one still running is
// canceled, with its pod deleted and its step ended as canceled, and waited
// for, so the rollout does not move on, or end, with a pod left. It waits
// even when the rollout itself is canceled.
func (r *rolloutAdvice) stop(ctx workflow.Context) {
	if r == nil {
		return
	}
	if !r.done.IsReady() {
		r.cancel()
	}
	wait, cancel := workflow.NewDisconnectedContext(ctx)
	defer cancel()
	_ = r.done.Get(wait, nil)
}
