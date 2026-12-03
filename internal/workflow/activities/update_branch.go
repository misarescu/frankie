package activities

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/sandbox"
)

// BranchUpdateRequest is one update of a branch with another, as one
// execution of a step whose StepRun exists: a queued change request's branch
// with its base branch (D87), or an issue's branch with a side writer's
// branch (D122).
type BranchUpdateRequest struct {
	Issue     IssueRunInput
	RunID     string
	StepRunID string
	StepID    string
	Branch    string
	HeadSHA   string // the commit the branch must still point to
	Method    domain.MergeMethod
	// From is the branch merged or rebased in; empty: the issue's base branch.
	From string `json:",omitempty"`
	// M16: Start is the commit to build on, an ancestor of the branch head;
	// empty: HeadSHA. HeadSHA stays the lease.
	Start string `json:",omitempty"`
	// Mode is "" (merge or rebase per Method), BranchModeReset (point the
	// branch at Start) or BranchModeSync (record From's tip as merged when its
	// tree is Expect's; Expect is required).
	Mode   string `json:",omitempty"`
	Expect string `json:",omitempty"`
}

// Branch update modes (M16).
const (
	BranchModeReset = "reset"
	BranchModeSync  = "sync"
)

var updateSHARE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// validate checks the M16 fields before a pod is made for them.
func (r BranchUpdateRequest) validate() error {
	var errs []error
	if r.Start != "" && !updateSHARE.MatchString(r.Start) {
		errs = append(errs, fmt.Errorf("start %q is not a full SHA", r.Start))
	}
	if r.Expect != "" && !updateSHARE.MatchString(r.Expect) {
		errs = append(errs, fmt.Errorf("expect %q is not a full SHA", r.Expect))
	}
	switch r.Mode {
	case "":
		if r.Expect != "" {
			errs = append(errs, errors.New("expect is only for sync"))
		}
	case BranchModeReset:
		if r.Start == "" {
			errs = append(errs, errors.New("reset needs a start commit"))
		}
		if r.Expect != "" {
			errs = append(errs, errors.New("expect is only for sync"))
		}
	case BranchModeSync:
		if r.Expect == "" {
			errs = append(errs, errors.New("sync needs an expected commit"))
		}
	default:
		errs = append(errs, fmt.Errorf("mode %q is not reset or sync", r.Mode))
	}
	return errors.Join(errs...)
}

// Branch update outcomes.
const (
	BranchUpToDate = "uptodate" // the branch already contains its base
	BranchUpdated  = "updated"  // the base was merged or rebased in and pushed
	BranchMoved    = "moved"    // the branch no longer points to HeadSHA
	BranchConflict = "conflict" // the base cannot be taken in cleanly
	BranchDiverged = "diverged" // sync: the base tip's tree is not the expected one (M16)
)

// BranchUpdateResult is what the update did.
type BranchUpdateResult struct {
	Outcome   string
	HeadSHA   string // the branch's head now
	BaseSHA   string // the base commit the branch contains
	Conflicts []string
}

// updatePod sizes the update pod: it runs only git.
var (
	updateLimits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")}
	updateCPU    = resource.MustParse("250m")
)

const updateDeadline = 10 * time.Minute

