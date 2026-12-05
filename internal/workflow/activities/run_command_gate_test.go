package activities

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/worker"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/sandbox"
)

const pushedSHA = "89abcdef0123456789abcdef0123456789abcdef"

// finishGatePods makes every created gate pod end with the given exit codes for
// clone, check-0, check-1, ...; a nil entry means that container never ran.
func finishGatePods(kube *fake.Clientset, created *[]*corev1.Pod, exits ...*int32) {
	kube.PrependReactor("create", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		*created = append(*created, p.DeepCopy())
		phase := corev1.PodSucceeded
		for i, c := range p.Spec.InitContainers {
			s := corev1.ContainerStatus{Name: c.Name}
			if i < len(exits) && exits[i] != nil {
				s.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: *exits[i]}
				if *exits[i] != 0 {
					phase = corev1.PodFailed
				}
			}
			p.Status.InitContainerStatuses = append(p.Status.InitContainerStatuses, s)
		}
		p.Status.Phase = phase
		return false, p, nil
	})
}

func code(c int32) *int32 { return &c }

type gateFixture struct {
	a       *Activities
	signer  *gitproxy.Signer
	kube    *fake.Clientset
	created []*corev1.Pod
	in      IssueRunInput
	run     StartRunResult
	session SessionResult
}

func newGateFixture(t *testing.T, exits ...*int32) *gateFixture {
	t.Helper()
	return newGateFixtureWithFiles(t, map[string]string{}, exits...)
}

func newGateFixtureWithFiles(t *testing.T, files map[string]string, exits ...*int32) *gateFixture {
	t.Helper()
	st, in := readyIssue(t)
	signer, err := gitproxy.NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	f := &gateFixture{signer: signer, kube: fake.NewClientset(), in: in}
	finishGatePods(f.kube, &f.created, exits...)
	f.a = &Activities{
		Store: st, Kube: f.kube, Signer: signer, Log: quietLog(), GitHub: fakeRepo(t, files),
		Services: ServicesConfig{MaxPerPod: 1, Limits: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")}},
		Agent: AgentConfig{
			Namespace: "frankie-agents", RunnerImage: "ghcr.io/misarescu/frankie-runner:sha-abc", RuntimeClass: "kata",
			ServiceAccount: "frankie-agent", EgressProxyURL: "http://proxy:3128", GitProxyURL: "http://cp:8081",
			NodeSelector:        map[string]string{"k8s.scaleway.com/pool-name": "frankie-agents"},
			Tolerations:         []corev1.Toleration{{Key: "frankie.dev/agents", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}},
			GuestMemoryHeadroom: resource.MustParse("512Mi"),
		},
		Gate: GateConfig{
			Limits:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("3Gi")},
			WorkspaceSize: resource.MustParse("10Gi"), Deadline: 30 * time.Minute,
		},
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.StartRun, in)
	if err != nil {
		t.Fatal(err)
	}
	_ = v.Get(&f.run)
	// The agent says it succeeded and pushed.
	f.session = SessionResult{Status: "succeeded", Result: "All tests pass.", Branch: f.run.Branch, CommitSHA: pushedSHA, Pushed: true}
	return f
}

func (f *gateFixture) gate(t *testing.T) GateOutcome {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunCommandGate, f.in, f.run, f.session)
	if err != nil {
		t.Fatalf("RunCommandGate: %v", err)
	}
	var out GateOutcome
	if err := v.Get(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// M2 done-when (docs/spec/10): the agent claimed success, but the tests fail when
// the gate re-runs them from the pushed commit, so the gate fails.
func TestRunCommandGateFailsWhenTestsFailDespiteAgentClaim(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(1))
	out := f.gate(t)
	if out.Passed || out.Summary != "mise run test exited 1" {
		t.Fatalf("outcome = %+v", out)
	}

	stepID := uuid.MustParse(out.StepRunID)
	step, _ := f.a.Store.GetStepRun(t.Context(), stepID)
	if step.Status != domain.ExecFailed || step.Kind != domain.StepGate || step.CommitSHA != pushedSHA {
		t.Errorf("step = %+v", step)
	}
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	if len(results) != 1 || results[0].Verdict != domain.GateFail || results[0].Type != domain.GateCommand {
		t.Fatalf("results = %+v", results)
	}
	var d domain.CommandGateDetails
	_ = json.Unmarshal(results[0].Details, &d)
	if len(d.Commands) != 2 || *d.Commands[0].ExitCode != 0 || *d.Commands[1].ExitCode != 1 || d.Image != f.a.Agent.RunnerImage {
		t.Errorf("details = %+v", d)
	}
	if pods, _ := f.kube.CoreV1().Pods("frankie-agents").List(t.Context(), metav1.ListOptions{}); len(pods.Items) != 0 {
		t.Errorf("gate pod not deleted")
	}
}

