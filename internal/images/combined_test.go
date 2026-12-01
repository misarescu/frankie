package images

import (
	"slices"
	"strings"
	"testing"
)

func testCombined() Combined {
	return Combined{
		Base: "ghcr.io/misarescu/frankie-runner:sha-abc",
		Members: []CombinedMember{
			{
				Repo:         "misarescu/Goodreads-Clone",
				Toolchain:    Image{Repository: "toolchains/misarescu/goodreads-clone", Digest: dg(1)},
				Dependencies: &Image{Repository: "dependencies/misarescu/goodreads-clone", Digest: dg(2)},
				Files:        map[string][]byte{"mise.toml": []byte("[tools]\ngo = \"1.27\"\n"), "go.mod": []byte("module x\n")},
				Run:          "mise run deps:warm",
			},
			{
				Repo:      "misarescu/GoodreadsCloneMobile",
				Toolchain: Image{Repository: "toolchains/misarescu/goodreadsclonemobile", Digest: dg(3)},
				Files:     map[string][]byte{"mise.toml": []byte("[tools]\nnode = \"22\"\ngo = \"1.25\"\n"), "mise.lock": []byte("lock")},
			},
		},
	}
}

// M15 (D164): the same set of builds is the same image, whatever order the
// repositories are given in, and any member's rebuilt image is a new one.
func TestCombinedTagIsStableUnderOrderAndChangesWithAnyDigest(t *testing.T) {
	c := testCombined()
	reversed := testCombined()
	slices.Reverse(reversed.Members)
	if c.Tag() != reversed.Tag() || !strings.HasPrefix(c.Tag(), "cb-") {
		t.Errorf("tags %q and %q; want one tag whatever the order", c.Tag(), reversed.Tag())
	}
	changes := map[string]func(*Combined){
		"toolchain digest":  func(c *Combined) { c.Members[1].Toolchain.Digest = dg(9) },
		"dependency digest": func(c *Combined) { c.Members[0].Dependencies.Digest = dg(9) },
		"no dependencies":   func(c *Combined) { c.Members[0].Dependencies, c.Members[0].Run = nil, "" },
		"a repo":            func(c *Combined) { c.Members[1].Repo = "misarescu/Other" },
		"the base":          func(c *Combined) { c.Base = "ghcr.io/misarescu/frankie-runner:sha-def" },
		"a third member": func(c *Combined) {
			c.Members = append(c.Members, CombinedMember{Repo: "o/c", Toolchain: Image{Digest: dg(4)}, Files: map[string][]byte{"mise.toml": []byte("x")}})
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			other := testCombined()
			change(&other)
			if other.Tag() == c.Tag() {
				t.Errorf("tag %q did not change", c.Tag())
			}
		})
	}
}

// The same repositories keep one registry repository however their builds
// change, in any order; another set gets another.
func TestCombinedRepository(t *testing.T) {
	a := CombinedRepository([]string{"o/a", "o/b"})
	if a != CombinedRepository([]string{"o/b", "o/a"}) || a == CombinedRepository([]string{"o/a", "o/c"}) {
		t.Errorf("repository %q is not a function of the set of repos", a)
	}
	if !repositoryRE.MatchString(a) || !strings.HasPrefix(a, "combined/") {
		t.Errorf("repository %q", a)
	}
}

