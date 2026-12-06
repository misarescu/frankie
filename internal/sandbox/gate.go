package sandbox

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// RoleGate labels command gate pods; their NetworkPolicy differs from agents'
// (no LLM gateway).
const RoleGate = "gate"

// RoleVerify labels release verification pods (GatePodSpec.Released, D116):
// their NetworkPolicy is a gate's plus the stages the deployment lists (D118),
// which no agent or command gate reaches.
const RoleVerify = "verify"

// Container names in a gate pod. Commands run as init containers in order, so
// each one's exit code is recorded by the kubelet in the pod status and cannot
// be forged by what the checked code prints (invariant 2).
const (
	GateCloneContainer = "clone"
	gateDoneContainer  = "done"
)

// GateCommandContainer is the name of the container running command i.
func GateCommandContainer(i int) string { return fmt.Sprintf("check-%d", i) }

// GateRepoDir is where the gate pod checks out the commit.
const GateRepoDir = "/workspace/repo"

// GateBaseDir is where a gate pod with a base commit (GatePodSpec.BaseSHA)
// checks it out, as a worktree of the clone (M21, D272).
const GateBaseDir = "/workspace/base"

// cloneScript checks out exactly the commit under test. It is the only
// container holding the git proxy token, and it runs only git.
//
// The clone is the pod's first connection, made as soon as the pod starts, and
// the node's NetworkPolicy controller rejects a new pod's traffic until it has
// installed the pod's rules (measured on the homelab: the first connection is
// refused within 3 ms, the next one 60 ms later succeeds). So the clone is
// retried; anything that keeps failing still fails the gate.
const cloneScript = `set -eu
for attempt in 1 2 3 4 5; do
  rm -rf ` + GateRepoDir + `
  git clone --no-tags --single-branch --branch "$GATE_BRANCH" -- "$GATE_URL" ` + GateRepoDir + ` && break
  [ "$attempt" = 5 ] && exit 1
  sleep "$attempt"
done
cd ` + GateRepoDir + `
git checkout -q --detach "$GATE_SHA"
test "$(git rev-parse HEAD)" = "$GATE_SHA"
if [ -n "${GATE_BASE_SHA:-}" ]; then
  git cat-file -e "$GATE_BASE_SHA^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$GATE_BASE_SHA"
  git worktree add -q --detach ` + GateBaseDir + ` "$GATE_BASE_SHA"
fi
`