func TestRunCommandGatePod(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(0))
	if out := f.gate(t); !out.Passed || out.Summary != "all checks passed" {
		t.Fatalf("outcome = %+v", out)
	}
	if len(f.created) != 1 {
		t.Fatalf("pods created = %d", len(f.created))
	}
	pod := f.created[0]
	if pod.Labels[sandbox.RoleLabel] != sandbox.RoleGate {
		t.Errorf("labels = %v", pod.Labels)
	}
	if pod.Spec.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" { // D100
		t.Errorf("node selector = %v", pod.Spec.NodeSelector)
	}
	if len(pod.Spec.Tolerations) != 1 || pod.Spec.Tolerations[0].Key != "frankie.dev/agents" { // D101
		t.Errorf("tolerations = %v", pod.Spec.Tolerations)
	}
	if pod.Spec.Resources == nil || pod.Spec.Resources.Limits.Memory().Cmp(resource.MustParse("3584Mi")) != 0 { // D103: the gate's 3Gi plus headroom
		t.Errorf("pod resources = %v", pod.Spec.Resources)
	}
	var cmds []string
	for _, c := range pod.Spec.InitContainers[1:] {
		cmds = append(cmds, c.Command[2])
	}
	if strings.Join(cmds, ",") != "mise run lint,mise run test" {
		t.Errorf("commands = %v", cmds)
	}

	// The token the clone container gets is read-only and bound to this gate step.
	var header string
	for _, e := range pod.Spec.InitContainers[0].Env {
		if e.Name == "GIT_CONFIG_VALUE_0" {
			header = e.Value
		}
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Authorization: Basic "))
	grant, err := f.signer.Verify(strings.TrimPrefix(string(raw), "x-token:"))
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if !grant.ReadOnly || grant.Repo != f.in.Repo || grant.IssueKey != f.in.IssueKey {
		t.Errorf("grant = %+v; want read-only for the issue", grant)
	}
}

func TestRunCommandGateFailures(t *testing.T) {
	tests := []struct {
		name  string
		exits []*int32
		want  string
	}{
		{"checkout failed", []*int32{code(128)}, "checking out the commit failed"},
		{"lint failed, so test never ran", []*int32{code(0), code(2)}, "mise run lint exited 2; mise run test did not run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newGateFixture(t, tt.exits...)
			out := f.gate(t)
			if out.Passed || !strings.HasPrefix(out.Summary, tt.want) {
				t.Errorf("outcome = %+v, want summary starting %q", out, tt.want)
			}
		})
	}
}

// A retry after the gate finished reports the recorded verdict without
// running the commands again.
func TestRunCommandGateRetryReusesTheResult(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(1))
	first := f.gate(t)
	second := f.gate(t)
	if second != first || len(f.created) != 1 {
		t.Errorf("second = %+v (first %+v), pods created = %d", second, first, len(f.created))
	}
}

