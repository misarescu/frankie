package sandbox

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RoleBranchUpdate labels the merge queue's branch update pods (D87). They
// reach only the git proxy, which the gate NetworkPolicy also allows, so they
// carry the gate role's network label.
const RoleBranchUpdate = RoleGate

// BranchUpdateContainer is the update pod's only container. Its exit code and
// termination message are the result (BranchUpdateExit*).
const BranchUpdateContainer = "update"

// Exit codes of the update container. Anything else is an error.
const (
	BranchUpdateExitDone     = 0 // updated and pushed, or already up to date
	BranchUpdateExitMoved    = 3 // the branch no longer points to the expected commit
	BranchUpdateExitConflict = 4 // the base cannot be merged or rebased cleanly
	BranchUpdateExitDiverged = 5 // sync: the base tip's tree is not the expected one (M16)
)

// BranchUpdateMode is how the branch takes in its base's new commits.
type BranchUpdateMode string

// Update modes: merge the base into the branch (for squash and merge-commit
// merges, where only the final tree matters, so a conflict is a real one), or
// rebase the branch onto it (for rebase merges, which keep its commits).
const (
	UpdateMerge  BranchUpdateMode = "merge"
	UpdateRebase BranchUpdateMode = "rebase"
)

// BranchUpdateOp is what the update does with the branch (M16).
type BranchUpdateOp string

// Update operations. The default takes the base in by merge or rebase per the
// BranchUpdateMode. Reset points the branch at its start commit. Sync records
// a base tip whose tree is the expected one as merged, keeping the branch's
// tree (the merge queue's squash batches, M16).
const (
	OpUpdate BranchUpdateOp = ""
	OpReset  BranchUpdateOp = "reset"
	OpSync   BranchUpdateOp = "sync"
)

// branchUpdateScript brings the agent branch up to date with its base branch
// and pushes it only if the branch still points to the commit the queue
// expects (a lease). It runs only git, and reports through the termination
// message:
//
//	uptodate <head> <base>
//	updated <new head> <base>
//	moved <head>
//	conflict <base> <file>...
//	diverged <base>
//
// M16: UPDATE_START (default UPDATE_HEAD) is the commit the work builds on, an
// ancestor of the branch head, while UPDATE_HEAD stays the lease. UPDATE_OP
// "reset" pushes the start commit as the branch; "sync" merges the base tip
// with the ours strategy when its tree equals UPDATE_EXPECT's.
const branchUpdateScript = `set -eu
dir=${UPDATE_DIR:-/workspace/repo}
report() { printf '%s' "$1" > "${UPDATE_REPORT:-/dev/termination-log}"; }
for attempt in 1 2 3 4 5; do
  rm -rf "$dir"
  git clone -q --no-tags --single-branch --branch "$UPDATE_BRANCH" -- "$UPDATE_URL" "$dir" && break
  [ "$attempt" = 5 ] && exit 1
  sleep "$attempt"
done
cd "$dir"
head=$(git rev-parse HEAD)
if [ "$head" != "$UPDATE_HEAD" ]; then report "moved $head"; exit 3; fi
start=${UPDATE_START:-$UPDATE_HEAD}
if [ "$start" != "$head" ]; then git checkout -q --detach "$start"; fi
git fetch -q --no-tags origin "+refs/heads/$UPDATE_BASE:refs/remotes/origin/$UPDATE_BASE"
base=$(git rev-parse "refs/remotes/origin/$UPDATE_BASE")
push() {
  git push -q --force-with-lease="refs/heads/$UPDATE_BRANCH:$UPDATE_HEAD" origin "HEAD:refs/heads/$UPDATE_BRANCH"
  report "updated $(git rev-parse HEAD) $base"; exit 0
}
if [ "${UPDATE_OP:-}" = reset ]; then push; fi
if git merge-base --is-ancestor "$base" HEAD; then
  if [ "$start" = "$head" ]; then report "uptodate $head $base"; exit 0; fi
  push
fi
if [ "${UPDATE_OP:-}" = sync ]; then
  if [ "$(git rev-parse "$base^{tree}")" != "$(git rev-parse "$UPDATE_EXPECT^{tree}")" ]; then report "diverged $base"; exit 5; fi
  git merge -q --no-ff -s ours --no-edit -m "Merge $UPDATE_BASE into $UPDATE_BRANCH" "$base"
  push
fi
if [ "$UPDATE_MODE" = rebase ]; then
  if ! git rebase -q "$base"; then
    files=$(git diff --name-only --diff-filter=U | head -n 50 | tr '\n' ' ')
    git rebase --abort || true
    report "conflict $base $files"; exit 4
  fi
else
  if ! git merge -q --no-edit -m "Merge $UPDATE_BASE into $UPDATE_BRANCH" "$base"; then
    files=$(git diff --name-only --diff-filter=U | head -n 50 | tr '\n' ' ')
    git merge --abort || true
    report "conflict $base $files"; exit 4
  fi
fi
push
`

