package activities

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/store"
)

// RevertRequest takes one merged member of a change set back out (D179), or
// the merged change request of an issue a person reverts (D228).
type RevertRequest struct {
	// SetID is the change set the member merged with; empty for a person's revert.
	SetID string
	// Issue is the issue as the member's repository alone sees it.
	Issue      IssueRunInput
	RunID      string
	WorkflowID string // the issue's workflow
	// Coordinator is the workflow that gets the revert's outcome.
	Coordinator string
	// StepRunID, StepID and Attempt are the revert's own step: the queue's
	// steps for it are recorded under StepID.
	StepRunID string
	StepID    string
	Attempt   int
	// Member is the merged change request: its merge commit and the base commit
	// it was merged onto.
	Member MemberResult
	// Branch and Number are the merged change request's.
	Branch string
	Number int
	Gates  []QueueGate
	Method domain.MergeMethod
	CILogs domain.CILogLimits `json:",omitzero"`
	// Why is who reverts the change and why, for a person's revert (D228):
	// it ends the revert's commit message and its change request's text.
	Why string `json:",omitempty"`
}

// Revert outcomes.
const (
	RevertEnqueued = "enqueued" // a revert change request was opened and put on the queue
	RevertNothing  = "nothing"  // the base branch already holds the state before the merge
	RevertFailed   = "failed"   // it cannot be reverted by Frankie: a person must
)

// RevertResult is what preparing a revert did.
type RevertResult struct {
	Outcome string
	// ChangeRequestID is the revert change request, when enqueued.
	ChangeRequestID string `json:",omitempty"`
	Number          int    `json:",omitempty"`
	Reason          string `json:",omitempty"`
}

// RevertBranch is the branch a member's revert is pushed to: beside the
// member's own, under the issue's agent branches the git proxy lets Frankie
// push (D21), named after the merge it takes out. The merge is the identity: a
// retried run of the issue branches, merges and reverts again under new names,
// so a branch of this name was made for this merge and for nothing else.
func RevertBranch(branch, mergeSHA string) string {
	return path.Join(path.Dir(branch), fmt.Sprintf("revert-%s-%s", path.Base(branch), mergeSHA[:min(len(mergeSHA), 12)]))
}

