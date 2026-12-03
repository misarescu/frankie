package gitops_test

import (
	"testing"

	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// M17, D208.
func TestTarget(t *testing.T) {
	good := gitops.Target{Repo: "o/r", Path: "a/kustomization.yaml", Image: "ghcr.io/o/i"}
	good.Defaults()
	if good.Branch != "main" || good.Tag != "sha-{short}" || len(good.Check()) != 0 {
		t.Errorf("target = %+v, errors %v", good, good.Check())
	}
	for name, mod := range map[string]func(*gitops.Target){
		"repo":   func(g *gitops.Target) { g.Repo = "x" },
		"branch": func(g *gitops.Target) { g.Branch = "a..b" },
		"path":   func(g *gitops.Target) { g.Path = "../k.yaml" },
		"image":  func(g *gitops.Target) { g.Image = "" },
		"tag":    func(g *gitops.Target) { g.Tag = "fixed" },
	} {
		b := good
		mod(&b)
		if len(b.Check()) != 1 {
			t.Errorf("%s: errors = %v, want one", name, b.Check())
		}
	}
	if got := gitops.RenderTag("v-{sha}-{short}", "abcdef0123"); got != "v-abcdef0123-abcdef0" {
		t.Errorf("RenderTag = %q", got)
	}
	if err := gitops.CheckURL("u", "ftp://x"); err == nil {
		t.Error("ftp URL accepted")
	}
}
