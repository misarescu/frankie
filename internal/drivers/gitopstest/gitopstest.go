// Package gitopstest is a fake GitOps repository for the tests of the drivers
// that commit a stage's image tag (D117, D208).
package gitopstest

import (
	"context"
	"fmt"
	"testing"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// What the fake serves.
const (
	Slug  = "misarescu/Goodreads-CD"
	Path  = "apps/goodreads/staging/kustomization.yaml"
	Image = "ghcr.io/misarescu/goodreads-clone"
)

// The staging kustomization of Goodreads-CD, comments included.
const Staging = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: goodreads-stg
resources:
  - namespace.yaml
  - ../base
images:
  - name: ghcr.io/misarescu/other
    newTag: sha-0000000
  - name: ghcr.io/misarescu/goodreads-clone
    # The release this stage runs: sha-<short> of a Goodreads-Clone commit on main.
    newTag: sha-a44235f # set by Frankie
patches:
  - target:
      kind: Ingress
      name: goodreads
`

// Repo is a GitOps repository with one file's History on main.
type Repo struct {
	History []domain.Commit // oldest first; ParentSHA set
	Content map[string]string
	Writes  int
	Reads   []string
}

func New() *Repo {
	return &Repo{History: []domain.Commit{{SHA: "c0", Message: "initial"}}, Content: map[string]string{"c0": Staging}}
}

func (g *Repo) Head() domain.Commit { return g.History[len(g.History)-1] }

func (g *Repo) ReadFile(_ context.Context, repo, path, ref string) (domain.RepoFile, bool, error) {
	g.Reads = append(g.Reads, ref)
	if repo != Slug || path != Path {
		return domain.RepoFile{}, false, nil
	}
	sha := ref
	if ref == "main" {
		sha = g.Head().SHA
	}
	c, ok := g.Content[sha]
	if !ok {
		return domain.RepoFile{}, false, nil
	}
	return domain.RepoFile{Content: []byte(c), BlobSHA: "blob-" + sha}, true, nil
}

func (g *Repo) WriteFile(_ context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error) {
	if repo != Slug || path != Path || branch != "main" {
		return "", fmt.Errorf("write to %s %s %s", repo, path, branch)
	}
	if blobSHA != "blob-"+g.Head().SHA {
		return "", github.ErrFileChanged
	}
	g.Writes++
	sha := fmt.Sprintf("c%d", len(g.History))
	g.History = append(g.History, domain.Commit{SHA: sha, Message: message, ParentSHA: g.Head().SHA})
	g.Content[sha] = string(content)
	return sha, nil
}

func (g *Repo) FileCommits(_ context.Context, _, _, _ string, limit int) ([]domain.Commit, error) {
	var out []domain.Commit
	for i := len(g.History) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, g.History[i])
	}
	return out, nil
}

// pin makes someone else's commit pinning tag.
func (g *Repo) Pin(t *testing.T, tag string) {
	t.Helper()
	f, _, _ := g.ReadFile(t.Context(), Slug, Path, "main")
	content, err := gitops.SetImageTag(f.Content, Image, tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.WriteFile(t.Context(), Slug, Path, "main", content, f.BlobSHA, "by hand"); err != nil {
		t.Fatal(err)
	}
}

func (g *Repo) Tag(t *testing.T) string {
	t.Helper()
	tag, err := gitops.ImageTag([]byte(g.Content[g.Head().SHA]), Image)
	if err != nil {
		t.Fatal(err)
	}
	return tag
}
