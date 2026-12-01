package sandbox

import (
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// BranchRevertContainer is the revert pod's only container. Its exit code and
// termination message are the result (BranchRevertExit*).
const BranchRevertContainer = "revert"

// Exit codes of the revert container. Anything else is an error.
const (
	BranchRevertExitDone     = 0 // a revert commit was pushed on the new branch
	BranchRevertExitConflict = 4 // what came after the merge keeps it from being taken back out cleanly
	BranchRevertExitMissing  = 5 // the merge or its base commit is not in the base branch's history
	BranchRevertExitEmpty    = 6 // the base branch already holds the state before the merge
)

// branchRevertScript takes a merge back out of the base branch: it clones the
// base branch and commits, on top of its head, the inverse of everything the
// merge brought in (the change from the base commit it was merged onto to the
// merge commit, which is the same for a squash, a merge commit and a rebase),
// then pushes the commit as a new branch. A three-way merge of the head with
// the base commit, against the merge as the common ancestor, applies that
// inverse, so later changes to other lines stay. Without the base commit, a
// merge made by a person, the merge's first parent is taken for it, which holds
// for a squash and a merge commit. A branch of that name that already exists is
// adopted only when its commit is that inverse applied on a commit that holds
// the merge, as a try of this revert that was cut short left it; anything else
// is replaced. It runs only git and reports through the termination message:
//
//	reverted <new head> <base head>
//	conflict <base head> <file>...
//	missing <sha>
//	empty <base head>
const branchRevertScript = `set -eu
dir=${REVERT_DIR:-/workspace/repo}
report() { printf '%s' "$1" > "${REVERT_REPORT:-/dev/termination-log}"; }
for attempt in 1 2 3 4 5; do
  rm -rf "$dir"
  git clone -q --no-tags --single-branch --branch "$REVERT_BASE" -- "$REVERT_URL" "$dir" && break
  [ "$attempt" = 5 ] && exit 1
  sleep "$attempt"
done
cd "$dir"
tip=$(git rev-parse HEAD)
if ! git cat-file -e "$REVERT_MERGE^{commit}" 2>/dev/null; then report "missing $REVERT_MERGE"; exit 5; fi
before=${REVERT_BEFORE:-}
if [ -z "$before" ]; then before=$(git rev-parse "$REVERT_MERGE^1" 2>/dev/null) || { report "missing $REVERT_MERGE"; exit 5; }; fi
if ! git cat-file -e "$before^{commit}" 2>/dev/null; then report "missing $before"; exit 5; fi
prev=$(git ls-remote --heads origin "refs/heads/$REVERT_BRANCH" | cut -f1)
if [ -n "$prev" ]; then
  git fetch -q --no-tags origin "refs/heads/$REVERT_BRANCH"
  parent=$(git rev-parse "$prev^" 2>/dev/null || true)
  if [ -n "$parent" ] && git merge-base --is-ancestor "$REVERT_MERGE" "$parent" 2>/dev/null; then
    if want=$(git merge-tree --write-tree --merge-base="$REVERT_MERGE" "$parent" "$before" 2>/dev/null) &&
      [ "$(printf '%s\n' "$want" | head -n 1)" = "$(git rev-parse "$prev^{tree}")" ]; then
      report "reverted $prev $parent"; exit 0
    fi
  fi
fi
rc=0
out=$(git merge-tree --write-tree --name-only --merge-base="$REVERT_MERGE" "$tip" "$before" 2>/dev/null) || rc=$?
if [ "$rc" = 1 ]; then
  files=$(printf '%s\n' "$out" | sed '1d;/^$/,$d' | head -n 50 | tr '\n' ' ')
  report "conflict $tip $files"; exit 4
elif [ "$rc" != 0 ]; then
  exit 1
fi
tree=$(printf '%s\n' "$out" | head -n 1)
if [ "$tree" = "$(git rev-parse "$tip^{tree}")" ]; then report "empty $tip"; exit 6; fi
new=$(git commit-tree "$tree" -p "$tip" -m "$REVERT_MESSAGE")
git push -q --force-with-lease="refs/heads/$REVERT_BRANCH:$prev" origin "$new:refs/heads/$REVERT_BRANCH"
report "reverted $new $tip"
`

// BranchRevertPodSpec describes one pod that prepares the revert of a merge
// (D179).
type BranchRevertPodSpec struct {
	GitPodSpec
	Branch     string // the new agent branch the revert commit is pushed to
	BaseBranch string
	MergeSHA   string // the commit the merge made on the base branch
	BeforeSHA  string // the base commit the change was merged onto; empty: the merge's first parent
	Message    string // the revert commit's message
}

func (s BranchRevertPodSpec) validate() error {
	errs := []error{s.GitPodSpec.validate()}
	if !strings.HasPrefix(s.Branch, "agent/") || !isBranchName(s.Branch) {
		errs = append(errs, fmt.Errorf("branch %q is not an agent branch", s.Branch))
	}
	if !isBranchName(s.BaseBranch) {
		errs = append(errs, fmt.Errorf("base branch %q is not a branch name", s.BaseBranch))
	}
	if !shaRE.MatchString(s.MergeSHA) || (s.BeforeSHA != "" && !shaRE.MatchString(s.BeforeSHA)) {
		errs = append(errs, fmt.Errorf("merge %q and base %q must be full SHAs", s.MergeSHA, s.BeforeSHA))
	}
	if s.Message == "" || strings.ContainsRune(s.Message, 0) {
		errs = append(errs, errors.New("a revert needs a message"))
	}
	return errors.Join(errs...)
}

// BranchRevertPod returns the pod that commits the revert of a merge on top of
// the base branch for a change set that failed after earlier members merged
// (D179), and pushes it to a new agent branch the queue then takes like any
// other change request. It runs only git, through the git proxy.
func BranchRevertPod(s BranchRevertPodSpec) (*corev1.Pod, error) {
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return s.pod(BranchRevertContainer, branchRevertScript,
		corev1.EnvVar{Name: "REVERT_URL", Value: s.CloneURL},
		corev1.EnvVar{Name: "REVERT_BRANCH", Value: s.Branch},
		corev1.EnvVar{Name: "REVERT_BASE", Value: s.BaseBranch},
		corev1.EnvVar{Name: "REVERT_MERGE", Value: s.MergeSHA},
		corev1.EnvVar{Name: "REVERT_BEFORE", Value: s.BeforeSHA},
		corev1.EnvVar{Name: "REVERT_MESSAGE", Value: s.Message},
	), nil
}

// BranchRevert is what a revert pod reported.
type BranchRevert struct {
	Outcome   string // reverted, conflict, missing or empty
	HeadSHA   string // the revert commit, when reverted
	BaseSHA   string // the head of the base branch the revert was made on
	Conflicts []string
	Missing   string
}

// Revert outcomes.
const (
	RevertDone     = "reverted"
	RevertConflict = "conflict"
	RevertMissing  = "missing"
	RevertEmpty    = "empty"
)

// ParseBranchRevert reads the revert container's exit code and termination
// message. A caller checks a reported head against the provider before it
// trusts it.
func ParseBranchRevert(exitCode int32, message string) (BranchRevert, error) {
	f := strings.Fields(message)
	bad := fmt.Errorf("branch revert: exit %d with report %q", exitCode, message)
	switch {
	case exitCode == BranchRevertExitDone && len(f) == 3 && f[0] == RevertDone && shaRE.MatchString(f[1]) && shaRE.MatchString(f[2]):
		return BranchRevert{Outcome: RevertDone, HeadSHA: f[1], BaseSHA: f[2]}, nil
	case exitCode == BranchRevertExitConflict && len(f) >= 2 && f[0] == RevertConflict && shaRE.MatchString(f[1]):
		return BranchRevert{Outcome: RevertConflict, BaseSHA: f[1], Conflicts: f[2:]}, nil
	case exitCode == BranchRevertExitMissing && len(f) == 2 && f[0] == RevertMissing && shaRE.MatchString(f[1]):
		return BranchRevert{Outcome: RevertMissing, Missing: f[1]}, nil
	case exitCode == BranchRevertExitEmpty && len(f) == 2 && f[0] == RevertEmpty && shaRE.MatchString(f[1]):
		return BranchRevert{Outcome: RevertEmpty, BaseSHA: f[1]}, nil
	}
	return BranchRevert{}, bad
}
