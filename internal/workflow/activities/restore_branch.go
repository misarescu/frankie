package activities

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"
	corev1 "k8s.io/api/core/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/sandbox"
)

// RestoreRequest puts the change of a reverted member back on its agent branch
// (D179), after the revert merged.
type RestoreRequest struct {
	// Issue is the issue as the member's repository alone sees it.
	Issue IssueRunInput
	RunID string
	// StepRunID, StepID and Attempt are the restore's own step.
	StepRunID string
	StepID    string
	Attempt   int
	// Member is the merged change request the revert took out: its merge commit and
	// the base commit it was merged onto.
	Member MemberResult
	// Branch is the member's agent branch.
	Branch string
	Number int
	Method domain.MergeMethod
}

// Restore outcomes.
const (
	RestoreDone    = "restored" // the branch carries the change on top of the base branch
	RestoreNothing = "nothing"  // the base branch already holds the change
	RestoreFailed  = "failed"   // the change could not be put back: the coder must apply it again
)

// RestoreResult is what restoring did.
type RestoreResult struct {
	Outcome string
	// HeadSHA is the agent branch's head after a restore.
	HeadSHA string `json:",omitempty"`
	Reason  string `json:",omitempty"`
}

// RestoreBranch moves a reverted member's agent branch onto the base branch's
// head with the change the merge brought in committed on top (D179). A merge
// commit makes the branch an ancestor of the base branch, and a rebase merge
// puts its patches there: after the revert, the queue's update of the branch for
// the next change request would leave it with nothing to merge. A git-only pod
// commits the change again and pushes it to the agent branch, which the grant
// allows for the issue. Idempotent: a branch that already holds that tree is
// reported as it is.
func (a *Activities) RestoreBranch(ctx context.Context, req RestoreRequest) (RestoreResult, error) {
	stepID, err := uuid.Parse(req.StepRunID)
	if err != nil {
		return RestoreResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	step, err := a.Store.GetStepRun(ctx, stepID)
	if err != nil {
		return RestoreResult{}, err
	}
	if step.Status == domain.ExecPending {
		if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
			return RestoreResult{}, err
		}
	}
	if reason := unrevertable(req.Member, req.Method); reason != "" {
		return a.restoreEnded(ctx, stepID, RestoreResult{Outcome: RestoreFailed, Reason: reason}), nil
	}
	token, err := a.Signer.Issue(gitproxy.Grant{Repo: req.Issue.Repo, IssueKey: req.Issue.IssueKey, StepRunID: req.StepRunID}, updateDeadline+10*time.Minute)
	if err != nil {
		return RestoreResult{}, err
	}
	pod, err := sandbox.BranchRestorePod(sandbox.BranchRestorePodSpec{
		GitPodSpec: a.gitPodSpec(stepPodName(req.Issue.IssueKey, req.StepID, req.StepRunID), req.Issue, req.RunID, req.StepRunID, token),
		Branch:     req.Branch, BaseBranch: req.Issue.BaseBranch, MergeSHA: req.Member.MergeSHA, BeforeSHA: req.Member.BaseSHA,
		Message: fmt.Sprintf("%s: %s (#%d), again\n\nThe change of %s, which merged %s and was reverted because a later member of its change set did not merge, "+
			"on top of the base branch as it is now.", req.Issue.IssueKey, req.Issue.Title, req.Number, req.Branch, req.Member.MergeSHA),
	})
	if err != nil {
		return RestoreResult{}, temporal.NewNonRetryableApplicationError("invalid restore pod spec", "config", err)
	}
	finished, err := a.runGitPod(ctx, stepID, pod)
	if err != nil {
		return RestoreResult{}, err
	}
	r, err := a.branchRestore(ctx, finished)
	if err != nil {
		return RestoreResult{}, err
	}
	res := RestoreResult{Outcome: RestoreFailed}
	switch r.Outcome {
	case sandbox.RestoreDone:
		// The report came from a pod running git; the provider says what the branch is.
		head, found, err := a.GitHub.BranchHead(ctx, req.Issue.Repo, req.Branch)
		if err != nil {
			return RestoreResult{}, err
		}
		if !found || head != r.HeadSHA {
			return RestoreResult{}, fmt.Errorf("restore reported %s but %s is at %q", r.HeadSHA, req.Branch, head)
		}
		if _, err := a.Store.SetStepRunCommit(ctx, stepID, head); err != nil {
			return RestoreResult{}, err
		}
		res = RestoreResult{Outcome: RestoreDone, HeadSHA: head}
	case sandbox.RestoreEmpty:
		res = RestoreResult{Outcome: RestoreNothing, Reason: "the base branch already holds the change"}
	case sandbox.RestoreConflict:
		res.Reason = fmt.Sprintf("later changes to %v keep the change from being applied cleanly on the base branch", r.Conflicts)
	default:
		res.Reason = fmt.Sprintf("commit %s is not in the base branch's history", r.Missing)
	}
	a.deleteGitPod(ctx, "restore", finished.Name)
	return a.restoreEnded(ctx, stepID, res), nil
}

// restoreEnded ends the restore's step: succeeded when the branch is as wanted.
func (a *Activities) restoreEnded(ctx context.Context, stepID uuid.UUID, r RestoreResult) RestoreResult {
	to := domain.ExecSucceeded
	if r.Outcome == RestoreFailed {
		to = domain.ExecFailed
	}
	// A retry finds the step ended already: that is not worth failing for.
	if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecRunning, to); err != nil {
		a.Log.Warn("restore step not ended", "step_run", stepID, "error", err)
	}
	return r
}

// branchRestore reads the restore container's exit code and report.
func (a *Activities) branchRestore(ctx context.Context, p *corev1.Pod) (sandbox.BranchRestore, error) {
	for _, s := range p.Status.ContainerStatuses {
		if s.Name != sandbox.BranchRestoreContainer || s.State.Terminated == nil {
			continue
		}
		r, err := sandbox.ParseBranchRestore(s.State.Terminated.ExitCode, s.State.Terminated.Message)
		if err != nil {
			return sandbox.BranchRestore{}, fmt.Errorf("%w: %s", err, a.logTail(ctx, p.Name, sandbox.BranchRestoreContainer))
		}
		return r, nil
	}
	if p.Status.Reason == "DeadlineExceeded" {
		return sandbox.BranchRestore{}, fmt.Errorf("restore pod %s exceeded its deadline", p.Name)
	}
	return sandbox.BranchRestore{}, fmt.Errorf("restore pod %s ended without a result", p.Name)
}