var (
	shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// branchRE is a plain branch name: no leading dash or slash, nothing a
	// shell or git would read as more than a name.
	branchRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*[A-Za-z0-9_]$|^[A-Za-z0-9_]$`)
)

// GatePodSpec describes one command gate pod (FR-SB-1, docs/spec/03).
type GatePodSpec struct {
	Name               string
	Namespace          string
	Image              string // the toolchain image of the commit under test
	RuntimeClassName   string
	ServiceAccountName string
	RunID              string
	StepRunID          string
	IssueKey           string
	Limits             corev1.ResourceList
	CPURequest         resource.Quantity // zero means the CPU limit (D77)
	WorkspaceSize      resource.Quantity
	Deadline           time.Duration
	EgressProxyURL     string
	NoProxy            []string
	CloneURL           string // git proxy URL of the repo
	Token              string // read-only git proxy token (D33)
	// Branch holds the commit: an agent branch for a command gate; for a
	// verification pod, any branch, since its token is read-only (D158: a
	// change request opened outside a run is on its own branch).
	Branch string
	// Released: the commit is a release on the repo's base branch, so Branch
	// is that branch rather than an agent branch (release verification, D116).
	// The token stays read-only.
	Released bool
	// Verification: the pod verifies a deployment, so it is labeled
	// RoleVerify and may reach the stages (D118): a release's (Released) or a
	// change request's preview (D126, D158).
	Verification bool
	CommitSHA    string // the commit under test
	// BaseSHA, when set, is also checked out, in GateBaseDir, for a gate that
	// compares the commit under test with it (M21, D272).
	BaseSHA      string
	Commands     []string
	Services     []Service           // sidecars; their limits come out of Limits
	Env          map[string]string   // extra environment for every container, e.g. GOPROXY
	NodeSelector map[string]string   // nodes it may run on (D100); empty means any
	Tolerations  []corev1.Toleration // taints it tolerates, e.g. the agent pool's (D101)
	// GuestMemoryHeadroom is VM memory beyond the containers' limits (D103).
	GuestMemoryHeadroom resource.Quantity
}

func (s GatePodSpec) validate() error {
	base := PodSpec{
		Name: s.Name, Namespace: s.Namespace, Image: s.Image, RuntimeClassName: s.RuntimeClassName,
		ServiceAccountName: s.ServiceAccountName, RunID: s.RunID, StepRunID: s.StepRunID, IssueKey: s.IssueKey,
		Limits: s.Limits, CPURequest: s.CPURequest, WorkspaceSize: s.WorkspaceSize, Deadline: s.Deadline, EgressProxyURL: s.EgressProxyURL,
		NodeSelector: s.NodeSelector, Tolerations: s.Tolerations, GuestMemoryHeadroom: s.GuestMemoryHeadroom,
	}
	errs := []error{base.validate()}
	if u, err := url.Parse(s.CloneURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		errs = append(errs, fmt.Errorf("clone url %q must be an http(s) URL without credentials", s.CloneURL))
	}
	if s.Token == "" {
		errs = append(errs, errors.New("token is required"))
	}
	switch {
	case (s.Released || s.Verification) && (!branchRE.MatchString(s.Branch) || strings.Contains(s.Branch, "..")):
		errs = append(errs, fmt.Errorf("branch %q is not a branch name", s.Branch))
	case !s.Released && !s.Verification && !strings.HasPrefix(s.Branch, "agent/"):
		errs = append(errs, fmt.Errorf("branch %q is not an agent branch", s.Branch))
	}
	if !shaRE.MatchString(s.CommitSHA) {
		errs = append(errs, fmt.Errorf("commit %q is not a full SHA", s.CommitSHA))
	}
	if s.BaseSHA != "" && !shaRE.MatchString(s.BaseSHA) {
		errs = append(errs, fmt.Errorf("base commit %q is not a full SHA", s.BaseSHA))
	}
	if len(s.Commands) == 0 {
		errs = append(errs, errors.New("at least one command is required"))
	}
	for i, c := range s.Commands {
		if strings.TrimSpace(c) == "" {
			errs = append(errs, fmt.Errorf("command %d is empty", i))
		}
	}
	if msgs := validation.IsDNS1123Label(GateCommandContainer(len(s.Commands))); len(msgs) > 0 {
		errs = append(errs, fmt.Errorf("too many commands: %s", strings.Join(msgs, "; ")))
	}
	return errors.Join(errs...)
}

// GatePod returns the pod for a command gate: a fresh checkout of the pushed
// commit, then each command in order, all in the commit's toolchain image.
func GatePod(s GatePodSpec) (*corev1.Pod, error) {
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	limits, err := carve(s.Limits, s.Services)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	limits[corev1.ResourceEphemeralStorage] = s.WorkspaceSize
	sidecars, sidecarVolumes := serviceContainers(s.Services)
	resources := corev1.ResourceRequirements{Limits: limits, Requests: requestsFor(limits, s.CPURequest)}
	mounts := []corev1.VolumeMount{{Name: "workspace", MountPath: "/workspace"}}
	env := append(proxyEnv(s.EgressProxyURL, s.NoProxy),
		// Toolchain images trust /workspace too; repeated so the base image does.
		corev1.EnvVar{Name: "MISE_TRUSTED_CONFIG_PATHS", Value: "/workspace"},
		corev1.EnvVar{Name: "CI", Value: "true"},
	)
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		env = append(env, corev1.EnvVar{Name: k, Value: s.Env[k]})
	}

	cred := base64.StdEncoding.EncodeToString([]byte("x-token:" + s.Token))
	cloneEnv := append(append([]corev1.EnvVar{}, env...),
		corev1.EnvVar{Name: "GATE_URL", Value: s.CloneURL},
		corev1.EnvVar{Name: "GATE_BRANCH", Value: s.Branch},
		corev1.EnvVar{Name: "GATE_SHA", Value: s.CommitSHA},
		corev1.EnvVar{Name: "GATE_BASE_SHA", Value: s.BaseSHA},
		corev1.EnvVar{Name: "GIT_TERMINAL_PROMPT", Value: "0"},
		corev1.EnvVar{Name: "GIT_CONFIG_NOSYSTEM", Value: "1"},
		corev1.EnvVar{Name: "GIT_CONFIG_COUNT", Value: "1"},
		corev1.EnvVar{Name: "GIT_CONFIG_KEY_0", Value: "http." + s.CloneURL + ".extraHeader"},
		corev1.EnvVar{Name: "GIT_CONFIG_VALUE_0", Value: "Authorization: Basic " + cred},
	)
	// Services start first and stay up while the checkout and the commands run.
	inits := append(sidecars, corev1.Container{
		Name: GateCloneContainer, Image: s.Image, Command: []string{"/bin/sh", "-c", cloneScript},
		Env: cloneEnv, Resources: resources, SecurityContext: containerSecurity(), VolumeMounts: mounts,
	})
	for i, c := range s.Commands {
		inits = append(inits, corev1.Container{
			Name: GateCommandContainer(i), Image: s.Image, Command: []string{"/bin/sh", "-c", c}, WorkingDir: GateRepoDir,
			Env: env, Resources: resources, SecurityContext: containerSecurity(), VolumeMounts: mounts,
		})
	}

	role := RoleGate
	if s.Released || s.Verification {
		role = RoleVerify
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        s.Name,
			Namespace:   s.Namespace,
			Annotations: noEvict(),
			Labels: map[string]string{
				RoleLabel:      role,
				RunIDLabel:     s.RunID,
				StepRunIDLabel: s.StepRunID,
				IssueKeyLabel:  s.IssueKey,
			},
		},
		Spec: corev1.PodSpec{
			RuntimeClassName:             ptrTo(s.RuntimeClassName),
			ServiceAccountName:           s.ServiceAccountName,
			NodeSelector:                 s.NodeSelector,
			Tolerations:                  s.Tolerations,
			Resources:                    GuestMemory(*s.Limits.Memory(), s.GuestMemoryHeadroom),
			AutomountServiceAccountToken: ptrTo(false),
			EnableServiceLinks:           ptrTo(false),
			RestartPolicy:                corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:        ptrTo(int64(s.Deadline.Seconds())),
			SecurityContext:              podSecurity(),
			InitContainers:               inits,
			Containers: []corev1.Container{{
				Name: gateDoneContainer, Image: s.Image, Command: []string{"/bin/true"},
				Resources: resources, SecurityContext: containerSecurity(),
			}},
			Volumes: append([]corev1.Volume{{
				Name:         "workspace",
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: ptrTo(s.WorkspaceSize)}},
			}}, sidecarVolumes...),
		},
	}, nil
}
