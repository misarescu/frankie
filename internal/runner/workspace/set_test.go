package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// twoRepos serves two repositories and returns the configs that clone them
// into api/ and web/ under one root.
func twoRepos(t *testing.T) (api, web *upstream, root string, cfgs []Config) {
	t.Helper()
	api, web = newNamedUpstream(t, "api"), newNamedUpstream(t, "web")
	root = t.TempDir()
	branch := "agent/frk-42/both"
	a, w := api.config(t, "main", branch), web.config(t, "main", branch)
	a.Dir, w.Dir = filepath.Join(root, "api"), filepath.Join(root, "web")
	return api, web, root, []Config{a, w}
}

// M15: one session works in several repositories. Each is cloned into its own
// directory, only the one with commits is pushed, and the result tells which.
func TestSetClonesEachAndPushesOnlyWhatChanged(t *testing.T) {
	api, web, root, cfgs := twoRepos(t)
	s, err := PrepareSet(t.Context(), cfgs)
	if err != nil {
		t.Fatalf("PrepareSet: %v", err)
	}
	if s.Branch() != "agent/frk-42/both" {
		t.Errorf("branch = %q", s.Branch())
	}
	for _, name := range []string{"api", "web"} {
		if got := run(t, filepath.Join(root, name), "branch", "--show-current"); got != "agent/frk-42/both" {
			t.Errorf("%s checked out %q", name, got)
		}
		if _, err := os.Stat(filepath.Join(root, name, "README.md")); err != nil {
			t.Errorf("%s was not cloned: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		t.Error("the root must not be a git repository")
	}

	writeFile(t, filepath.Join(root, "api"), "handler.go", "package api\n")
	res, err := s.Publish(t.Context())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if len(res.Repos) != 2 || res.Repos[0].Dir != "api" || res.Repos[1].Dir != "web" {
		t.Fatalf("repos = %+v", res.Repos)
	}
	if r := res.Repos[0]; !r.Pushed || r.Branch != "agent/frk-42/both" || r.CommitSHA != api.ref(t, "refs/heads/agent/frk-42/both") {
		t.Errorf("api = %+v, upstream at %q", r, api.ref(t, "refs/heads/agent/frk-42/both"))
	}
	if r := res.Repos[1]; r.Pushed || r.CommitSHA != web.ref(t, "refs/heads/main") {
		t.Errorf("web = %+v, want its base commit and nothing pushed", r)
	}
	if web.ref(t, "refs/heads/agent/frk-42/both") != "" {
		t.Error("the unchanged repository got a branch")
	}
	if !res.Pushed || res.CommitSHA != res.Repos[0].CommitSHA {
		t.Errorf("result = %+v, want pushed at the first repository's commit", res)
	}
	var paths []string
	for _, d := range res.Diffs {
		paths = append(paths, d.Path)
	}
	if !slices.Equal(paths, []string{"api/handler.go"}) {
		t.Errorf("diff paths = %v, want the repository's directory as prefix", paths)
	}
}

func TestSetPushesEveryChangedRepository(t *testing.T) {
	api, web, root, cfgs := twoRepos(t)
	s, err := PrepareSet(t.Context(), cfgs)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "api"), "a.txt", "a\n")
	writeFile(t, filepath.Join(root, "web"), "w.txt", "w\n")
	res, err := s.Publish(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Repos[0].Pushed || !res.Repos[1].Pushed ||
		api.ref(t, "refs/heads/agent/frk-42/both") != res.Repos[0].CommitSHA || web.ref(t, "refs/heads/agent/frk-42/both") != res.Repos[1].CommitSHA {
		t.Errorf("repos = %+v", res.Repos)
	}
}

// One repository failing to push does not keep the others' work from being
// pushed: the error names it and the result still lists each.
func TestSetPublishKeepsTheOthersWhenOneFails(t *testing.T) {
	api, web, root, cfgs := twoRepos(t)
	s, err := PrepareSet(t.Context(), cfgs)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "api"), "a.txt", "a\n")
	writeFile(t, filepath.Join(root, "web"), "w.txt", "w\n")
	if err := os.RemoveAll(api.bare); err != nil { // api can no longer be pushed to
		t.Fatal(err)
	}

	res, err := s.Publish(t.Context())
	if err == nil || !strings.Contains(err.Error(), "api:") {
		t.Fatalf("Publish error = %v, want one naming api", err)
	}
	if len(res.Repos) != 2 || res.Repos[0].Pushed || !res.Repos[1].Pushed {
		t.Errorf("repos = %+v", res.Repos)
	}
	if web.ref(t, "refs/heads/agent/frk-42/both") != res.Repos[1].CommitSHA {
		t.Error("web was not pushed")
	}
}

func TestPrepareSetRemovesWhatItClonedWhenOneFails(t *testing.T) {
	_, _, root, cfgs := twoRepos(t)
	cfgs[1].BaseRef = "no-such-branch"
	if _, err := PrepareSet(t.Context(), cfgs); err == nil || !strings.Contains(err.Error(), "web:") {
		t.Fatalf("PrepareSet error = %v, want one naming web", err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
	cfgs[1].BaseRef = "main"
	if _, err := PrepareSet(t.Context(), cfgs); err != nil {
		t.Errorf("a retry into the same root: %v", err)
	}
}

func TestPrepareSetValidatesDirs(t *testing.T) {
	_, _, _, cfgs := twoRepos(t)
	for name, mutate := range map[string]func([]Config){
		"twice":      func(c []Config) { c[1].Dir = c[0].Dir },
		"the root":   func(c []Config) { c[1].Dir = ".." },
		"empty":      func(c []Config) { c[1].Dir = "" },
		"no configs": func(c []Config) {},
	} {
		t.Run(name, func(t *testing.T) {
			use := slices.Clone(cfgs)
			mutate(use)
			if name == "no configs" {
				use = nil
			}
			if _, err := PrepareSet(t.Context(), use); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestValidDir(t *testing.T) {
	for dir, ok := range map[string]bool{"api": true, "web-2": true, "my.repo": true,
		"": false, ".": false, "..": false, "a/b": false, `a\b`: false, "../x": false} {
		if err := ValidDir(dir); (err == nil) != ok {
			t.Errorf("ValidDir(%q) = %v, want ok=%v", dir, err, ok)
		}
	}
}
