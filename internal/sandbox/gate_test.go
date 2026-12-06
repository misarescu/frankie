package sandbox

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func gateSpec() GatePodSpec {
	return GatePodSpec{
		Name: "gc-1-checks-00000004", Namespace: "frankie-agents", Image: "localhost:30500/toolchains/o/r:tc-1",
		RuntimeClassName: "kata", ServiceAccountName: "frankie-agent",
		RunID: "run-1", StepRunID: "step-2", IssueKey: "gc-1",
		Limits:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("3Gi")},
		WorkspaceSize: resource.MustParse("10Gi"), Deadline: 30 * time.Minute,
		EgressProxyURL: "http://proxy:3128",
		CloneURL:       "http://frankie-controlplane.frankie.svc:8081/git/o/r.git", Token: "fgp1.secret.sig",
		Branch: "agent/gc-1/add-search", CommitSHA: "0123456789abcdef0123456789abcdef01234567",
		Commands: []string{"mise run lint", "mise run test"},
	}
}

func TestGatePod(t *testing.T) {
	pod, err := GatePod(gateSpec())
	if err != nil {
		t.Fatal(err)
	}
	spec := pod.Spec

	t.Run("runs the commands in order after a checkout of the exact commit", func(t *testing.T) {
		var names []string
		for _, c := range spec.InitContainers {
			names = append(names, c.Name)
		}
		if got := strings.Join(names, ","); got != "clone,check-0,check-1" {
			t.Fatalf("init containers = %s", got)
		}
		if c := spec.InitContainers[1]; strings.Join(c.Command, " ") != "/bin/sh -c mise run lint" || c.WorkingDir != GateRepoDir {
			t.Errorf("check-0 = %v in %s", c.Command, c.WorkingDir)
		}
		clone := spec.InitContainers[0]
		if !strings.Contains(clone.Command[2], `git checkout -q --detach "$GATE_SHA"`) || !strings.Contains(clone.Command[2], `test "$(git rev-parse HEAD)" = "$GATE_SHA"`) {
			t.Errorf("clone does not pin the commit:\n%s", clone.Command[2])
		}
		if !strings.Contains(clone.Command[2], "for attempt in 1 2 3 4 5") {
			t.Errorf("clone is not retried; a new pod's first connection can be refused while NetworkPolicies sync:\n%s", clone.Command[2])
		}
		if envValue(clone.Env, "GATE_SHA") != "0123456789abcdef0123456789abcdef01234567" {
			t.Errorf("GATE_SHA = %q", envValue(clone.Env, "GATE_SHA"))
		}
	})

	t.Run("only the clone container holds the git token", func(t *testing.T) {
		if v := envValue(spec.InitContainers[0].Env, "GIT_CONFIG_VALUE_0"); !strings.HasPrefix(v, "Authorization: Basic ") {
			t.Errorf("clone has no credential header: %q", v)
		}
		for _, c := range append(spec.InitContainers[1:], spec.Containers...) {
			for _, e := range c.Env {
				if strings.HasPrefix(e.Name, "GIT_CONFIG") || strings.Contains(e.Value, "Basic ") || strings.Contains(e.Value, "fgp1.") {
					t.Errorf("container %s carries a credential in %s", c.Name, e.Name)
				}
			}
		}
	})

	t.Run("sandboxed like an agent pod but labeled as a gate", func(t *testing.T) {
		if pod.Labels[RoleLabel] != RoleGate || pod.Labels[StepRunIDLabel] != "step-2" {
			t.Errorf("labels = %v", pod.Labels)
		}
		if pod.Annotations[SafeToEvictAnnotation] != "false" { // D99
			t.Errorf("an autoscaler may evict the gate: annotations = %v", pod.Annotations)
		}
		if *spec.RuntimeClassName != "kata" || *spec.AutomountServiceAccountToken || !*spec.SecurityContext.RunAsNonRoot ||
			spec.RestartPolicy != corev1.RestartPolicyNever || *spec.ActiveDeadlineSeconds != 1800 {
			t.Errorf("pod hardening missing: %+v", spec)
		}
		for _, c := range append(spec.InitContainers, spec.Containers...) {
			if *c.SecurityContext.AllowPrivilegeEscalation || c.SecurityContext.Capabilities.Drop[0] != "ALL" {
				t.Errorf("container %s is not locked down", c.Name)
			}
			if envValue(c.Env, "HTTPS_PROXY") == "" && c.Name != gateDoneContainer {
				t.Errorf("container %s bypasses the egress proxy", c.Name)
			}
		}
	})
}

func TestGatePodRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*GatePodSpec)
		want   string
	}{
		{"short sha", func(s *GatePodSpec) { s.CommitSHA = "abc123" }, "full SHA"},
		{"non-agent branch", func(s *GatePodSpec) { s.Branch = "main" }, "agent branch"},
		{"released, bad branch", func(s *GatePodSpec) { s.Released, s.Branch = true, "-x" }, "not a branch name"},
		{"released, dots", func(s *GatePodSpec) { s.Released, s.Branch = true, "a..b" }, "not a branch name"},
		{"released, spaces", func(s *GatePodSpec) { s.Released, s.Branch = true, "main; rm" }, "not a branch name"},
		{"no commands", func(s *GatePodSpec) { s.Commands = nil }, "at least one command"},
		{"blank command", func(s *GatePodSpec) { s.Commands = []string{" "} }, "command 0 is empty"},
		{"credentials in url", func(s *GatePodSpec) { s.CloneURL = "http://u:p@host/git/o/r.git" }, "without credentials"},
		{"no token", func(s *GatePodSpec) { s.Token = "" }, "token"},
		{"no proxy", func(s *GatePodSpec) { s.EgressProxyURL = "" }, "EgressProxyURL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := gateSpec()
			tt.mutate(&s)
			if _, err := GatePod(s); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func envValue(env []corev1.EnvVar, name string) string {
	for _, e := range env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

func TestGatePodEnvReachesEveryCommand(t *testing.T) {
	s := gateSpec()
	s.Env = map[string]string{"GOPROXY": "http://frankie-athens.frankie.svc:3000"}
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range pod.Spec.InitContainers {
		if envValue(c.Env, "GOPROXY") != "http://frankie-athens.frankie.svc:3000" {
			t.Errorf("container %s has no GOPROXY", c.Name)
		}
	}
}

// M5.2 (D77): gate pods are CPU-bound but need not reserve their whole limit.
func TestGatePodCPURequest(t *testing.T) {
	s := gateSpec()
	s.CPURequest = resource.MustParse("1")
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
		if got := c.Resources.Requests.Cpu().String(); got != "1" {
			t.Errorf("%s: cpu request = %s, want 1", c.Name, got)
		}
		if got := c.Resources.Requests.Memory().String(); got != "3Gi" {
			t.Errorf("%s: memory request = %s, want the 3Gi limit", c.Name, got)
		}
		if got := c.Resources.Limits.Cpu().String(); got != "2" {
			t.Errorf("%s: cpu limit = %s, want 2", c.Name, got)
		}
	}
	s.CPURequest = resource.MustParse("4")
	if _, err := GatePod(s); err == nil {
		t.Error("a cpu request above the limit was accepted")
	}
}

// D100: gate pods run where agent pods do.
func TestGatePodNodeSelector(t *testing.T) {
	s := gateSpec()
	s.NodeSelector = map[string]string{"k8s.scaleway.com/pool-name": "frankie-agents"}
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" {
		t.Errorf("node selector = %v", pod.Spec.NodeSelector)
	}
	s.NodeSelector = map[string]string{"pool": "not a value!"}
	if _, err := GatePod(s); err == nil {
		t.Error("a bad selector was accepted")
	}
}

// D101: gate pods tolerate what agent pods do.
func TestGatePodTolerations(t *testing.T) {
	s := gateSpec()
	s.Tolerations = []corev1.Toleration{agentPoolTaint}
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.Tolerations) != 1 || pod.Spec.Tolerations[0] != agentPoolTaint {
		t.Errorf("tolerations = %v", pod.Spec.Tolerations)
	}
	s.Tolerations = []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists, Value: "x"}}
	if _, err := GatePod(s); err == nil {
		t.Error("a bad toleration was accepted")
	}
}

