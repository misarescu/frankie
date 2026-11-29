package workflow

import (
	"fmt"
	"strings"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// verifyStage verifies the stage once it runs the release: "" when it passed,
// else why not, and the verification itself when it failed, as the release's
// bug (D115). A stage whose flag driver publishes the release's flags is
// verified in both flag states (D162), otherwise once.
func verifyStage(ctx workflow.Context, req *activities.StageRequest) (reason string, failed *activities.Verification) {
	if !verifiesFlagStates(ctx, *req) {
		return verifyOnce(ctx, *req, "")
	}
	return verifyFlagStates(ctx, req)
}

// verifyOnce runs the stage's verification for req and judges it. in names
// the flag state it runs in, "" when the release has no flags.
func verifyOnce(ctx workflow.Context, req activities.StageRequest, in string) (reason string, failed *activities.Verification) {
	var a *activities.Activities
	var v activities.Verification
	switch err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, verifyOptions), a.VerifyStage, req).Get(ctx, &v); {
	case err != nil:
		return "verification could not run" + in + ": " + err.Error(), nil
	case !v.Passed && v.Inconclusive:
		// Not a judgement of the release: the stage failed, no bug (D116).
		return "verification could not judge the release" + in + ": " + v.Summary, nil
	case !v.Passed:
		reason = "verification failed" + in + ": " + v.Summary
		if in != "" {
			// The bug issue says which flag state failed.
			v.Summary = strings.TrimPrefix(in, " ") + ": " + v.Summary
		}
		return reason, &v
	}
	return "", nil
}

// verifiesFlagStates reports whether the stage verifies the release in both
// flag states: it runs the e2e suite, its flag driver is set and the release
// ships flags.
func verifiesFlagStates(ctx workflow.Context, req activities.StageRequest) bool {
	f := req.Stage.Flags
	return req.Stage.Verify == config.VerifyE2ESuite && f != nil && len(f.Keys) > 0 &&
		workflow.GetVersion(ctx, "flag-states", workflow.DefaultVersion, 1) >= 1
}

// verifyFlagStates publishes the release's flags to the stage's flag file,
// where they start off, verifies with them off, turns them on and verifies
// again (D162). The flags stay on afterwards. A failure to change the flags is
// the stage's, not a failed verification.
func verifyFlagStates(ctx workflow.Context, req *activities.StageRequest) (reason string, failed *activities.Verification) {
	var a *activities.Activities
	short := workflow.WithActivityOptions(ctx, shortOptions)
	defer func() { req.FlagState = "" }()
	if err := workflow.ExecuteActivity(short, a.PublishStageFlags, *req).Get(ctx, &req.FlagDriverState); err != nil {
		return "publishing the flags failed: " + err.Error(), nil
	}
	if why := awaitFlags(ctx, *req); why != "" {
		return why, nil
	}
	req.FlagState = domain.FlagsOff
	if reason, failed = verifyOnce(ctx, *req, " with the flags off"); reason != "" {
		return reason, failed
	}
	if err := workflow.ExecuteActivity(short, a.PromoteStageFlags, *req).Get(ctx, &req.FlagDriverState); err != nil {
		return "turning the flags on failed: " + err.Error(), nil
	}
	if why := awaitFlags(ctx, *req); why != "" {
		return why, nil
	}
	req.FlagState = domain.FlagsOn
	return verifyOnce(ctx, *req, " with the flags on")
}

// awaitFlags waits until the stage's flag driver reports that flagd serves the
// flags as published; "" when it does, else why not.
func awaitFlags(ctx workflow.Context, req activities.StageRequest) string {
	var a *activities.Activities
	var st activities.StageStatus
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, awaitOptions), a.AwaitStageFlags, req).Get(ctx, &st); err != nil {
		return "waiting for the flags failed: " + err.Error()
	}
	if !st.Ready {
		return st.Reason
	}
	return ""
}

// rollbackStageFlags puts the stage's flag file back to what it was before the
// release, when the release changed it; "" when nothing is left to undo or it
// worked, else why not. It runs before the stage's own rollback.
func rollbackStageFlags(ctx workflow.Context, req activities.StageRequest) string {
	if len(req.FlagDriverState) == 0 {
		return ""
	}
	var a *activities.Activities
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), a.RollbackStageFlags, req).Get(ctx, nil); err != nil {
		return fmt.Sprintf("rolling back the flags failed: %v", err)
	}
	return ""
}