// GitPodSpec is what the pods that run only git for the merge queue share
// (D87, D179): where they run, how big they are and how they reach the git
// proxy of their repository.
type GitPodSpec struct {
	Name               string
	Namespace          string
	Image              string // any image with git: the platform base image
	RuntimeClassName   string
	ServiceAccountName string
	RunID              string
	StepRunID          string
	IssueKey           string
	Limits             corev1.ResourceList
	CPURequest         resource.Quantity
	WorkspaceSize      resource.Quantity
	Deadline           time.Duration
	EgressProxyURL     string // unused by git, which reaches only the git proxy (NO_PROXY)
	NoProxy            []string
	CloneURL           string // git proxy URL of the repo
	Token              string // git proxy token that may push the issue's branches
	AuthorName         string // committer of merge, rebased and revert commits
	AuthorEmail        string
	NodeSelector       map[string]string   // nodes it may run on (D100); empty means any
	Tolerations        []corev1.Toleration // taints it tolerates, e.g. the agent pool's (D101)
	// GuestMemoryHeadroom is VM memory beyond the containers' limits (D103).
	GuestMemoryHeadroom resource.Quantity
}

func (s GitPodSpec) validate() error {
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
	if s.AuthorName == "" || s.AuthorEmail == "" {
		errs = append(errs, errors.New("author name and email are required"))
	}
	return errors.Join(errs...)
}

// pod returns the pod that runs script in its one container, with env before
// the credential and author environment every git-only pod gets. It reaches
// only the git proxy, with no egress beyond it and no environment from the repo.
func (s GitPodSpec) pod(container, script string, env ...corev1.EnvVar) *corev1.Pod {
	limits := s.Limits.DeepCopy()
	limits[corev1.ResourceEphemeralStorage] = s.WorkspaceSize
	resources := corev1.ResourceRequirements{Limits: limits, Requests: requestsFor(limits, s.CPURequest)}
	cred := base64.StdEncoding.EncodeToString([]byte("x-token:" + s.Token))
	all := append(proxyEnv(s.EgressProxyURL, s.NoProxy), env...)
	all = append(all,
		corev1.EnvVar{Name: "GIT_AUTHOR_NAME", Value: s.AuthorName},
		corev1.EnvVar{Name: "GIT_AUTHOR_EMAIL", Value: s.AuthorEmail},
		corev1.EnvVar{Name: "GIT_COMMITTER_NAME", Value: s.AuthorName},
		corev1.EnvVar{Name: "GIT_COMMITTER_EMAIL", Value: s.AuthorEmail},
		corev1.EnvVar{Name: "GIT_TERMINAL_PROMPT", Value: "0"},
		corev1.EnvVar{Name: "GIT_CONFIG_NOSYSTEM", Value: "1"},
		corev1.EnvVar{Name: "GIT_CONFIG_COUNT", Value: "1"},
		corev1.EnvVar{Name: "GIT_CONFIG_KEY_0", Value: "http." + s.CloneURL + ".extraHeader"},
		corev1.EnvVar{Name: "GIT_CONFIG_VALUE_0", Value: "Authorization: Basic " + cred},
	)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        s.Name,
			Namespace:   s.Namespace,
			Annotations: noEvict(),
			Labels: map[string]string{
				RoleLabel:      RoleBranchUpdate,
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
			Containers: []corev1.Container{{
				Name: container, Image: s.Image, Command: []string{"/bin/sh", "-c", script},
				Env: all, Resources: resources, SecurityContext: containerSecurity(),
				VolumeMounts:             []corev1.VolumeMount{{Name: "workspace", MountPath: "/workspace"}},
				TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			}},
			Volumes: []corev1.Volume{{
				Name:         "workspace",
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: ptrTo(s.WorkspaceSize)}},
			}},
		},
	}
}

