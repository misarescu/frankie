package activities

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
)

var (
	testInput = IssueRunInput{IssueID: "0198f2a4-1111-7000-8000-000000000001", IssueKey: "gc-1", Title: "Add search",
		Spec: "Users can search books.", Repo: "misarescu/Goodreads-Clone", BaseBranch: "main", SourceNumber: 3}
	testRun = StartRunResult{RunID: "0198f2a4-2222-7000-8000-000000000002", StepRunID: "0198f2a4-3333-7000-8000-000000000003", Branch: "agent/gc-1/add-search"}
)

func TestPodNameIsStablePerStep(t *testing.T) {
	a, b := podName(testInput, testRun), podName(testInput, testRun)
	if a != b || a != "gc-1-implement-00000003" {
		t.Errorf("podName = %q, %q", a, b)
	}
}

func TestAgentPodSpecImage(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "ghcr.io/misarescu/frankie-runner:sha-abc", RuntimeClass: "kata",
		ServiceAccount: "frankie-agent", EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour,
		Limits:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		WorkspaceSize: resource.MustParse("1Gi"),
	}}
	tests := []struct {
		name, toolchain, want string
	}{
		{"toolchain image when resolved", "localhost:30500/toolchains/o/r:tc-1", "localhost:30500/toolchains/o/r:tc-1"},
		{"base image otherwise", "", "ghcr.io/misarescu/frankie-runner:sha-abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := testRun
			run.ToolchainImage = tt.toolchain
			pod, err := a.agentPodSpec(testInput, run, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := pod.Spec.Containers[0].Image; got != tt.want {
				t.Errorf("image = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAgentPodSpecCarriesTheSandboxEnv(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour, WorkspaceSize: resource.MustParse("1Gi"),
		Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		Env:    map[string]string{"GOPROXY": "http://frankie-athens.frankie.svc:3000"},
	}}
	pod, err := a.agentPodSpec(testInput, testRun, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range pod.Spec.Containers[0].Env {
		found = found || (e.Name == "GOPROXY" && e.Value == "http://frankie-athens.frankie.svc:3000")
	}
	if !found {
		t.Errorf("runner env has no GOPROXY: %v", pod.Spec.Containers[0].Env)
	}
}

func TestPodNameUsesTheDefinitionStep(t *testing.T) {
	run := testRun
	run.Step = &AgentStep{StepID: "fix-review-findings"}
	if got := podName(testInput, run); got != "gc-1-fix-review-findings-00000003" {
		t.Errorf("podName = %q", got)
	}
	long := stepPodName("verylongkey-12345", strings.Repeat("step-", 8), testRun.StepRunID)
	if len(long) > 63 || !strings.HasPrefix(long, "verylongkey-12345-step-") || !strings.HasSuffix(long, "-00000003") || strings.Contains(long, "--") {
		t.Errorf("stepPodName = %q (%d characters)", long, len(long))
	}
}

// M15 (D175): the repository index of a gate pod survives shortening, so two
// repositories never get one pod (invariant 2).
func TestRepoStepPodNameKeepsTheRepositoryIndex(t *testing.T) {
	stepID := "the-long-gate-id-that-checks-every-repository-of-the-issue"
	seen := map[string]bool{}
	for _, suffix := range []string{"-r0", "-r1", "-r2"} {
		got := repoStepPodName("verylongkey-12345", stepID, suffix, testRun.StepRunID)
		if len(got) > 63 || !strings.HasSuffix(got, suffix+"-00000003") || strings.Contains(got, "--") {
			t.Errorf("repoStepPodName(%q) = %q (%d characters)", suffix, got, len(got))
		}
		if seen[got] {
			t.Errorf("repoStepPodName(%q) = %q, already used by another repository", suffix, got)
		}
		seen[got] = true
	}
	if got, want := repoStepPodName("gc-1", "gate", "", testRun.StepRunID), stepPodName("gc-1", "gate", testRun.StepRunID); got != want {
		t.Errorf("without a repository: %q, want %q", got, want)
	}
}

// M15 (D175, D179): the merge queue's steps of an issue across repositories are
// merge/<directory>, with the directory's own capitals; the pod's name is a DNS label.
func TestStepPodNameIsADNSLabel(t *testing.T) {
	got := stepPodName("gc-1", "merge/GoodreadsCloneMobile-revert-update", testRun.StepRunID)
	if got != "gc-1-merge-goodreadsclonemobile-revert-update-00000003" {
		t.Errorf("stepPodName = %q", got)
	}
}

// M5.2 (D77): read-only steps (reviewers, the refiner) request less CPU than
// coding steps; both keep the same limits.
func TestAgentPodSpecCPURequestByStep(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour, WorkspaceSize: resource.MustParse("1Gi"),
		Limits:     corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("3Gi")},
		CPURequest: resource.MustParse("500m"), ReviewerCPURequest: resource.MustParse("250m"),
	}}
	for name, tt := range map[string]struct {
		step *AgentStep
		want string
	}{
		"coding step": {&AgentStep{StepID: "implement"}, "500m"},
		"reviewer":    {&AgentStep{StepID: "review", Contract: "review-verdict"}, "250m"},
		"M2 run":      {nil, "500m"},
	} {
		t.Run(name, func(t *testing.T) {
			run := testRun
			run.Step = tt.step
			pod, err := a.agentPodSpec(testInput, run, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := pod.Spec.Containers[0].Resources
			if got := r.Requests.Cpu().String(); got != tt.want {
				t.Errorf("cpu request = %s, want %s", got, tt.want)
			}
			if r.Limits.Cpu().String() != "2" || r.Requests.Memory().String() != "3Gi" {
				t.Errorf("limits %v, requests %v: want cpu limit 2 and memory requested at its limit", r.Limits, r.Requests)
			}
		})
	}
}

// M5.2 (D80): the agent's proxy URL carries the project's egress token.
func TestAgentPodSpecCarriesTheEgressToken(t *testing.T) {
	s := egressSigner(t)
	a := &Activities{Egress: s, Log: quietLog(), Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour, WorkspaceSize: resource.MustParse("1Gi"),
		Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
	}}
	in := testInput
	in.EgressAllow = []string{"nodejs.org"}
	pod, err := a.agentPodSpec(in, testRun, nil)
	if err != nil {
		t.Fatal(err)
	}
	var proxy string
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "HTTPS_PROXY" {
			proxy = e.Value
		}
	}
	if g, ok := egressGrant(t, s, proxy); !ok || g.Hosts[0] != "nodejs.org" {
		t.Errorf("HTTPS_PROXY = %q, want the project's egress token", proxy)
	}
}

