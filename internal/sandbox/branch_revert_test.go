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

func revertSpec() BranchRevertPodSpec {
	u := updateSpec()
	return BranchRevertPodSpec{
		GitPodSpec: u.GitPodSpec, Branch: "agent/gc-1/revert-add-search-1", BaseBranch: "main",
		MergeSHA: strings.Repeat("a", 40), BeforeSHA: strings.Repeat("b", 40), Message: "Revert gc-1: Add search (#9)",
	}
}

// M15 (D179): the revert pod runs only git, as the update pod does, and
// carries what it reverts in its environment.
func TestBranchRevertPod(t *testing.T) {
	pod, err := BranchRevertPod(revertSpec())
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("containers = %+v", pod.Spec.Containers)
	}
	c := pod.Spec.Containers[0]
	if c.Name != BranchRevertContainer || c.Command[2] != branchRevertScript {
		t.Errorf("container = %s", c.Name)
	}
	for k, want := range map[string]string{
		"REVERT_BRANCH": "agent/gc-1/revert-add-search-1", "REVERT_BASE": "main", "REVERT_MERGE": strings.Repeat("a", 40),
		"REVERT_BEFORE": strings.Repeat("b", 40), "REVERT_MESSAGE": "Revert gc-1: Add search (#9)", "GIT_COMMITTER_NAME": "frankie-agent",
	} {
		if got := envValue(c.Env, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if pod.Labels[RoleLabel] != RoleGate || *pod.Spec.AutomountServiceAccountToken {
		t.Errorf("labels %v: a revert pod is a gate-role git pod", pod.Labels)
	}
}

func TestBranchRevertPodRejects(t *testing.T) {
	for name, mutate := range map[string]func(*BranchRevertPodSpec){
		"not an agent branch": func(s *BranchRevertPodSpec) { s.Branch = "main" },
		"short merge":         func(s *BranchRevertPodSpec) { s.MergeSHA = "0123456" },
		"option as base":      func(s *BranchRevertPodSpec) { s.BaseBranch = "--upload-pack=x" },
		"no message":          func(s *BranchRevertPodSpec) { s.Message = "" },
		"no token":            func(s *BranchRevertPodSpec) { s.Token = "" },
		"short base commit":   func(s *BranchRevertPodSpec) { s.BeforeSHA = "0123456" },
	} {
		s := revertSpec()
		mutate(&s)
		if _, err := BranchRevertPod(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseBranchRevert(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tests := []struct {
		code    int32
		msg     string
		want    BranchRevert
		wantErr bool
	}{
		{0, "reverted " + a + " " + b, BranchRevert{Outcome: RevertDone, HeadSHA: a, BaseSHA: b}, false},
		{4, "conflict " + b + " src/a.go web/App.jsx", BranchRevert{Outcome: RevertConflict, BaseSHA: b, Conflicts: []string{"src/a.go", "web/App.jsx"}}, false},
		{5, "missing " + a, BranchRevert{Outcome: RevertMissing, Missing: a}, false},
		{6, "empty " + b, BranchRevert{Outcome: RevertEmpty, BaseSHA: b}, false},
		{0, "conflict " + b, BranchRevert{}, true}, // the exit code and the report disagree
		{1, "", BranchRevert{}, true},
	}
	for _, tt := range tests {
		got, err := ParseBranchRevert(tt.code, tt.msg)
		if (err != nil) != tt.wantErr || got.Outcome != tt.want.Outcome || got.HeadSHA != tt.want.HeadSHA || got.BaseSHA != tt.want.BaseSHA ||
			got.Missing != tt.want.Missing || !slices.Equal(got.Conflicts, tt.want.Conflicts) {
			t.Errorf("Parse(%d, %q) = %+v, %v", tt.code, tt.msg, got, err)
		}
	}
}

// runRevert runs the revert script the pod runs, against the local remote.
func (g gitRemote) runRevert(merge, before string) (BranchRevert, error) {
	g.t.Helper()
	dir := g.t.TempDir()
	report := filepath.Join(dir, "report")
	cmd := exec.CommandContext(g.t.Context(), "/bin/sh", "-c", branchRevertScript)
	cmd.Env = append(os.Environ(), "REVERT_DIR="+filepath.Join(dir, "repo"), "REVERT_REPORT="+report,
		"REVERT_URL="+g.url, "REVERT_BRANCH=agent/gc-1/revert-x", "REVERT_BASE=main", "REVERT_MERGE="+merge, "REVERT_BEFORE="+before,
		"REVERT_MESSAGE=Revert x", "GIT_AUTHOR_NAME=frankie", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=frankie", "GIT_COMMITTER_EMAIL=f@x",
		"GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	code := int32(0)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = int32(exit.ExitCode())
	} else if err != nil {
		g.t.Fatalf("revert script: %v\n%s", err, out)
	}
	msg, _ := os.ReadFile(report)
	r, perr := ParseBranchRevert(code, string(msg))
	if perr != nil {
		g.t.Logf("script output:\n%s", out)
	}
	return r, perr
}

// M15 (D179): the revert script, run against a real git remote. A merge is a
// commit on main that adds the change; what came after it on other lines stays.
func TestBranchRevertScript(t *testing.T) {
	t.Run("takes the merge out and keeps what came after", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		g.commit("main", "later.txt", "later\n")
		r, err := g.runRevert(merge, before)
		if err != nil || r.Outcome != RevertDone || r.BaseSHA != g.remoteHead("main") {
			t.Fatalf("revert = %+v, %v", r, err)
		}
		if got := g.remoteHead("agent/gc-1/revert-x"); got != r.HeadSHA {
			t.Errorf("revert branch at %s, reported %s", got, r.HeadSHA)
		}
		if parent := g.git("rev-parse", r.HeadSHA+"^"); parent != r.BaseSHA {
			t.Errorf("the revert is on %s, want the base branch's head %s", parent, r.BaseSHA)
		}
		files := g.git("ls-tree", "--name-only", r.HeadSHA)
		if strings.Contains(files, "feature.txt") || !strings.Contains(files, "later.txt") || !strings.Contains(files, "README") {
			t.Errorf("files after the revert:\n%s", files)
		}
	})
	t.Run("a change on the same lines conflicts", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		g.commit("main", "feature.txt", "two\n")
		r, err := g.runRevert(merge, before)
		if err != nil || r.Outcome != RevertConflict || !slices.Equal(r.Conflicts, []string{"feature.txt"}) {
			t.Fatalf("revert = %+v, %v", r, err)
		}
	})
	t.Run("nothing to revert", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		g.git("revert", "--no-edit", merge)
		g.git("push", "-q", "origin", "main")
		r, err := g.runRevert(merge, before)
		if err != nil || r.Outcome != RevertEmpty {
			t.Fatalf("revert = %+v, %v", r, err)
		}
	})
	t.Run("a commit the base branch does not have", func(t *testing.T) {
		g := newGitRemote(t)
		r, err := g.runRevert(strings.Repeat("c", 40), g.remoteHead("main"))
		if err != nil || r.Outcome != RevertMissing {
			t.Fatalf("revert = %+v, %v", r, err)
		}
	})
}

// A merge made by a person has no recorded base commit: its first parent stands
// in, which is the base branch the squash or merge commit was made on.
func TestBranchRevertScriptWithoutTheBaseCommit(t *testing.T) {
	g := newGitRemote(t)
	g.commit("main", "other.txt", "other\n")
	merge := g.commit("main", "feature.txt", "one\n")
	g.commit("main", "later.txt", "later\n")
	r, err := g.runRevert(merge, "")
	if err != nil || r.Outcome != RevertDone {
		t.Fatalf("revert = %+v, %v", r, err)
	}
	g.git("fetch", "-q", "origin")
	files := g.git("ls-tree", "--name-only", r.HeadSHA)
	if strings.Contains(files, "feature.txt") || !strings.Contains(files, "other.txt") || !strings.Contains(files, "later.txt") {
		t.Errorf("files after the revert:\n%s", files)
	}
}

// A revert branch left by an earlier try is adopted only when it really takes
// this merge out; any other commit under that name is replaced.
func TestBranchRevertScriptAdoptsOnlyARevertOfThisMerge(t *testing.T) {
	t.Run("a try that was cut short is adopted as it is", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		first, err := g.runRevert(merge, before)
		if err != nil || first.Outcome != RevertDone {
			t.Fatalf("first = %+v, %v", first, err)
		}
		g.commit("main", "later.txt", "later\n") // the base moved on since
		again, err := g.runRevert(merge, before)
		if err != nil || again.Outcome != RevertDone || again.HeadSHA != first.HeadSHA || again.BaseSHA != first.BaseSHA {
			t.Fatalf("again = %+v, %v; want the first revert %+v", again, err, first)
		}
	})
	t.Run("a commit that does something else is replaced", func(t *testing.T) {
		g := newGitRemote(t)
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		// An earlier run of the issue left a branch of that name that reverts nothing.
		g.git("checkout", "-q", "-b", "agent/gc-1/revert-x", merge)
		stale := g.commit("agent/gc-1/revert-x", "unrelated.txt", "x\n")
		r, err := g.runRevert(merge, before)
		if err != nil || r.Outcome != RevertDone || r.HeadSHA == stale {
			t.Fatalf("revert = %+v, %v; the stale commit %s was trusted", r, err, stale)
		}
		if got := g.remoteHead("agent/gc-1/revert-x"); got != r.HeadSHA {
			t.Errorf("branch at %s, want the new revert %s", got, r.HeadSHA)
		}
		files := g.git("ls-tree", "--name-only", r.HeadSHA)
		if strings.Contains(files, "feature.txt") || strings.Contains(files, "unrelated.txt") {
			t.Errorf("files after the revert:\n%s", files)
		}
	})
	t.Run("a revert of another merge is replaced", func(t *testing.T) {
		g := newGitRemote(t)
		beforeOld := g.remoteHead("main")
		oldMerge := g.commit("main", "old.txt", "old\n")
		old, err := g.runRevert(oldMerge, beforeOld)
		if err != nil || old.Outcome != RevertDone {
			t.Fatalf("old = %+v, %v", old, err)
		}
		before := g.remoteHead("main")
		merge := g.commit("main", "feature.txt", "one\n")
		r, err := g.runRevert(merge, before)
		if err != nil || r.Outcome != RevertDone || r.HeadSHA == old.HeadSHA {
			t.Fatalf("revert = %+v, %v; the revert of the other merge %s was trusted", r, err, old.HeadSHA)
		}
		g.git("fetch", "-q", "origin")
		files := g.git("ls-tree", "--name-only", r.HeadSHA)
		if strings.Contains(files, "feature.txt") || !strings.Contains(files, "old.txt") {
			t.Errorf("files after the revert:\n%s", files)
		}
	})
}
