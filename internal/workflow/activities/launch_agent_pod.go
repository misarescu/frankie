package activities

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
)

// podName is stable per step run, so a retried launch finds its pod.
func podName(in IssueRunInput, run StartRunResult) string {
	step := "implement"
	if run.Step != nil {
		step = run.Step.StepID
	}
	return stepPodName(in.IssueKey, step, run.StepRunID)
}

// stepPodName is <issue key>-<step id>-<end of the step run ID>, with the step
// ID shortened so the name stays a valid DNS label (63 characters).
func stepPodName(issueKey, stepID, stepRunID string) string {
	return repoStepPodName(issueKey, stepID, "", stepRunID)
}

// repoStepPodName is stepPodName for one repository of a step across several
// (M15): repoSuffix, such as "-r1", sits after the step ID, which is what gets
// shortened, so each repository's pod keeps its own name however long the step
// ID is.
func repoStepPodName(issueKey, stepID, repoSuffix, stepRunID string) string {
	suffix := strings.ReplaceAll(stepRunID, "-", "")[24:]
	// The merge queue's steps of an issue across repositories are named
	// merge/<directory> (M15, D175), which is no DNS label.
	stepID = strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '-'
	}, stepID), "-")
	if room := 63 - len(issueKey) - len(suffix) - len(repoSuffix) - 2; len(stepID) > room {
		stepID = strings.TrimRight(stepID[:max(room, 1)], "-")
	}
	return fmt.Sprintf("%s-%s%s-%s", issueKey, stepID, repoSuffix, suffix)
}

// agentPodSpec is the sandboxed pod for the run's agent step. It runs in the
// repo's toolchain image when the workflow resolved one, else the base image,
// with the services the repo declares.
func (a *Activities) agentPodSpec(in IssueRunInput, run StartRunResult, services []sandbox.Service) (*corev1.Pod, error) {
	// Read-only steps mostly wait for the model (D77) and build nothing (D104).
	cpuRequest, limits := a.Agent.CPURequest, a.Agent.Limits
	role := ""
	switch {
	case run.VerifyRunID != "":
		// A Verify session runs a browser, which a reviewer's pod does not, under
		// a network policy of its own (D249).
		role = sandbox.RoleVerifyAgent
		if !a.Agent.VerifierCPURequest.IsZero() {
			cpuRequest = a.Agent.VerifierCPURequest
		}
		if !a.Agent.VerifierMemory.IsZero() {
			limits = limits.DeepCopy()
			limits[corev1.ResourceMemory] = a.Agent.VerifierMemory
		}
	case a.sessionSettings(run).readOnly:
		cpuRequest = a.Agent.ReviewerCPURequest
		if !a.Agent.ReviewerMemory.IsZero() {
			limits = limits.DeepCopy()
			limits[corev1.ResourceMemory] = a.Agent.ReviewerMemory
		}
	}
	if sz := stepSize(run); sz != nil {
		// The project's size for the role (M21, D276), within the cap its
		// snapshot was held to, replaces the chart's for the pod type.
		if p, err := sz.Parse(sizing.Cap{}); err == nil {
			cpuRequest = p.CPURequest
			limits = limits.DeepCopy()
			limits[corev1.ResourceCPU] = p.CPULimit
			limits[corev1.ResourceMemory] = p.Memory
		}
	}
	proxy, err := a.egressProxyURL(in, a.Agent.PodDeadline+10*time.Minute)
	if err != nil {
		return nil, err
	}
	return sandbox.AgentPod(sandbox.PodSpec{
		Name: podName(in, run), Namespace: a.Agent.Namespace, Image: cmp.Or(run.ToolchainImage, a.Agent.RunnerImage),
		RuntimeClassName: a.Agent.RuntimeClass, ServiceAccountName: a.Agent.ServiceAccount,
		RunID: run.RunID, StepRunID: run.StepRunID, IssueKey: in.IssueKey, Role: role,
		Limits: limits, CPURequest: cpuRequest, WorkspaceSize: a.Agent.WorkspaceSize, Deadline: a.Agent.PodDeadline,
		EgressProxyURL: proxy, NoProxy: a.Agent.NoProxy, Services: services, Env: a.Agent.Env, NodeSelector: a.Agent.NodeSelector, Tolerations: a.Agent.Tolerations, GuestMemoryHeadroom: a.Agent.GuestMemoryHeadroom,
	})
}