// D100, D101: agent pods go to the nodes the deployment names, e.g. the agent
// pool, and tolerate its taint.
func TestAgentPodSpecNodeSelector(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour,
		Limits:              corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		WorkspaceSize:       resource.MustParse("1Gi"),
		NodeSelector:        map[string]string{"k8s.scaleway.com/pool-name": "frankie-agents"},
		Tolerations:         []corev1.Toleration{{Key: "frankie.dev/agents", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}},
		GuestMemoryHeadroom: resource.MustParse("512Mi"),
	}}
	pod, err := a.agentPodSpec(testInput, testRun, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" {
		t.Errorf("node selector = %v", pod.Spec.NodeSelector)
	}
	if len(pod.Spec.Tolerations) != 1 || pod.Spec.Tolerations[0].Key != "frankie.dev/agents" {
		t.Errorf("tolerations = %v", pod.Spec.Tolerations)
	}
	if pod.Spec.Resources == nil || pod.Spec.Resources.Limits.Memory().Cmp(resource.MustParse("1536Mi")) != 0 { // D103
		t.Errorf("pod resources = %v", pod.Spec.Resources)
	}
}

// D104: a read-only step's pod gets the reviewer memory limit, with the guest
// headroom on top (D103); a coder's pod keeps the agent limit.
func TestAgentPodSpecReviewerMemory(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour, SessionTimeout: time.Hour,
		Limits:              corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
		WorkspaceSize:       resource.MustParse("1Gi"),
		ReviewerMemory:      resource.MustParse("2Gi"),
		GuestMemoryHeadroom: resource.MustParse("512Mi"),
	}}
	reviewer := testRun
	reviewer.Step = &AgentStep{StepID: "code-reviewer", Contract: "review-verdict", AllowedTools: []string{"read"}}
	pod, err := a.agentPodSpec(testInput, reviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Spec.Containers[0].Resources.Limits.Memory(); got.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("reviewer memory = %s, want 2Gi", got)
	}
	if got := pod.Spec.Resources.Limits.Memory(); got.Cmp(resource.MustParse("2560Mi")) != 0 {
		t.Errorf("reviewer pod-level memory = %s, want 2560Mi", got)
	}
	if got := a.Agent.Limits.Memory(); got.Cmp(resource.MustParse("4Gi")) != 0 {
		t.Errorf("the agent limits were changed: %s", got)
	}

	coder := testRun
	coder.Step = &AgentStep{StepID: "implement"}
	if pod, err = a.agentPodSpec(testInput, coder, nil); err != nil {
		t.Fatal(err)
	}
	if got := pod.Spec.Containers[0].Resources.Limits.Memory(); got.Cmp(resource.MustParse("4Gi")) != 0 {
		t.Errorf("coder memory = %s, want 4Gi", got)
	}
}