// FR-SB-9: the services the pushed commit declares run next to the commands.
func TestRunCommandGateRunsDeclaredServices(t *testing.T) {
	f := newGateFixtureWithFiles(t, map[string]string{".factory/config.yaml": "services: [postgres:17]\n"}, code(0), code(0), code(0), code(0))
	if out := f.gate(t); !out.Passed {
		t.Fatalf("outcome = %+v", out)
	}
	var names []string
	for _, c := range f.created[0].Spec.InitContainers {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "svc-postgres,clone,check-0,check-1" {
		t.Errorf("init containers = %s", got)
	}
}

// A broken declaration in the agent's commit fails the gate without a pod.
func TestRunCommandGateFailsOnInvalidProjectConfig(t *testing.T) {
	f := newGateFixtureWithFiles(t, map[string]string{".factory/config.yaml": "services: [postgres:17, redis:7]\n"})
	out := f.gate(t)
	if out.Passed || !strings.Contains(out.Summary, "the platform allows 1") {
		t.Errorf("outcome = %+v", out)
	}
	if len(f.created) != 0 {
		t.Errorf("pods created = %d, want none", len(f.created))
	}
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	if len(results) != 1 || results[0].Verdict != domain.GateFail {
		t.Errorf("results = %+v", results)
	}
}

// Interpret's gate runs the definition's commands, under its step ID, and
// tells the agent what failed.
func TestRunGateUsesTheDefinition(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(3))
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "unit-tests", Kind: domain.StepGate, Attempt: 2})
	req := GateRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: "unit-tests", Commands: []string{"go vet ./...", "go test ./..."},
		Timeout: 10 * time.Minute, Branch: f.session.Branch, CommitSHA: pushedSHA}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, req)
	if err != nil {
		t.Fatal(err)
	}
	var out GateOutcome
	_ = v.Get(&out)
	if out.Passed || out.StepRunID != stepRunID || out.Summary != "go test ./... exited 3" {
		t.Fatalf("outcome = %+v", out)
	}
	if !strings.Contains(out.Feedback, "`go test ./...` exited 3") || strings.Contains(out.Feedback, "go vet") {
		t.Errorf("feedback = %q", out.Feedback)
	}
	if len(f.created) != 1 {
		t.Fatalf("pods = %d", len(f.created))
	}
	p := f.created[0]
	if !strings.Contains(p.Name, "-unit-tests-") || p.Spec.ActiveDeadlineSeconds == nil || *p.Spec.ActiveDeadlineSeconds != 600 {
		t.Errorf("pod %s deadline %v", p.Name, p.Spec.ActiveDeadlineSeconds)
	}
	var cmds []string
	for _, c := range p.Spec.InitContainers[1:] {
		cmds = append(cmds, strings.Join(c.Command, " "))
	}
	if joined := strings.Join(cmds, "|"); !strings.Contains(joined, "go vet ./...") || !strings.Contains(joined, "go test ./...") || strings.Contains(joined, "mise run") {
		t.Errorf("commands = %v", cmds)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(stepRunID))
	if step.Status != domain.ExecFailed || step.CommitSHA != pushedSHA || step.Attempt != 2 {
		t.Errorf("step = %+v", step)
	}
}

func TestFeedbackTail(t *testing.T) {
	long := strings.Repeat("noise line\n", 2000) + "--- FAIL: TestSearch\n"
	got := feedback(domain.CommandGateDetails{Commands: []domain.CommandResult{{Command: "mise run test", ExitCode: ptr(1), LogTail: long}}})
	if len(got) > feedbackTailBytes+200 || !strings.Contains(got, "--- FAIL: TestSearch") || !strings.HasPrefix(got, "`mise run test` exited 1") {
		t.Errorf("feedback is %d bytes:\n%.200s", len(got), got)
	}
	if feedback(domain.CommandGateDetails{Commands: []domain.CommandResult{{Command: "x", ExitCode: ptr(0)}}}) != "" {
		t.Error("a passed gate has feedback")
	}
}

// A commit that breaks its own dependency declaration fails its gate, with the
// reason as feedback, instead of erroring the run.
func TestRunCommandGateFailsOnABrokenDependencyDeclaration(t *testing.T) {
	f := newGateFixtureWithFiles(t, map[string]string{"mise.toml": "[tools]\n",
		".factory/config.yaml": "dependencies: {files: [requirements.txt], run: pip install -r requirements.txt}\n"})
	reg := memRegistry{}
	f.a.Toolchain = &images.Ensurer{Registry: reg, Builder: &memBuilder{reg: reg}, Digests: memDigests{}, PullHost: "localhost:30500"}
	out := f.gate(t)
	if out.Passed || !strings.Contains(out.Summary, "dependencies.files match no file") || len(f.created) != 0 {
		t.Fatalf("outcome = %+v, pods %d", out, len(f.created))
	}
}