// LaunchAgentPod creates the sandboxed agent pod and waits for its IP.
func (a *Activities) LaunchAgentPod(ctx context.Context, in IssueRunInput, run StartRunResult) (AgentPod, error) {
	// Services come from the code the agent starts from. A Verify session drives
	// a deployed target and builds nothing, so it has none (D249).
	var services []sandbox.Service
	if run.VerifyRunID == "" {
		start, err := a.startPoint(ctx, in, run.Branch)
		if err != nil {
			return AgentPod{}, err
		}
		services, err = a.projectServices(ctx, in.Repo, start.FilesRef)
		if errors.Is(err, errInvalidProjectConfig) {
			return AgentPod{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
		}
		if err != nil {
			return AgentPod{}, err
		}
	}
	spec, err := a.agentPodSpec(in, run, services)
	if err != nil {
		return AgentPod{}, temporal.NewNonRetryableApplicationError("invalid agent pod spec", "config", err)
	}
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	if _, err := pods.Create(ctx, spec, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return AgentPod{}, fmt.Errorf("create agent pod: %w", err)
	}
	return a.awaitAgentPod(ctx, spec.Name, run.StepRunID, stepRole(run))
}

// awaitAgentPod waits until the pod name is ready for its session. When the
// activity is canceled or times out first, it deletes the pod: the workflow
// never learns its name, so nothing else would.
func (a *Activities) awaitAgentPod(ctx context.Context, name, stepRunID, role string) (AgentPod, error) {
	pods := a.Kube.CoreV1().Pods(a.Agent.Namespace)
	for {
		p, err := pods.Get(ctx, name, metav1.GetOptions{})
		if ctx.Err() != nil {
			return AgentPod{}, a.deleteAbandonedPod(ctx, name)
		}
		if err != nil {
			return AgentPod{}, fmt.Errorf("get agent pod: %w", err)
		}
		if p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "" && podReady(p) {
			stepID, _ := uuid.Parse(stepRunID)
			if _, err := a.Store.SetStepRunPod(ctx, stepID, p.Name); err != nil {
				return AgentPod{}, err
			}
			// What sizes pods and what startup costs (M21, D275): the role, and the
			// pod's own times. A measurement never fails the step.
			created, scheduled, ready := podStartupTimes(p)
			if _, err := a.Store.SetStepRunStartup(ctx, stepID, store.StepStartupRecord{Role: role, Node: p.Spec.NodeName,
				PodCreatedAt: created, PodScheduledAt: scheduled, PodReadyAt: ready}); err != nil {
				a.Log.Warn("record the pod's startup", "step_run", stepRunID, "error", err)
			}
			if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
				return AgentPod{}, err
			}
			return AgentPod{Name: p.Name, IP: p.Status.PodIP}, nil
		}
		if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			return AgentPod{Name: p.Name}, fmt.Errorf("agent pod ended before the session: %s", p.Status.Phase)
		}
		for _, s := range p.Status.ContainerStatuses {
			if w := s.State.Waiting; w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull" || w.Reason == "CreateContainerConfigError") {
				return AgentPod{Name: p.Name}, temporal.NewNonRetryableApplicationError(w.Reason+": "+w.Message, "pod", nil)
			}
		}
		activity.RecordHeartbeat(ctx, p.Status.Phase)
		select {
		case <-ctx.Done():
			return AgentPod{}, a.deleteAbandonedPod(ctx, name)
		case <-time.After(2 * time.Second):
		}
	}
}

// deleteAbandonedPod deletes a pod whose activity ended before the pod was
// ready, and returns the context's error.
func (a *Activities) deleteAbandonedPod(ctx context.Context, name string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := a.DeleteAgentPod(cleanup, name); err != nil {
		return errors.Join(ctx.Err(), fmt.Errorf("delete abandoned agent pod %s: %w", name, err))
	}
	return ctx.Err()
}

// stepSize is the pod size the project set for the step's role, if any.
func stepSize(run StartRunResult) *sizing.Size {
	if run.Step == nil || run.VerifyRunID != "" {
		return nil
	}
	return run.Step.Size
}

// stepRole is the role the step's session runs: the definition's step, a
// Verify run's verifier or the release agent. Empty for the M2 implement step,
// which has none.
func stepRole(run StartRunResult) string {
	switch {
	case run.Step != nil:
		return run.Step.Role
	case run.VerifyRunID != "":
		return verifierRoleName
	case run.ReleaseID != "":
		return releaseAgentRole
	}
	return ""
}

// podStartupTimes reads when the pod was created, scheduled to a node and
// became ready, from its metadata and conditions. The API keeps whole seconds.
// A time the pod does not show is nil.
func podStartupTimes(p *corev1.Pod) (created, scheduled, ready *time.Time) {
	if !p.CreationTimestamp.IsZero() {
		t := p.CreationTimestamp.Time
		created = &t
	}
	for _, c := range p.Status.Conditions {
		if c.Status != corev1.ConditionTrue || c.LastTransitionTime.IsZero() {
			continue
		}
		t := c.LastTransitionTime.Time
		switch c.Type {
		case corev1.PodScheduled:
			scheduled = &t
		case corev1.PodReady:
			ready = &t
		}
	}
	return created, scheduled, ready
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.ContainerStatuses {
		if !c.Ready {
			return false
		}
	}
	return len(p.Status.ContainerStatuses) > 0
}
