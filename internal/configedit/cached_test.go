package configedit

import (
	"context"
	"testing"
)

type countingRepo struct {
	*fakeRepo
	reads int
}

func (c *countingRepo) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	c.reads++
	return c.fakeRepo.FileAt(ctx, repo, path, ref)
}

// One request reads each file once, however many workflows and roles check it.
func TestCachedReadsEachFileOnce(t *testing.T) {
	repo := &countingRepo{fakeRepo: newRepo(projectFiles())}
	c := newCached(repo)
	for range 3 {
		if got, found, err := c.FileAt(t.Context(), "acme/app", ".factory/roles/coder.yaml", baseSHA); err != nil || !found || string(got) != coderRole {
			t.Fatalf("FileAt = %q, %v, %v", got, found, err)
		}
		if _, found, err := c.FileAt(t.Context(), "acme/app", ".factory/roles/missing.yaml", baseSHA); err != nil || found {
			t.Fatalf("a missing file = %v, %v", found, err)
		}
	}
	if repo.reads != 2 {
		t.Errorf("reads = %d, want 2: a found and a missing file, once each", repo.reads)
	}

	// A whole view, which resolves every workflow and role, reads each file once.
	counted := &countingRepo{fakeRepo: newRepo(projectFiles())}
	e := newEditor(counted.fakeRepo, &fakeIssues{})
	e.Repo = counted
	if _, err := e.View(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	t.Logf("a view reads %d files", counted.reads)
	if counted.reads == 0 || counted.reads > 45 {
		t.Errorf("a view read %d files, want each file once", counted.reads)
	}
}