// M5.2 (D80): the gate pod reaches the hosts the project's base branch adds,
// in every container that may download.
func TestRunCommandGateCarriesTheEgressToken(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(0))
	s := egressSigner(t)
	f.a.Egress = s
	f.in.EgressAllow = []string{"registry.npmjs.org"}
	if out := f.gate(t); !out.Passed {
		t.Fatalf("outcome = %+v", out)
	}
	pod := f.created[0]
	for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
		for _, e := range c.Env {
			if e.Name != "HTTPS_PROXY" {
				continue
			}
			if g, ok := egressGrant(t, s, e.Value); !ok || g.Hosts[0] != "registry.npmjs.org" {
				t.Errorf("%s: HTTPS_PROXY = %q, want the project's egress token", c.Name, e.Value)
			}
		}
	}
}

// M6 (D95): a gate that expects failure passes when the test fails on the
// commit, and sends the agent back when it passes.
func TestRunGateExpectingFailure(t *testing.T) {
	for _, tt := range []struct {
		exit    int32
		passed  bool
		summary string
	}{
		{1, true, "mise run test failed as expected (exit 1)"},
		{0, false, "every command passed, but this gate expects them to fail"},
	} {
		f := newGateFixture(t, code(0), code(tt.exit))
		stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "shows-bug", Kind: domain.StepGate, Attempt: 1})
		v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, GateRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: "shows-bug",
			Commands: []string{"mise run test"}, Branch: f.session.Branch, CommitSHA: pushedSHA, ExpectFail: true})
		if err != nil {
			t.Fatal(err)
		}
		var out GateOutcome
		_ = v.Get(&out)
		if out.Passed != tt.passed || out.Summary != tt.summary {
			t.Errorf("exit %d: outcome = %+v", tt.exit, out)
		}
		if !tt.passed && !strings.Contains(out.Feedback, "a test that shows it must fail") {
			t.Errorf("feedback = %q", out.Feedback)
		}
	}
}

// M15 (D175): a gate across repositories re-runs the commands in a pod for each
// changed repository, at that repository's commit, in that repository's own
// toolchain image (invariant 2), and records one verdict that names the
// repository that failed.
func TestRunGateAcrossRepositories(t *testing.T) {
	const mobileHead = "fedcba9876543210fedcba9876543210fedcba98"
	f := newGateFixtureWithFiles(t, nil)
	f.a.GitHub = fakeRepos(t, twoMemberFiles())
	reg := memRegistry{}
	b := &memBuilder{reg: reg}
	f.a.Toolchain = &images.Ensurer{Registry: reg, Builder: b, Digests: memDigests{}, PullHost: "localhost:30500"}
	f.in.Repos = []RepoRef{{FullName: repoWeb, BaseBranch: "main", Primary: true}, {FullName: repoMobile, BaseBranch: "develop"}}

	// Every pod's clone and first command pass; the mobile pod's second command fails.
	var pods []*corev1.Pod
	f.kube = fake.NewClientset() // without the fixture's reactor, which ends every pod the same way
	f.a.Kube = f.kube
	f.kube.PrependReactor("create", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		pods = append(pods, p.DeepCopy())
		mobile := strings.Contains(podCloneURL(p), "GoodreadsCloneMobile")
		p.Status.InitContainerStatuses = nil
		p.Status.Phase = corev1.PodSucceeded
		for i, c := range p.Spec.InitContainers {
			exit := int32(0)
			if mobile && i == 2 {
				exit, p.Status.Phase = 1, corev1.PodFailed
			}
			p.Status.InitContainerStatuses = append(p.Status.InitContainerStatuses,
				corev1.ContainerStatus{Name: c.Name, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit}}})
		}
		return false, p, nil
	})

	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "checks", Kind: domain.StepGate, Attempt: 1})
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, GateRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: "checks",
		Repos: []GateRepo{
			{Repo: repoWeb, BaseBranch: "main", Branch: f.run.Branch, CommitSHA: pushedSHA},
			{Repo: repoMobile, BaseBranch: "develop", Branch: f.run.Branch, CommitSHA: mobileHead},
		}})
	if err != nil {
		t.Fatal(err)
	}
	var out GateOutcome
	_ = v.Get(&out)
	if out.Passed || out.Summary != repoMobile+": mise run test exited 1" || !strings.Contains(out.Feedback, "In "+repoMobile+", `mise run test` exited 1") {
		t.Fatalf("outcome = %+v", out)
	}

	if len(pods) != 2 {
		t.Fatalf("%d gate pods, want one per repository", len(pods))
	}
	var images []string
	for _, p := range pods {
		images = append(images, p.Spec.Containers[0].Image)
		url := podCloneURL(p)
		switch {
		case strings.Contains(url, "GoodreadsCloneMobile"):
			if !strings.Contains(podCommit(p), mobileHead) {
				t.Errorf("mobile pod checks out %q, want %s", podCommit(p), mobileHead)
			}
		default:
			if !strings.Contains(podCommit(p), pushedSHA) {
				t.Errorf("primary pod checks out %q, want %s", podCommit(p), pushedSHA)
			}
		}
	}
	// The primary declares dependencies, the mobile repository only a toolchain: two images.
	if images[0] == images[1] || !strings.Contains(strings.Join(images, " "), "/dependencies/misarescu/goodreads-clone@") ||
		!strings.Contains(strings.Join(images, " "), "/toolchains/misarescu/goodreadsclonemobile@") {
		t.Errorf("gate images = %v, want each repository's own", images)
	}

	// One step, one verdict, the primary's commit; the details name each command's repository.
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	if len(results) != 1 || results[0].Verdict != domain.GateFail {
		t.Fatalf("results = %+v", results)
	}
	var d domain.CommandGateDetails
	_ = json.Unmarshal(results[0].Details, &d)
	if len(d.Commands) != 4 || d.Commands[0].Repo != repoWeb || d.Commands[3].Repo != repoMobile || len(d.Images) != 2 {
		t.Errorf("details = %+v", d)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(stepRunID))
	if step.CommitSHA != pushedSHA || step.Status != domain.ExecFailed {
		t.Errorf("step = %+v", step)
	}
	if left, _ := f.kube.CoreV1().Pods("frankie-agents").List(t.Context(), metav1.ListOptions{}); len(left.Items) != 0 {
		t.Errorf("%d gate pods not deleted", len(left.Items))
	}
}