// D103: gate pods get the same VM headroom as agent pods.
func TestGatePodGuestMemory(t *testing.T) {
	s := gateSpec()
	s.GuestMemoryHeadroom = resource.MustParse("512Mi")
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Spec.Resources.Requests.Memory(); got.Cmp(resource.MustParse("3584Mi")) != 0 {
		t.Errorf("pod memory = %s, want 3584Mi", got)
	}
}

// M7, D116: a released commit is checked out from the base branch.
func TestGatePodReleased(t *testing.T) {
	s := gateSpec()
	s.Released, s.Branch = true, "main"
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	// M7, D118: verification pods have their own role and NetworkPolicy.
	if got := pod.Labels[RoleLabel]; got != RoleVerify {
		t.Errorf("role = %q, want %q", got, RoleVerify)
	}
	if gate, _ := GatePod(gateSpec()); gate.Labels[RoleLabel] != RoleGate {
		t.Errorf("command gate role = %q, want %q", gate.Labels[RoleLabel], RoleGate)
	}
	for _, c := range pod.Spec.InitContainers {
		if c.Name == GateCloneContainer && envValue(c.Env, "GATE_BRANCH") != "main" {
			t.Errorf("clone branch = %q, want main", envValue(c.Env, "GATE_BRANCH"))
		}
	}
	for _, b := range []string{"release/2026.11", "m", "feature_x-1"} {
		s.Branch = b
		if _, err := GatePod(s); err != nil {
			t.Errorf("branch %q: %v", b, err)
		}
	}
}

// M7, D126: a preview's verification pod checks out the agent branch, yet has
// the verification role, which may reach the stages.
func TestGatePodVerifiesAPreview(t *testing.T) {
	s := gateSpec()
	s.Verification = true
	pod, err := GatePod(s)
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Labels[RoleLabel]; got != RoleVerify {
		t.Errorf("role = %q, want %q", got, RoleVerify)
	}
	for _, c := range pod.Spec.InitContainers {
		if c.Name == GateCloneContainer && envValue(c.Env, "GATE_BRANCH") != s.Branch {
			t.Errorf("clone branch = %q, want the agent branch %q", envValue(c.Env, "GATE_BRANCH"), s.Branch)
		}
	}
	// D158: a change request opened outside a run is verified on its own
	// branch, which is no agent branch; the token stays read-only.
	s.Branch = "docs/m12-implemented"
	if _, err := GatePod(s); err != nil {
		t.Errorf("a preview of a change request opened by hand: %v", err)
	}
	s.Branch = "a..b"
	if _, err := GatePod(s); err == nil {
		t.Error("a verification pod checks out a malformed branch name")
	}
	// A command gate still judges only what an agent pushed (invariant 2).
	s.Verification = false
	s.Branch = "docs/m12-implemented"
	if _, err := GatePod(s); err == nil {
		t.Error("a command gate pod checks out a non-agent branch")
	}
}

// M21 (D272): a benchmark gate also checks out the commit it compares with.
func TestGatePodBaseCommitM21(t *testing.T) {
	spec := gateSpec()
	spec.BaseSHA = "89abcdef0123456789abcdef0123456789abcdef"
	pod, err := GatePod(spec)
	if err != nil {
		t.Fatal(err)
	}
	clone := pod.Spec.InitContainers[0]
	if envValue(clone.Env, "GATE_BASE_SHA") != spec.BaseSHA {
		t.Errorf("GATE_BASE_SHA = %q", envValue(clone.Env, "GATE_BASE_SHA"))
	}
	if !strings.Contains(clone.Command[2], `git worktree add -q --detach `+GateBaseDir+` "$GATE_BASE_SHA"`) {
		t.Errorf("clone does not check out the base:\n%s", clone.Command[2])
	}
	// Without a base the variable is empty and the script adds no worktree.
	plain, err := GatePod(gateSpec())
	if err != nil {
		t.Fatal(err)
	}
	if v := envValue(plain.Spec.InitContainers[0].Env, "GATE_BASE_SHA"); v != "" {
		t.Errorf("GATE_BASE_SHA = %q without a base", v)
	}
	spec.BaseSHA = "main"
	if _, err := GatePod(spec); err == nil || !strings.Contains(err.Error(), "base commit") {
		t.Errorf("a base that is not a SHA: %v", err)
	}
}