// isBranchName reports whether s is safe to pass to git as a branch name.
func isBranchName(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\n:~^?*[\\") && !strings.HasPrefix(s, "-")
}

// BranchUpdatePodSpec describes one branch update pod (D87).
type BranchUpdatePodSpec struct {
	GitPodSpec
	Branch     string // the agent branch
	HeadSHA    string // the commit the branch must still point to
	BaseBranch string
	Mode       BranchUpdateMode
	// M16: Start is the commit to build on (an ancestor of the branch head;
	// empty: HeadSHA), Op what to do, Expect the commit whose tree a sync needs
	// the base tip to have.
	Start  string
	Op     BranchUpdateOp
	Expect string
}

func (s BranchUpdatePodSpec) validate() error {
	errs := []error{s.GitPodSpec.validate()}
	if !strings.HasPrefix(s.Branch, "agent/") {
		errs = append(errs, fmt.Errorf("branch %q is not an agent branch", s.Branch))
	}
	if !shaRE.MatchString(s.HeadSHA) {
		errs = append(errs, fmt.Errorf("head %q is not a full SHA", s.HeadSHA))
	}
	if !isBranchName(s.BaseBranch) {
		errs = append(errs, fmt.Errorf("base branch %q is not a branch name", s.BaseBranch))
	}
	if s.Mode != UpdateMerge && s.Mode != UpdateRebase {
		errs = append(errs, fmt.Errorf("update mode %q is not merge or rebase", s.Mode))
	}
	if s.Start != "" && !shaRE.MatchString(s.Start) {
		errs = append(errs, fmt.Errorf("start %q is not a full SHA", s.Start))
	}
	switch s.Op {
	case OpUpdate, OpReset:
		if s.Op == OpReset && s.Start == "" {
			errs = append(errs, errors.New("reset needs a start commit"))
		}
		if s.Expect != "" {
			errs = append(errs, errors.New("expect is only for sync"))
		}
	case OpSync:
		if !shaRE.MatchString(s.Expect) {
			errs = append(errs, fmt.Errorf("sync needs an expected commit, got %q", s.Expect))
		}
	default:
		errs = append(errs, fmt.Errorf("update op %q is not reset or sync", s.Op))
	}
	return errors.Join(errs...)
}

// BranchUpdatePod returns the pod that brings an agent branch up to date with
// its base branch for the merge queue (D87): it clones the branch through the
// git proxy, merges or rebases the base in and pushes with a lease on the
// commit the queue expects. It runs only git, with no egress beyond the git
// proxy and no environment from the repo.
func BranchUpdatePod(s BranchUpdatePodSpec) (*corev1.Pod, error) {
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return s.pod(BranchUpdateContainer, branchUpdateScript,
		corev1.EnvVar{Name: "UPDATE_URL", Value: s.CloneURL},
		corev1.EnvVar{Name: "UPDATE_BRANCH", Value: s.Branch},
		corev1.EnvVar{Name: "UPDATE_HEAD", Value: s.HeadSHA},
		corev1.EnvVar{Name: "UPDATE_BASE", Value: s.BaseBranch},
		corev1.EnvVar{Name: "UPDATE_MODE", Value: string(s.Mode)},
		corev1.EnvVar{Name: "UPDATE_START", Value: s.Start},
		corev1.EnvVar{Name: "UPDATE_OP", Value: string(s.Op)},
		corev1.EnvVar{Name: "UPDATE_EXPECT", Value: s.Expect},
	), nil
}

// BranchUpdate is what an update pod reported.
type BranchUpdate struct {
	Outcome   string // uptodate, updated, moved, conflict or diverged
	HeadSHA   string // the branch's head after the update (or the moved head)
	BaseSHA   string // the base commit the branch now contains
	Conflicts []string
}

// ParseBranchUpdate reads the update container's exit code and termination
// message. The message comes from a pod that ran git on the agent's branch,
// so a caller checks a reported head against the provider before trusting it.
func ParseBranchUpdate(exitCode int32, message string) (BranchUpdate, error) {
	f := strings.Fields(message)
	bad := fmt.Errorf("branch update: exit %d with report %q", exitCode, message)
	switch {
	case exitCode == BranchUpdateExitDone && len(f) == 3 && (f[0] == "uptodate" || f[0] == "updated") && shaRE.MatchString(f[1]) && shaRE.MatchString(f[2]):
		return BranchUpdate{Outcome: f[0], HeadSHA: f[1], BaseSHA: f[2]}, nil
	case exitCode == BranchUpdateExitMoved && len(f) == 2 && f[0] == "moved" && shaRE.MatchString(f[1]):
		return BranchUpdate{Outcome: "moved", HeadSHA: f[1]}, nil
	case exitCode == BranchUpdateExitConflict && len(f) >= 2 && f[0] == "conflict" && shaRE.MatchString(f[1]):
		return BranchUpdate{Outcome: "conflict", BaseSHA: f[1], Conflicts: f[2:]}, nil
	case exitCode == BranchUpdateExitDiverged && len(f) == 2 && f[0] == "diverged" && shaRE.MatchString(f[1]):
		return BranchUpdate{Outcome: "diverged", BaseSHA: f[1]}, nil
	}
	return BranchUpdate{}, bad
}