// podCloneURL is the repository URL a gate pod clones.
func podCloneURL(p *corev1.Pod) string {
	for _, e := range p.Spec.InitContainers[0].Env {
		if e.Name == "GATE_URL" {
			return e.Value
		}
	}
	return ""
}

// podCommit is the commit a gate pod checks out.
func podCommit(p *corev1.Pod) string {
	for _, e := range p.Spec.InitContainers[0].Env {
		if e.Name == "GATE_SHA" {
			return e.Value
		}
	}
	return strings.Join(p.Spec.InitContainers[0].Command, " ")
}

// A gate across repositories passes only when every repository passes.
func TestRunGateAcrossRepositoriesPasses(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(0))
	f.in.Repos = []RepoRef{{FullName: f.in.Repo, BaseBranch: "main", Primary: true}, {FullName: repoMobile, BaseBranch: "develop"}}
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "checks", Kind: domain.StepGate, Attempt: 1})
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, GateRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: "checks",
		Repos: []GateRepo{{Repo: repoMobile, BaseBranch: "develop", Branch: f.run.Branch, CommitSHA: pushedSHA}}})
	if err != nil {
		t.Fatal(err)
	}
	var out GateOutcome
	_ = v.Get(&out)
	if !out.Passed || len(f.created) != 1 || !strings.Contains(podCloneURL(f.created[0]), "GoodreadsCloneMobile") {
		t.Errorf("outcome = %+v, pods %d: want one pod, for the one changed repository", out, len(f.created))
	}
}

// M15 (D175, invariant 2): a long step ID never makes two repositories share a
// gate pod, whose name is shortened from the end.
func TestRunGateAcrossRepositoriesWithALongStepID(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(0), code(0))
	f.in.Repos = []RepoRef{{FullName: f.in.Repo, BaseBranch: "main", Primary: true}, {FullName: repoMobile, BaseBranch: "develop"}}
	stepID := "verify-every-repository-of-the-issue-before-it-is-reviewed"
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: stepID, Kind: domain.StepGate, Attempt: 1})
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, GateRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: stepID,
		Repos: []GateRepo{
			{Repo: f.in.Repo, BaseBranch: "main", Branch: f.run.Branch, CommitSHA: pushedSHA},
			{Repo: repoMobile, BaseBranch: "develop", Branch: f.run.Branch, CommitSHA: pushedSHA},
		}})
	if err != nil {
		t.Fatal(err)
	}
	var out GateOutcome
	_ = v.Get(&out)
	if len(f.created) != 2 || f.created[0].Name == f.created[1].Name {
		names := []string{}
		for _, p := range f.created {
			names = append(names, p.Name)
		}
		t.Errorf("gate pods = %v, want one pod of its own for each repository", names)
	}
}