// D81 and D164: one build in the base image appends one layer holding every
// member's tools and warm-up, each in its own directory, in repo order.
func TestCombinedRecipe(t *testing.T) {
	c := testCombined()
	cm, job, err := BuildResources(testConfig(), BuildRequest{Repository: CombinedRepository([]string{"misarescu/Goodreads-Clone", "misarescu/GoodreadsCloneMobile"}), Spec: c})
	if err != nil {
		t.Fatal(err)
	}
	files := contextFiles(t, cm)
	want := map[string]string{
		"m0-goodreads-clone/mise.toml":      "[tools]\ngo = \"1.27\"\n",
		"m0-goodreads-clone/go.mod":         "module x\n",
		".frankie/m0-goodreads-clone.sh":    "mise run deps:warm",
		"m1-goodreadsclonemobile/mise.toml": "[tools]\nnode = \"22\"\ngo = \"1.25\"\n",
		"m1-goodreadsclonemobile/mise.lock": "lock",
	}
	if len(files) != len(want) {
		t.Errorf("context = %v", files)
	}
	for p, content := range want {
		if files[p] != content {
			t.Errorf("%s = %q, want %q", p, files[p], content)
		}
	}
	spec := job.Spec.Template.Spec
	install, push := spec.InitContainers[0], spec.Containers[0]
	base := "ghcr.io/misarescu/frankie-runner:sha-abc"
	if install.Image != base || push.Image != base {
		t.Errorf("images %q, %q; want the platform base image", install.Image, push.Image)
	}
	if got := flagValue(install.Command, "--dir"); got != "/workspace/deps" {
		t.Errorf("--dir = %q", got)
	}
	// Goodreads-Clone sorts before GoodreadsCloneMobile: "-" < "C".
	run := flagValue(install.Command, "--run")
	wantRun := "set -e\n" +
		"export PATH=/home/agent/.local/share/mise/shims:$PATH\n" +
		"(cd m0-goodreads-clone && mise trust && mise install && sh ../.frankie/m0-goodreads-clone.sh)\n" +
		"(cd m1-goodreadsclonemobile && mise trust && mise install)\n"
	if run != wantRun {
		t.Errorf("--run = %q, want %q", run, wantRun)
	}
	if got := flagValue(push.Command, "--base"); got != base {
		t.Errorf("--base = %q", got)
	}
	if flagValue(push.Command, "--mirror") == "" || flagValue(push.Command, "--prepend-path") != "/home/agent/.local/share/mise/shims" {
		t.Errorf("push = %v; want the base mirrored and the shims first on PATH", push.Command)
	}
	env := flagValues(push.Command, "--env")
	if !slices.Contains(env, "MISE_TRUSTED_CONFIG_PATHS=/workspace") || !slices.Contains(env, "MISE_DATA_DIR=/home/agent/.local/share/mise") {
		t.Errorf("image env = %v; want mise to trust the workspace and keep one data dir for every member", env)
	}
	if got := flagValue(push.Command, "--target"); !strings.HasPrefix(got, "frankie-registry.frankie.svc:5000/combined/") || !strings.HasPrefix(job.Name, "cb-") {
		t.Errorf("job %s, --target %q", job.Name, got)
	}
}

// The order the members are given in changes neither the layer's files nor
// the order their installs run in.
func TestCombinedRecipeOrderIsFixed(t *testing.T) {
	c, reversed := testCombined(), testCombined()
	slices.Reverse(reversed.Members)
	a, err1 := c.Recipe("")
	b, err2 := reversed.Recipe("")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if a.Run != b.Run || len(a.Files) != len(b.Files) {
		t.Errorf("recipes differ:\n%q\n%q", a.Run, b.Run)
	}
}

func TestCombinedValidate(t *testing.T) {
	tests := map[string]func(*Combined){
		"one member":            func(c *Combined) { c.Members = c.Members[:1] },
		"no base":               func(c *Combined) { c.Base = "" },
		"a repo twice":          func(c *Combined) { c.Members[1].Repo = c.Members[0].Repo },
		"unrecorded image":      func(c *Combined) { c.Members[0].Toolchain.Digest = "latest" },
		"no mise.toml":          func(c *Combined) { delete(c.Members[1].Files, "mise.toml") },
		"no warm-up":            func(c *Combined) { c.Members[0].Run = " " },
		"warm-up without image": func(c *Combined) { c.Members[1].Run = "mise run x" },
		"escaping path":         func(c *Combined) { c.Members[0].Files["../x"] = []byte("x") },
		"oversized context":     func(c *Combined) { c.Members[0].Files["big"] = make([]byte, maxContextBytes) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			c := testCombined()
			mutate(&c)
			if err := c.Validate(); err == nil {
				t.Error("want an error")
			}
			if _, err := c.Recipe(""); err == nil {
				t.Error("recipe: want an error")
			}
		})
	}
	if err := testCombined().Validate(); err != nil {
		t.Errorf("valid set: %v", err)
	}
}