// A step canceled while its pod starts (a person decided the gate before the
// release agent's advice session got its pod) leaves no pod behind.
func TestAwaitAgentPodDeletesThePodWhenCanceled(t *testing.T) {
	pending := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "advice", Namespace: "frankie-agents"}, Status: corev1.PodStatus{Phase: corev1.PodPending}}
	kube := fake.NewClientset(pending)
	a := &Activities{Kube: kube, Agent: AgentConfig{Namespace: "frankie-agents"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.awaitAgentPod(ctx, "advice", testRun.StepRunID, "release-agent"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, err := kube.CoreV1().Pods("frankie-agents").Get(t.Context(), "advice", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod still there after cancel: %v", err)
	}
}

// M21 (D275): when the agent pod is ready, its step records its role and the
// pod's own times: created, scheduled and ready.
func TestAwaitAgentPodRecordsRoleAndStartupTimes_M21(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog(), Agent: AgentConfig{Namespace: "frankie-agents"}}
	run := startedRun(t, a, in)
	val, err := activityEnv(a).ExecuteActivity(a.StartStep, StepStart{RunID: run.RunID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	var stepID string
	if err := val.Get(&stepID); err != nil {
		t.Fatal(err)
	}

	created := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	at := func(s int) metav1.Time { return metav1.NewTime(created.Add(time.Duration(s) * time.Second)) }
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "gc-1-implement-aaaaaaaa", Namespace: "frankie-agents", CreationTimestamp: at(0)},
		Spec:       corev1.PodSpec{NodeName: "agent-node-3"},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, PodIP: "10.0.0.7",
			ContainerStatuses: []corev1.ContainerStatus{{Name: "agent", Ready: true}},
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: at(3)},
				{Type: corev1.PodInitialized, Status: corev1.ConditionTrue, LastTransitionTime: at(5)},
				{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: at(44)},
			},
		},
	}
	a.Kube = fake.NewClientset(pod)

	got, err := a.awaitAgentPod(t.Context(), pod.Name, stepID, "coder")
	if err != nil || got.IP != "10.0.0.7" {
		t.Fatalf("awaitAgentPod = %+v, %v", got, err)
	}
	step, err := st.GetStepRun(t.Context(), uuid.MustParse(stepID))
	if err != nil {
		t.Fatal(err)
	}
	if step.Role != "coder" || step.PodName != pod.Name || step.Status != domain.ExecRunning {
		t.Errorf("role %q pod %q status %s", step.Role, step.PodName, step.Status)
	}
	s := step.Startup
	if s.PodCreatedAt == nil || !s.PodCreatedAt.Equal(created) || s.PodScheduledAt == nil || !s.PodScheduledAt.Equal(created.Add(3*time.Second)) ||
		s.PodReadyAt == nil || !s.PodReadyAt.Equal(created.Add(44*time.Second)) || s.FirstOutputAt != nil {
		t.Errorf("startup = %+v", s)
	}
	// The node the pod landed on is recorded (D277).
	dr, err := st.GetRun(t.Context(), step.RunID)
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.GetIssue(t.Context(), dr.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := st.ListAgentStepMetrics(t.Context(), is.ProjectID, created.Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(ms) == 0 || ms[0].Node != "agent-node-3" {
		t.Errorf("metrics = %+v, %v; want node agent-node-3", ms, err)
	}
}

// A pod that shows no conditions (a fake, or one read before the kubelet
// reported) leaves those times unrecorded without failing the step.
func TestPodStartupTimesWithoutConditions_M21(t *testing.T) {
	created, scheduled, ready := podStartupTimes(&corev1.Pod{})
	if created != nil || scheduled != nil || ready != nil {
		t.Errorf("times = %v %v %v, want none", created, scheduled, ready)
	}
}

func TestStepRole_M21(t *testing.T) {
	for name, tt := range map[string]struct {
		run  StartRunResult
		want string
	}{
		"definition step": {StartRunResult{Step: &AgentStep{Role: "reviewer"}}, "reviewer"},
		"verify run":      {StartRunResult{VerifyRunID: "v"}, "verifier"},
		"release agent":   {StartRunResult{ReleaseID: "r"}, "release-agent"},
		"the M2 step":     {StartRunResult{}, ""},
	} {
		if got := stepRole(tt.run); got != tt.want {
			t.Errorf("%s: role = %q, want %q", name, got, tt.want)
		}
	}
}

// M21 (D276): a step whose role the project sized gets that size over the chart's
// for its pod type, a reviewer's included; a role with none keeps the pod type's.
func TestAgentPodSpecUsesTheRoleSize_M21(t *testing.T) {
	a := &Activities{Agent: AgentConfig{
		Namespace: "frankie-agents", RunnerImage: "img", RuntimeClass: "kata", ServiceAccount: "frankie-agent",
		EgressProxyURL: "http://proxy:3128", PodDeadline: time.Hour, WorkspaceSize: resource.MustParse("1Gi"),
		Limits:     corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("3Gi")},
		CPURequest: resource.MustParse("500m"), ReviewerCPURequest: resource.MustParse("250m"), ReviewerMemory: resource.MustParse("2Gi"),
	}}
	size := &sizing.Size{CPURequest: "300m", CPULimit: "1", Memory: "1536Mi"}
	for name, tt := range map[string]struct {
		step                         *AgentStep
		cpuRequest, cpuLimit, memory string
	}{
		"sized coder":           {&AgentStep{StepID: "implement", Role: "coder", Size: size}, "300m", "1", "1536Mi"},
		"sized reviewer":        {&AgentStep{StepID: "review", Role: "reviewer", Contract: "review-verdict", Size: size}, "300m", "1", "1536Mi"},
		"coder without a size":  {&AgentStep{StepID: "implement", Role: "coder"}, "500m", "2", "3Gi"},
		"reviewer without size": {&AgentStep{StepID: "review", Role: "reviewer", Contract: "review-verdict"}, "250m", "2", "2Gi"},
	} {
		t.Run(name, func(t *testing.T) {
			run := testRun
			run.Step = tt.step
			pod, err := a.agentPodSpec(testInput, run, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := pod.Spec.Containers[0].Resources
			if r.Requests.Cpu().String() != tt.cpuRequest || r.Limits.Cpu().String() != tt.cpuLimit ||
				r.Limits.Memory().String() != tt.memory || r.Requests.Memory().String() != tt.memory {
				t.Errorf("requests %v, limits %v; want cpu %s/%s, memory %s", r.Requests, r.Limits, tt.cpuRequest, tt.cpuLimit, tt.memory)
			}
		})
	}
	// The Verify session's pod keeps its own sizes: it has no workflow step.
	run := testRun
	run.VerifyRunID = "v1"
	run.Step = &AgentStep{Role: "verifier", Size: size}
	pod, err := a.agentPodSpec(testInput, run, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Spec.Containers[0].Resources.Limits.Memory().String(); got != "3Gi" {
		t.Errorf("verify pod memory = %s, want the chart's 3Gi", got)
	}
}