// M16 (D206): a batch cancels the gates of the candidates behind a red one, and
// nothing retries them, so a canceled gate deletes its pod.
func TestRunCommandGateCanceledDeletesItsPod(t *testing.T) {
	f := newGateFixture(t)
	// The pod never finishes: the gate waits for it until it is canceled.
	f.kube.PrependReactor("get", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: act.(k8stesting.GetAction).GetName()}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env := activityEnv(f.a)
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
	var once sync.Once
	env.SetOnActivityHeartbeatListener(func(*activity.Info, converter.EncodedValues) { once.Do(cancel) })
	if _, err := env.ExecuteActivity(f.a.RunCommandGate, f.in, f.run, f.session); err == nil {
		t.Fatal("the canceled gate succeeded")
	}
	pods, _ := f.kube.CoreV1().Pods("frankie-agents").List(t.Context(), metav1.ListOptions{})
	if len(pods.Items) != 0 {
		t.Errorf("%d gate pods left after the gate was canceled", len(pods.Items))
	}
}

// suiteGate runs a gate that selected suites and returns its outcome and recorded details.
func (f *gateFixture) suiteGate(t *testing.T, req GateRequest) (GateOutcome, domain.CommandGateDetails) {
	t.Helper()
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "checks", Kind: domain.StepGate, Attempt: 1})
	req.RunID, req.StepRunID, req.StepID = f.run.RunID, stepRunID, "checks"
	if req.Repos == nil {
		req.Branch, req.CommitSHA = f.run.Branch, pushedSHA
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunGate, f.in, req)
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	var out GateOutcome
	if err := v.Get(&out); err != nil {
		t.Fatal(err)
	}
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	var d domain.CommandGateDetails
	if err := json.Unmarshal(results[0].Details, &d); err != nil {
		t.Fatal(err)
	}
	return out, d
}

// M20 (D243): a gate that runs suites runs their commands in one pod, tags each
// command with its suite, records a verdict per suite (a skipped one too),
// names the failing suite to the coder and sets a commit status per suite.
func TestRunGateRunsSuites(t *testing.T) {
	f := newGateFixture(t, code(0), code(0), code(1))
	spy := &spyProvider{Provider: f.a.GitHub}
	f.a.GitHub, f.a.PublicURL = spy, "https://frankie.example"
	m := 15 * time.Minute
	out, d := f.suiteGate(t, GateRequest{Suites: []SuiteRun{
		{Name: "lint", Repo: f.in.Repo, Commands: []string{"mise run lint"}, Timeout: m},
		{Name: "test", Repo: f.in.Repo, Commands: []string{"mise run test"}, Timeout: m},
		{Name: "web", Repo: f.in.Repo, Commands: []string{"bun test"}, Skip: SkipNoMatchingPaths},
	}})
	if out.Passed || out.Summary != "test: mise run test exited 1" || !strings.Contains(out.Feedback, "suite `test`: `mise run test` exited 1") {
		t.Fatalf("outcome = %+v", out)
	}
	if len(f.created) != 1 || len(f.created[0].Spec.InitContainers) != 3 { // clone, lint, test: the skipped suite has no container
		t.Fatalf("pods = %+v", f.created)
	}
	if got := *f.created[0].Spec.ActiveDeadlineSeconds; got != int64((2 * m).Seconds()) {
		t.Errorf("pod deadline = %ds, want the suites' timeouts summed", got)
	}
	if len(d.Commands) != 2 || d.Commands[0].Suite != "lint" || d.Commands[1].Suite != "test" {
		t.Errorf("commands = %+v, want each tagged with its suite", d.Commands)
	}
	want := []domain.SuiteResult{{Name: "lint", Verdict: domain.SuitePassed},
		{Name: "test", Verdict: domain.SuiteFailed, Reason: "mise run test exited 1"},
		{Name: "web", Verdict: domain.SuiteSkipped, Reason: SkipNoMatchingPaths}}
	if !slices.Equal(d.Suites, want) {
		t.Errorf("suites = %+v", d.Suites)
	}
	got := spy.contexts()
	slices.Sort(got)
	if wantStatuses := []string{"frankie/lint=pending", "frankie/lint=success", "frankie/test=failure", "frankie/test=pending", "frankie/web=success"}; !slices.Equal(got, wantStatuses) {
		t.Errorf("statuses = %v", got)
	}
	for _, s := range spy.statuses {
		if s.SHA != pushedSHA || !strings.HasPrefix(s.URL, "https://frankie.example/runs/") {
			t.Errorf("status %+v: want the gate's commit and a link to the run", s)
		}
	}
}