// UpdateBranch brings a branch up to date with another, From (by default the
// issue's base branch, D87), in a fresh pod that runs only git: it merges From
// in, or rebases onto it for rebase merges, and pushes only if the branch
// still points to HeadSHA. Merging a side writer's branch into the issue's
// branch (D122) is the same update. A pushed head is checked against the provider before it
// is reported. The pod is keyed by the StepRun, so a retry adopts it.
func (a *Activities) UpdateBranch(ctx context.Context, req BranchUpdateRequest) (BranchUpdateResult, error) {
	id, err := uuid.Parse(req.StepRunID)
	if err != nil {
		return BranchUpdateResult{}, temporal.NewNonRetryableApplicationError("bad step run id", "input", err)
	}
	if err := req.validate(); err != nil {
		return BranchUpdateResult{}, temporal.NewNonRetryableApplicationError("invalid branch update", "input", err)
	}
	ctx = withProviderWaits(ctx)
	step, err := a.Store.GetStepRun(ctx, id)
	if err != nil {
		return BranchUpdateResult{}, err
	}
	if step.Status.Terminal() {
		return BranchUpdateResult{}, temporal.NewNonRetryableApplicationError(
			"the branch update finished but its result was lost; retry the issue", "lost", nil)
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecPending, domain.ExecRunning); err != nil && step.Status != domain.ExecRunning {
		return BranchUpdateResult{}, err
	}
	token, err := a.Signer.Issue(gitproxy.Grant{Repo: req.Issue.Repo, IssueKey: req.Issue.IssueKey, StepRunID: req.StepRunID}, updateDeadline+10*time.Minute)
	if err != nil {
		return BranchUpdateResult{}, err
	}
	mode := sandbox.UpdateMerge
	if req.Method == domain.MergeRebase {
		mode = sandbox.UpdateRebase
	}
	pod, err := sandbox.BranchUpdatePod(sandbox.BranchUpdatePodSpec{
		GitPodSpec: a.gitPodSpec(stepPodName(req.Issue.IssueKey, req.StepID, req.StepRunID), req.Issue, req.RunID, req.StepRunID, token),
		Branch:     req.Branch, HeadSHA: req.HeadSHA, BaseBranch: cmp.Or(req.From, req.Issue.BaseBranch), Mode: mode,
		Start: req.Start, Op: sandbox.BranchUpdateOp(req.Mode), Expect: req.Expect,
	})
	if err != nil {
		return BranchUpdateResult{}, temporal.NewNonRetryableApplicationError("invalid branch update pod spec", "config", err)
	}
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	if _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return BranchUpdateResult{}, fmt.Errorf("create branch update pod: %w", err)
	}
	if _, err := a.Store.SetStepRunPod(ctx, id, pod.Name); err != nil {
		return BranchUpdateResult{}, err
	}
	finished, err := a.waitForGatePod(ctx, pod.Name)
	if err != nil {
		return BranchUpdateResult{}, err
	}
	update, err := a.branchUpdate(ctx, finished)
	if err != nil {
		return BranchUpdateResult{}, err
	}
	if update.Outcome == BranchUpdated {
		// The report came from a pod running git on the agent's branch; the
		// provider says what the branch is.
		head, found, err := a.GitHub.BranchHead(ctx, req.Issue.Repo, req.Branch)
		if err != nil {
			return BranchUpdateResult{}, err
		}
		if !found || head != update.HeadSHA {
			return BranchUpdateResult{}, fmt.Errorf("branch update reported %s but %s is at %q", update.HeadSHA, req.Branch, head)
		}
	}
	if update.HeadSHA != "" {
		if _, err := a.Store.SetStepRunCommit(ctx, id, update.HeadSHA); err != nil {
			return BranchUpdateResult{}, err
		}
	}
	status := domain.ExecSucceeded
	if update.Outcome == BranchMoved || update.Outcome == BranchConflict || update.Outcome == BranchDiverged {
		status = domain.ExecFailed
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecRunning, status); err != nil {
		return BranchUpdateResult{}, err
	}
	if err := pods.Delete(context.WithoutCancel(ctx), pod.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		a.Log.Warn("branch update pod not deleted", "pod", pod.Name, "error", err)
	}
	return update, nil
}

// branchUpdate reads the update container's exit code and report.
func (a *Activities) branchUpdate(ctx context.Context, p *corev1.Pod) (BranchUpdateResult, error) {
	for _, s := range p.Status.ContainerStatuses {
		if s.Name != sandbox.BranchUpdateContainer || s.State.Terminated == nil {
			continue
		}
		u, err := sandbox.ParseBranchUpdate(s.State.Terminated.ExitCode, s.State.Terminated.Message)
		if err != nil {
			return BranchUpdateResult{}, fmt.Errorf("%w: %s", err, a.logTail(ctx, p.Name, sandbox.BranchUpdateContainer))
		}
		return BranchUpdateResult{Outcome: u.Outcome, HeadSHA: u.HeadSHA, BaseSHA: u.BaseSHA, Conflicts: u.Conflicts}, nil
	}
	if p.Status.Reason == "DeadlineExceeded" {
		return BranchUpdateResult{}, fmt.Errorf("branch update pod %s exceeded its deadline", p.Name)
	}
	return BranchUpdateResult{}, fmt.Errorf("branch update pod %s ended without a result", p.Name)
}

// gitPodSpec is the part of a git-only pod (a branch update or a revert) that
// does not depend on what it does: the issue's repository through the git
// proxy with token, in the agents' namespace and pool.
func (a *Activities) gitPodSpec(name string, issue IssueRunInput, runID, stepRunID, token string) sandbox.GitPodSpec {
	return sandbox.GitPodSpec{
		Name: name, Namespace: a.Agent.Namespace, Image: a.Agent.RunnerImage,
		RuntimeClassName: a.Agent.RuntimeClass, ServiceAccountName: a.Agent.ServiceAccount,
		RunID: runID, StepRunID: stepRunID, IssueKey: issue.IssueKey,
		Limits: updateLimits, CPURequest: updateCPU, WorkspaceSize: a.Gate.WorkspaceSize, Deadline: updateDeadline,
		EgressProxyURL: a.Agent.EgressProxyURL, NoProxy: a.Agent.NoProxy, NodeSelector: a.Agent.NodeSelector, Tolerations: a.Agent.Tolerations, GuestMemoryHeadroom: a.Agent.GuestMemoryHeadroom,
		CloneURL: strings.TrimSuffix(a.Agent.GitProxyURL, "/") + "/git/" + issue.Repo + ".git", Token: token,
		AuthorName: a.Agent.AuthorName, AuthorEmail: a.Agent.AuthorEmail,
	}
}