// RevertMerged takes a merged member of a change set back out of its
// repository's base branch (D179): a git-only pod commits the inverse of what
// the merge brought in on top of the base branch's head and pushes it to a new
// agent branch, a change request is opened for that branch, and it is put on
// the repository's merge queue, where it takes its turn like any other and the
// queue's checks judge it. Idempotent: a retry runs the pod again, which adopts
// the branch an earlier try pushed only when it is the revert of this merge, and
// finds the change request it made.
func (a *Activities) RevertMerged(ctx context.Context, req RevertRequest) (RevertResult, error) {
	stepID, err1 := uuid.Parse(req.StepRunID)
	var setID uuid.UUID
	var err2 error
	if req.SetID != "" {
		setID, err2 = uuid.Parse(req.SetID)
	}
	memberID, err3 := uuid.Parse(req.Member.ChangeRequestID)
	issueID, err4 := uuid.Parse(req.Issue.IssueID)
	runID, err5 := uuid.Parse(req.RunID)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return RevertResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if a.Queue == nil {
		return RevertResult{}, temporal.NewNonRetryableApplicationError("the merge queue is not configured", "config", nil)
	}
	step, err := a.Store.GetStepRun(ctx, stepID)
	if err != nil {
		return RevertResult{}, err
	}
	if step.Status == domain.ExecPending {
		if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
			return RevertResult{}, err
		}
	}
	repo := req.Issue.Repo
	if reason := unrevertable(req.Member, req.Method); reason != "" {
		return a.revertNotMade(ctx, stepID, sandbox.BranchRevert{Outcome: revertUnknown, Missing: reason}), nil
	}
	branch := RevertBranch(req.Branch, req.Member.MergeSHA)
	r, err := a.prepareRevert(ctx, req, stepID, branch)
	if err != nil {
		return RevertResult{}, err
	}
	if r.Outcome != sandbox.RevertDone {
		return a.revertNotMade(ctx, stepID, r), nil
	}
	head := r.HeadSHA
	title := fmt.Sprintf("Revert %s: %s (#%d)", req.Issue.IssueKey, req.Issue.Title, req.Number)
	body := fmt.Sprintf("Reverts #%d, which merged %s into `%s`.\n\n%s", req.Number, req.Member.MergeSHA, req.Issue.BaseBranch, revertWhy(req,
		"The change was one of a change set across several repositories, and a later member of the set did not merge, so Frankie takes this one back out; the run goes back to the coder."))
	pr, err := a.GitHub.OpenPullRequest(ctx, repo, branch, req.Issue.BaseBranch, title, body)
	if err != nil {
		return RevertResult{}, err
	}
	cr, err := a.Store.UpsertRevertChangeRequest(ctx, store.NewRevertChangeRequest{
		NewChangeRequest: store.NewChangeRequest{IssueID: issueID, RunID: runID, Repo: repo, Number: pr.Number,
			ProviderRef: pr.URL, Branch: branch, HeadSHA: head},
		ChangeSetID: setID, RevertOf: memberID,
	})
	if err != nil {
		return RevertResult{}, err
	}
	if _, err := a.Store.SetStepRunCommit(ctx, stepID, head); err != nil {
		return RevertResult{}, err
	}
	err = a.signalQueue(ctx, QueueEntry{
		Issue: req.Issue, RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: req.StepID, Attempt: req.Attempt,
		ChangeRequestID: cr.ID.String(), Number: pr.Number, Branch: branch, HeadSHA: head,
		Gates: req.Gates, Method: req.Method, CILogs: req.CILogs, Title: title + fmt.Sprintf(" (#%d)", pr.Number),
		SetID: req.SetID, Revert: true, ReportTo: req.Coordinator,
	})
	if err != nil {
		return RevertResult{}, err
	}
	return RevertResult{Outcome: RevertEnqueued, ChangeRequestID: cr.ID.String(), Number: pr.Number}, nil
}

// revertWhy is why a change is reverted: the person's words (D228), or else
// what a change set's revert says (D179).
func revertWhy(req RevertRequest, set string) string {
	if req.SetID == "" && req.Why != "" {
		return req.Why
	}
	return set
}

// revertUnknown is the outcome of a revert Frankie cannot even try: Missing says why.
const revertUnknown = "unknown"

// unrevertable says why a merge cannot be taken out by Frankie before any pod
// runs: the merge commit is not known, or the base commit it was merged onto is
// not known and the merge was a rebase, whose last commit's parent is not it.
func unrevertable(m MemberResult, method domain.MergeMethod) string {
	switch {
	case m.MergeSHA == "":
		return "the merge commit is not known"
	case m.BaseSHA == "" && method == domain.MergeRebase:
		return "the base commit a rebase merge was made on is not known"
	}
	return ""
}

// revertNotMade ends the revert's step when its pod made no revert.
func (a *Activities) revertNotMade(ctx context.Context, stepID uuid.UUID, r sandbox.BranchRevert) RevertResult {
	if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecRunning, domain.ExecFailed); err != nil {
		a.Log.Warn("revert step not ended", "step_run", stepID, "error", err)
	}
	switch r.Outcome {
	case revertUnknown:
		return RevertResult{Outcome: RevertFailed, Reason: r.Missing}
	case sandbox.RevertEmpty:
		return RevertResult{Outcome: RevertNothing, Reason: "the base branch already holds the state before the merge"}
	case sandbox.RevertConflict:
		return RevertResult{Outcome: RevertFailed, Reason: fmt.Sprintf("later changes to %v keep the merge from being taken back out cleanly", r.Conflicts)}
	}
	return RevertResult{Outcome: RevertFailed, Reason: fmt.Sprintf("commit %s is not in the base branch's history", r.Missing)}
}