// A gate whose every suite the change did not call for passes without a pod,
// and says so on each suite.
func TestRunGateWithEverySuiteSkippedPasses(t *testing.T) {
	f := newGateFixture(t)
	spy := &spyProvider{Provider: f.a.GitHub}
	f.a.GitHub = spy
	out, d := f.suiteGate(t, GateRequest{Suites: []SuiteRun{
		{Name: "backend", Repo: f.in.Repo, Commands: []string{"go test ./..."}, Skip: SkipNoMatchingPaths},
		{Name: "web", Repo: f.in.Repo, Commands: []string{"bun test"}, Skip: SkipNoMatchingPaths},
	}})
	if !out.Passed || !strings.Contains(out.Summary, "every suite was skipped") || len(f.created) != 0 {
		t.Fatalf("outcome = %+v, pods %d", out, len(f.created))
	}
	if len(d.Suites) != 2 || d.Suites[0].Verdict != domain.SuiteSkipped || d.Suites[1].Verdict != domain.SuiteSkipped || len(d.Commands) != 0 {
		t.Errorf("details = %+v", d)
	}
	got := spy.contexts()
	slices.Sort(got)
	if !slices.Equal(got, []string{"frankie/backend=success", "frankie/web=success"}) {
		t.Errorf("statuses = %v", got)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(out.StepRunID))
	if step.Status != domain.ExecSucceeded {
		t.Errorf("step = %+v", step)
	}
}

// The pod runs the services the suites name and no others.
func TestRunGateRunsOnlyTheServicesTheSuitesName(t *testing.T) {
	cfg := "services: [postgres:17]\n"
	for _, tt := range []struct {
		name     string
		services []string
		want     string
	}{
		{"none", []string{}, "clone,check-0"},
		{"named", []string{"postgres"}, "svc-postgres,clone,check-0"},
		{"all", nil, "svc-postgres,clone,check-0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newGateFixtureWithFiles(t, map[string]string{".factory/config.yaml": cfg}, code(0), code(0), code(0))
			out, _ := f.suiteGate(t, GateRequest{Suites: []SuiteRun{{Name: "unit", Repo: f.in.Repo, Commands: []string{"go test ./..."}, Services: tt.services}}})
			if !out.Passed {
				t.Fatalf("outcome = %+v", out)
			}
			var names []string
			for _, c := range f.created[0].Spec.InitContainers {
				names = append(names, c.Name)
			}
			if got := strings.Join(names, ","); got != tt.want {
				t.Errorf("init containers = %s, want %s", got, tt.want)
			}
		})
	}
}

// A commit that breaks its own configuration fails the gate, and each suite is
// reported as not run.
func TestRunGateReportsSuitesNotRunWhenTheGateCannotRun(t *testing.T) {
	f := newGateFixtureWithFiles(t, map[string]string{".factory/config.yaml": "services: [postgres:17, redis:7]\n"})
	spy := &spyProvider{Provider: f.a.GitHub}
	f.a.GitHub = spy
	out, d := f.suiteGate(t, GateRequest{Suites: []SuiteRun{{Name: "unit", Repo: f.in.Repo, Commands: []string{"go test ./..."}}}})
	if out.Passed || len(d.Suites) != 1 || d.Suites[0].Verdict != domain.SuiteNotRun || !strings.Contains(d.Suites[0].Reason, "the platform allows 1") {
		t.Fatalf("outcome %+v, suites %+v", out, d.Suites)
	}
	if got := spy.contexts(); !slices.Equal(got, []string{"frankie/unit=pending", "frankie/unit=failure"}) {
		t.Errorf("statuses = %v: a suite that did not run vouches for nothing", got)
	}
}

