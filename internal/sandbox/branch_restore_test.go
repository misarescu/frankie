package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func restoreSpec() BranchRestorePodSpec {
	u := updateSpec()
	return BranchRestorePodSpec{
		GitPodSpec: u.GitPodSpec, Branch: "agent/gc-1/add-search", BaseBranch: "main",
		MergeSHA: strings.Repeat("a", 40), BeforeSHA: strings.Repeat("b", 40), Message: "Restore gc-1: Add search",
	}
}

// M15 (D179): the restore pod runs only git, as the revert pod does.
func TestBranchRestorePod(t *testing.T) {
	pod, err := BranchRestorePod(restoreSpec())
	if err != nil {
		t.Fatal(err)
	}
	c := pod.Spec.Containers[0]
	if len(pod.Spec.Containers) != 1 || c.Name != BranchRestoreContainer || c.Command[2] != branchRestoreScript {
		t.Fatalf("containers = %+v", pod.Spec.Containers)
	}
	for k, want := range map[string]string{
		"RESTORE_BRANCH": "agent/gc-1/add-search", "RESTORE_BASE": "main", "RESTORE_MERGE": strings.Repeat("a", 40),
		"RESTORE_BEFORE": strings.Repeat("b", 40), "RESTORE_MESSAGE": "Restore gc-1: Add search", "GIT_COMMITTER_NAME": "frankie-agent",
	} {
		if got := envValue(c.Env, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if pod.Labels[RoleLabel] != RoleGate || *pod.Spec.AutomountServiceAccountToken {
		t.Errorf("labels %v: a restore pod is a gate-role git pod", pod.Labels)
	}
}

func TestBranchRestorePodRejects(t *testing.T) {
	for name, mutate := range map[string]func(*BranchRestorePodSpec){
		"not an agent branch": func(s *BranchRestorePodSpec) { s.Branch = "main" },
		"short merge":         func(s *BranchRestorePodSpec) { s.MergeSHA = "0123456" },
		"short base commit":   func(s *BranchRestorePodSpec) { s.BeforeSHA = "0123456" },
		"option as base":      func(s *BranchRestorePodSpec) { s.BaseBranch = "--upload-pack=x" },
		"no message":          func(s *BranchRestorePodSpec) { s.Message = "" },
		"no token":            func(s *BranchRestorePodSpec) { s.Token = "" },
	} {
		s := restoreSpec()
		mutate(&s)
		if _, err := BranchRestorePod(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := restoreSpec()
	s.BeforeSHA = ""
	if _, err := BranchRestorePod(s); err != nil {
		t.Errorf("a merge made by a person has no base commit: %v", err)
	}
}

func TestParseBranchRestore(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tests := []struct {
		code    int32
		msg     string
		want    BranchRestore
		wantErr bool
	}{
		{0, "restored " + a + " " + b, BranchRestore{Outcome: RestoreDone, HeadSHA: a, BaseSHA: b}, false},
		{4, "conflict " + b + " src/a.go web/App.jsx", BranchRestore{Outcome: RestoreConflict, BaseSHA: b, Conflicts: []string{"src/a.go", "web/App.jsx"}}, false},
		{5, "missing " + a, BranchRestore{Outcome: RestoreMissing, Missing: a}, false},
		{6, "empty " + b, BranchRestore{Outcome: RestoreEmpty, BaseSHA: b}, false},
		{0, "conflict " + b, BranchRestore{}, true},
		{1, "", BranchRestore{}, true},
	}
	for _, tt := range tests {
		got, err := ParseBranchRestore(tt.code, tt.msg)
		if (err != nil) != tt.wantErr || got.Outcome != tt.want.Outcome || got.HeadSHA != tt.want.HeadSHA || got.BaseSHA != tt.want.BaseSHA ||
			got.Missing != tt.want.Missing || !slices.Equal(got.Conflicts, tt.want.Conflicts) {
			t.Errorf("Parse(%d, %q) = %+v, %v", tt.code, tt.msg, got, err)
		}
	}
}

// runRestore runs the restore script the pod runs, against the local remote.
func (g gitRemote) runRestore(merge, before string) (BranchRestore, error) {
	g.t.Helper()
	dir := g.t.TempDir()
	report := filepath.Join(dir, "report")
	cmd := exec.CommandContext(g.t.Context(), "/bin/sh", "-c", branchRestoreScript)
	cmd.Env = append(os.Environ(), "RESTORE_DIR="+filepath.Join(dir, "repo"), "RESTORE_REPORT="+report,
		"RESTORE_URL="+g.url, "RESTORE_BRANCH="+g.branch, "RESTORE_BASE=main", "RESTORE_MERGE="+merge, "RESTORE_BEFORE="+before,
		"RESTORE_MESSAGE=Restore x", "GIT_AUTHOR_NAME=frankie", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=frankie", "GIT_COMMITTER_EMAIL=f@x",
		"GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	code := int32(0)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = int32(exit.ExitCode())
	} else if err != nil {
		g.t.Fatalf("restore script: %v\n%s", err, out)
	}
	msg, _ := os.ReadFile(report)
	r, perr := ParseBranchRestore(code, string(msg))
	if perr != nil {
		g.t.Logf("script output:\n%s", out)
	}
	return r, perr
}

// changedFiles are the files the remote branch differs from main by.
func (g gitRemote) changedFiles(branch string) string {
	g.git("fetch", "-q", "origin")
	return g.git("diff", "--name-only", "origin/main", "origin/"+branch)
}

// landRevert merges the revert the script pushed into main, as the queue does,
// and removes its branch.
func (g gitRemote) landRevert(rev BranchRevert) {
	g.git("fetch", "-q", "origin", "agent/gc-1/revert-x")
	g.git("push", "-q", "origin", rev.HeadSHA+":refs/heads/main")
	g.git("push", "-q", "origin", ":agent/gc-1/revert-x")
}

// mergeAsMergeCommit makes the merge a host makes with the merge method: a merge
// commit of the agent branch on main.
func (g gitRemote) mergeAsMergeCommit() string {
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--no-ff", "-m", "merge", "origin/"+g.branch)
	g.git("push", "-q", "origin", "main")
	return g.git("rev-parse", "HEAD")
}

// mergeAsRebase makes the merge a host makes with the rebase method: the
// branch's commits replayed on main.
func (g gitRemote) mergeAsRebase(base string) string {
	g.git("checkout", "-q", "main")
	g.git("cherry-pick", base+".."+"origin/"+g.branch)
	g.git("push", "-q", "origin", "main")
	return g.git("rev-parse", "HEAD")
}

// mergeAsSquash makes the merge a host makes with the squash method.
func (g gitRemote) mergeAsSquash() string {
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--squash", "origin/"+g.branch)
	g.git("commit", "-q", "-m", "squash")
	g.git("push", "-q", "origin", "main")
	return g.git("rev-parse", "HEAD")
}

// M15 (D179): after a member's merge was reverted, its agent branch must carry
// the change again on top of the new base, or the queue's update of the next
// change request, which merges the base in or rebases onto it, leaves the branch
// with nothing: a merge commit makes the branch an ancestor of the base, and a
// rebase drops commits whose patches are upstream.
func TestBranchRestoreScript(t *testing.T) {
	methods := map[string]struct {
		merge func(g gitRemote, before string) string
		mode  BranchUpdateMode
	}{
		"merge commit": {func(g gitRemote, _ string) string { return g.mergeAsMergeCommit() }, UpdateMerge},
		"rebase":       {func(g gitRemote, before string) string { return g.mergeAsRebase(before) }, UpdateRebase},
		"squash":       {func(g gitRemote, _ string) string { return g.mergeAsSquash() }, UpdateMerge},
	}
	for name, m := range methods {
		t.Run(name, func(t *testing.T) {
			g := newGitRemote(t)
			before := g.remoteHead("main")
			original := g.remoteHead(g.branch)
			merge := m.merge(g, before)
			g.commit("main", "later.txt", "later\n")

			// The revert goes through the queue and merges: the base holds no feature.
			rev, err := g.runRevert(merge, before)
			if err != nil || rev.Outcome != RevertDone {
				t.Fatalf("revert = %+v, %v", rev, err)
			}
			g.landRevert(rev)
			if name != "squash" {
				// What the queue would do with the branch as it was left: nothing is left to merge.
				u, err := g.runUpdate(original, m.mode)
				if err != nil {
					t.Fatalf("update of the original branch: %v", err)
				}
				if got := g.changedFiles(g.branch); got != "" {
					t.Fatalf("after %s with the original branch (%s): the branch differs from main by %q, expected the bug this restore exists for: nothing", m.mode, u.Outcome, got)
				}
				// Put the original branch back for the restore.
				g.git("push", "-q", "-f", "origin", original+":refs/heads/"+g.branch)
			}

			r, err := g.runRestore(merge, before)
			if err != nil || r.Outcome != RestoreDone || r.BaseSHA != g.remoteHead("main") {
				t.Fatalf("restore = %+v, %v", r, err)
			}
			if got := g.remoteHead(g.branch); got != r.HeadSHA {
				t.Errorf("branch at %s, reported %s", got, r.HeadSHA)
			}
			if got := g.changedFiles(g.branch); got != "feature.txt" {
				t.Fatalf("restored branch differs from main by %q, want exactly the change", got)
			}
			if parent := g.git("rev-parse", r.HeadSHA+"^"); parent != r.BaseSHA {
				t.Errorf("the restore commit is on %s, want the base branch's head %s", parent, r.BaseSHA)
			}
			// The queue's update takes the base in: the branch stays what it was.
			u, err := g.runUpdate(r.HeadSHA, m.mode)
			if err != nil || u.Outcome != "uptodate" {
				t.Fatalf("update of the restored branch = %+v, %v", u, err)
			}
			if got := g.changedFiles(g.branch); got != "feature.txt" {
				t.Errorf("after the update the branch differs from main by %q", got)
			}
			// A retry finds the branch restored and reports it again.
			again, err := g.runRestore(merge, before)
			if err != nil || again.Outcome != RestoreDone || again.HeadSHA != r.HeadSHA {
				t.Errorf("restore again = %+v, %v; want %s", again, err, r.HeadSHA)
			}
		})
	}
}

func TestBranchRestoreScriptOutcomes(t *testing.T) {
	t.Run("without the base commit the merge's first parent stands in", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.mergeAsSquash()
		rev, err := g.runRevert(merge, "")
		if err != nil || rev.Outcome != RevertDone {
			t.Fatalf("revert = %+v, %v", rev, err)
		}
		g.landRevert(rev)
		r, err := g.runRestore(merge, "")
		if err != nil || r.Outcome != RestoreDone {
			t.Fatalf("restore = %+v, %v", r, err)
		}
		if got := g.changedFiles(g.branch); got != "feature.txt" {
			t.Errorf("branch differs from main by %q (before %s)", got, before)
		}
	})
	t.Run("the base branch already holds the change", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.mergeAsSquash()
		r, err := g.runRestore(merge, before)
		if err != nil || r.Outcome != RestoreEmpty {
			t.Fatalf("restore = %+v, %v", r, err)
		}
	})
	t.Run("later changes to the same lines conflict", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.mergeAsSquash()
		g.git("revert", "--no-edit", merge)
		g.commit("main", "feature.txt", "two\n")
		r, err := g.runRestore(merge, before)
		if err != nil || r.Outcome != RestoreConflict || !slices.Equal(r.Conflicts, []string{"feature.txt"}) {
			t.Fatalf("restore = %+v, %v", r, err)
		}
	})
	t.Run("a commit the base branch does not have", func(t *testing.T) {
		g := newGitRemote(t)
		r, err := g.runRestore(strings.Repeat("c", 40), g.remoteHead("main"))
		if err != nil || r.Outcome != RestoreMissing {
			t.Fatalf("restore = %+v, %v", r, err)
		}
	})
	t.Run("a branch the host deleted is made again", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.mergeAsSquash()
		rev, _ := g.runRevert(merge, before)
		g.landRevert(rev)
		g.git("push", "-q", "origin", ":"+g.branch)
		r, err := g.runRestore(merge, before)
		if err != nil || r.Outcome != RestoreDone {
			t.Fatalf("restore = %+v, %v", r, err)
		}
		if got := g.changedFiles(g.branch); got != "feature.txt" {
			t.Errorf("branch differs from main by %q", got)
		}
	})
}
