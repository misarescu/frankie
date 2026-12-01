package sandbox

import (
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// BranchRestoreContainer is the restore pod's only container. Its exit code and
// termination message are the result (BranchRestoreExit*).
const BranchRestoreContainer = "restore"

// Exit codes of the restore container. Anything else is an error.
const (
	BranchRestoreExitDone     = 0 // the branch carries the change on top of the base branch
	BranchRestoreExitConflict = 4 // what came after the merge keeps the change from being applied cleanly
	BranchRestoreExitMissing  = 5 // the merge or its base commit is not in the base branch's history
	BranchRestoreExitEmpty    = 6 // the base branch already holds the change
)

// branchRestoreScript puts a change back on its agent branch after the merge
// that brought it in was reverted (D179). The revert is a commit on the base
// branch, and with the merge methods that keep the branch's commits (merge
// commit, rebase) the agent branch's own commits are in the base branch's
// history or have their patches there, so the queue's update would leave the
// branch with nothing to merge. The script commits, on top of the base branch's
// head, the change the merge brought in (the change from the base commit it
// was merged onto to the merge commit, applied by a three-way merge so later
// changes stay) and moves the agent branch there, so the branch differs from
// the base branch by exactly that change again. Without the base commit, a
// merge made by a person, the merge's first parent is taken for it. A branch
// that already is that commit's tree is left as it is, as a try that was cut
// short left it. It runs only git and reports through the termination message:
//
//	restored <branch head> <base head>
//	conflict <base head> <file>...
//	missing <sha>
//	empty <base head>
const branchRestoreScript = `set -eu
dir=${RESTORE_DIR:-/workspace/repo}
report() { printf '%s' "$1" > "${RESTORE_REPORT:-/dev/termination-log}"; }
for attempt in 1 2 3 4 5; do
  rm -rf "$dir"
  git clone -q --no-tags --single-branch --branch "$RESTORE_BASE" -- "$RESTORE_URL" "$dir" && break
  [ "$attempt" = 5 ] && exit 1
  sleep "$attempt"
done
cd "$dir"
tip=$(git rev-parse HEAD)
if ! git cat-file -e "$RESTORE_MERGE^{commit}" 2>/dev/null; then report "missing $RESTORE_MERGE"; exit 5; fi
before=${RESTORE_BEFORE:-}
if [ -z "$before" ]; then before=$(git rev-parse "$RESTORE_MERGE^1" 2>/dev/null) || { report "missing $RESTORE_MERGE"; exit 5; }; fi
if ! git cat-file -e "$before^{commit}" 2>/dev/null; then report "missing $before"; exit 5; fi
rc=0
out=$(git merge-tree --write-tree --name-only --merge-base="$before" "$tip" "$RESTORE_MERGE" 2>/dev/null) || rc=$?
if [ "$rc" = 1 ]; then
  files=$(printf '%s\n' "$out" | sed '1d;/^$/,$d' | head -n 50 | tr '\n' ' ')
  report "conflict $tip $files"; exit 4
elif [ "$rc" != 0 ]; then
  exit 1
fi
tree=$(printf '%s\n' "$out" | head -n 1)
if [ "$tree" = "$(git rev-parse "$tip^{tree}")" ]; then report "empty $tip"; exit 6; fi
prev=$(git ls-remote --heads origin "refs/heads/$RESTORE_BRANCH" | cut -f1)
if [ -n "$prev" ]; then
  git fetch -q --no-tags origin "refs/heads/$RESTORE_BRANCH"
  if [ "$(git rev-parse "$prev^{tree}")" = "$tree" ]; then report "restored $prev $tip"; exit 0; fi
fi
new=$(git commit-tree "$tree" -p "$tip" -m "$RESTORE_MESSAGE")
git push -q --force-with-lease="refs/heads/$RESTORE_BRANCH:$prev" origin "$new:refs/heads/$RESTORE_BRANCH"
report "restored $new $tip"
`

// BranchRestorePodSpec describes one pod that puts a reverted change back on
// its agent branch (D179).
type BranchRestorePodSpec struct {
	GitPodSpec
	Branch     string // the member's agent branch, moved to the restore commit
	BaseBranch string
	MergeSHA   string // the commit the merge made on the base branch
	BeforeSHA  string // the base commit the change was merged onto; empty: the merge's first parent
	Message    string // the restore commit's message
}

func (s BranchRestorePodSpec) validate() error {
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
		errs = append(errs, errors.New("a restore needs a message"))
	}
	return errors.Join(errs...)
}

// BranchRestorePod returns the pod that puts a reverted change back on its
// agent branch, on top of the base branch's head. It runs only git, through the
// git proxy.
func BranchRestorePod(s BranchRestorePodSpec) (*corev1.Pod, error) {
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return s.pod(BranchRestoreContainer, branchRestoreScript,
		corev1.EnvVar{Name: "RESTORE_URL", Value: s.CloneURL},
		corev1.EnvVar{Name: "RESTORE_BRANCH", Value: s.Branch},
		corev1.EnvVar{Name: "RESTORE_BASE", Value: s.BaseBranch},
		corev1.EnvVar{Name: "RESTORE_MERGE", Value: s.MergeSHA},
		corev1.EnvVar{Name: "RESTORE_BEFORE", Value: s.BeforeSHA},
		corev1.EnvVar{Name: "RESTORE_MESSAGE", Value: s.Message},
	), nil
}

// BranchRestore is what a restore pod reported.
type BranchRestore struct {
	Outcome   string // restored, conflict, missing or empty
	HeadSHA   string // the agent branch's head, when restored
	BaseSHA   string // the head of the base branch it sits on
	Conflicts []string
	Missing   string
}

// Restore outcomes.
const (
	RestoreDone     = "restored"
	RestoreConflict = "conflict"
	RestoreMissing  = "missing"
	RestoreEmpty    = "empty"
)

// ParseBranchRestore reads the restore container's exit code and termination
// message. A caller checks a reported head against the provider before it
// trusts it.
func ParseBranchRestore(exitCode int32, message string) (BranchRestore, error) {
	f := strings.Fields(message)
	bad := fmt.Errorf("branch restore: exit %d with report %q", exitCode, message)
	switch {
	case exitCode == BranchRestoreExitDone && len(f) == 3 && f[0] == RestoreDone && shaRE.MatchString(f[1]) && shaRE.MatchString(f[2]):
		return BranchRestore{Outcome: RestoreDone, HeadSHA: f[1], BaseSHA: f[2]}, nil
	case exitCode == BranchRestoreExitConflict && len(f) >= 2 && f[0] == RestoreConflict && shaRE.MatchString(f[1]):
		return BranchRestore{Outcome: RestoreConflict, BaseSHA: f[1], Conflicts: f[2:]}, nil
	case exitCode == BranchRestoreExitMissing && len(f) == 2 && f[0] == RestoreMissing && shaRE.MatchString(f[1]):
		return BranchRestore{Outcome: RestoreMissing, Missing: f[1]}, nil
	case exitCode == BranchRestoreExitEmpty && len(f) == 2 && f[0] == RestoreEmpty && shaRE.MatchString(f[1]):
		return BranchRestore{Outcome: RestoreEmpty, BaseSHA: f[1]}, nil
	}
	return BranchRestore{}, bad
}