// Across repositories a suite runs only in its own: one pod per repository with
// something to run, and a status on each repository's commit.
func TestRunGateRunsSuitesAcrossRepositories(t *testing.T) {
	const mobileHead = "fedcba9876543210fedcba9876543210fedcba98"
	f := newGateFixture(t, code(0), code(0), code(0))
	spy := &spyProvider{Provider: f.a.GitHub}
	f.a.GitHub = spy
	f.in.Repos = []RepoRef{{FullName: f.in.Repo, BaseBranch: "main", Primary: true}, {FullName: repoMobile, BaseBranch: "develop"}}
	out, d := f.suiteGate(t, GateRequest{
		Repos: []GateRepo{
			{Repo: f.in.Repo, BaseBranch: "main", Branch: f.run.Branch, CommitSHA: pushedSHA},
			{Repo: repoMobile, BaseBranch: "develop", Branch: f.run.Branch, CommitSHA: mobileHead},
		},
		Suites: []SuiteRun{
			{Name: "api", Repo: f.in.Repo, Commands: []string{"go test ./..."}, Skip: SkipNoMatchingPaths},
			{Name: "mobile", Repo: repoMobile, Commands: []string{"yarn test"}},
		},
	})
	if !out.Passed || len(f.created) != 1 || !strings.Contains(podCloneURL(f.created[0]), "GoodreadsCloneMobile") {
		t.Fatalf("outcome %+v, pods %d: want one pod, in the repository with a suite to run", out, len(f.created))
	}
	if len(d.Commands) != 1 || d.Commands[0].Repo != repoMobile || d.Commands[0].Suite != "mobile" || len(d.Images) != 1 {
		t.Errorf("details = %+v", d)
	}
	var onWeb, onMobile []string
	for _, s := range spy.statuses {
		switch s.Repo {
		case f.in.Repo:
			onWeb = append(onWeb, s.Context+"@"+s.SHA[:7])
		case repoMobile:
			onMobile = append(onMobile, s.Context+"@"+s.SHA[:7])
		}
	}
	if !slices.Equal(onWeb, []string{"frankie/api@89abcde"}) || !slices.Equal(onMobile, []string{"frankie/mobile@fedcba9", "frankie/mobile@fedcba9"}) {
		t.Errorf("statuses: %v, %v", onWeb, onMobile)
	}
}

// M20 (D244): bug-fix's gate that must fail runs the suites tagged test. When
// the change touches none of their paths nothing ran, which shows nothing: the
// gate fails, saying so, and the reproducer gets feedback that is not "your test
// passed".
func TestRunGateExpectingFailureWithEverySuiteSkippedFails(t *testing.T) {
	f := newGateFixture(t)
	out, d := f.suiteGate(t, GateRequest{ExpectFail: true, Suites: []SuiteRun{
		{Name: "backend", Repo: f.in.Repo, Commands: []string{"go test ./..."}, Skip: SkipNoMatchingPaths},
	}})
	if out.Passed || len(f.created) != 0 {
		t.Fatalf("outcome = %+v, pods %d: a gate that expects a failure cannot pass on nothing", out, len(f.created))
	}
	if !strings.Contains(out.Summary, "touched no suite's paths") || !strings.Contains(out.Feedback, "touched no suite's paths") ||
		strings.Contains(out.Feedback, "passed on your commit") {
		t.Errorf("summary %q, feedback %q", out.Summary, out.Feedback)
	}
	if !d.ExpectFail || len(d.Suites) != 1 || d.Suites[0].Verdict != domain.SuiteSkipped {
		t.Errorf("details = %+v", d)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(out.StepRunID))
	if step.Status != domain.ExecFailed {
		t.Errorf("step is %s, want failed", step.Status)
	}
}

// With one of the suites run and failing, as the bug shows, the gate passes.
func TestRunGateExpectingFailurePassesWhenASuiteFails(t *testing.T) {
	f := newGateFixture(t, code(0), code(1))
	out, _ := f.suiteGate(t, GateRequest{ExpectFail: true, Suites: []SuiteRun{
		{Name: "backend", Repo: f.in.Repo, Commands: []string{"go test ./..."}},
		{Name: "web", Repo: f.in.Repo, Commands: []string{"bun test"}, Skip: SkipNoMatchingPaths},
	}})
	if !out.Passed || !strings.Contains(out.Summary, "failed as expected") {
		t.Errorf("outcome = %+v", out)
	}
}