// prepareRevert runs the pod that commits and pushes the revert.
func (a *Activities) prepareRevert(ctx context.Context, req RevertRequest, stepID uuid.UUID, branch string) (sandbox.BranchRevert, error) {
	token, err := a.Signer.Issue(gitproxy.Grant{Repo: req.Issue.Repo, IssueKey: req.Issue.IssueKey, StepRunID: req.StepRunID}, updateDeadline+10*time.Minute)
	if err != nil {
		return sandbox.BranchRevert{}, err
	}
	pod, err := sandbox.BranchRevertPod(sandbox.BranchRevertPodSpec{
		GitPodSpec: a.gitPodSpec(stepPodName(req.Issue.IssueKey, req.StepID, req.StepRunID), req.Issue, req.RunID, req.StepRunID, token),
		Branch:     branch, BaseBranch: req.Issue.BaseBranch, MergeSHA: req.Member.MergeSHA, BeforeSHA: req.Member.BaseSHA,
		Message: fmt.Sprintf("Revert %s: %s (#%d)\n\nThis reverts commit %s, which merged %s. %s",
			req.Issue.IssueKey, req.Issue.Title, req.Number, req.Member.MergeSHA, req.Branch, revertWhy(req, "A later member of its change set did not merge.")),
	})
	if err != nil {
		return sandbox.BranchRevert{}, temporal.NewNonRetryableApplicationError("invalid revert pod spec", "config", err)
	}
	finished, err := a.runGitPod(ctx, stepID, pod)
	if err != nil {
		return sandbox.BranchRevert{}, err
	}
	r, err := a.branchRevert(ctx, finished)
	if err != nil {
		return sandbox.BranchRevert{}, err
	}
	if r.Outcome == sandbox.RevertDone {
		// The report came from a pod running git; the provider says what the branch is.
		head, found, err := a.GitHub.BranchHead(ctx, req.Issue.Repo, branch)
		if err != nil {
			return sandbox.BranchRevert{}, err
		}
		if !found || head != r.HeadSHA {
			return sandbox.BranchRevert{}, fmt.Errorf("revert reported %s but %s is at %q", r.HeadSHA, branch, head)
		}
	}
	a.deleteGitPod(ctx, "revert", finished.Name)
	return r, nil
}

// runGitPod runs a pod that only runs git for a step and waits for it to end:
// it is created under the step's name, so a retry of the Activity adopts it.
func (a *Activities) runGitPod(ctx context.Context, stepID uuid.UUID, pod *corev1.Pod) (*corev1.Pod, error) {
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create %s pod: %w", pod.Name, err)
	}
	if _, err := a.Store.SetStepRunPod(ctx, stepID, pod.Name); err != nil {
		return nil, err
	}
	return a.waitForGatePod(ctx, pod.Name)
}

// deleteGitPod removes a git pod whose result was read; it is not worth failing for.
func (a *Activities) deleteGitPod(ctx context.Context, what, name string) {
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	if err := pods.Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		a.Log.Warn(what+" pod not deleted", "pod", name, "error", err)
	}
}

// branchRevert reads the revert container's exit code and report.
func (a *Activities) branchRevert(ctx context.Context, p *corev1.Pod) (sandbox.BranchRevert, error) {
	for _, s := range p.Status.ContainerStatuses {
		if s.Name != sandbox.BranchRevertContainer || s.State.Terminated == nil {
			continue
		}
		r, err := sandbox.ParseBranchRevert(s.State.Terminated.ExitCode, s.State.Terminated.Message)
		if err != nil {
			return sandbox.BranchRevert{}, fmt.Errorf("%w: %s", err, a.logTail(ctx, p.Name, sandbox.BranchRevertContainer))
		}
		return r, nil
	}
	if p.Status.Reason == "DeadlineExceeded" {
		return sandbox.BranchRevert{}, fmt.Errorf("revert pod %s exceeded its deadline", p.Name)
	}
	return sandbox.BranchRevert{}, fmt.Errorf("revert pod %s ended without a result", p.Name)
}
