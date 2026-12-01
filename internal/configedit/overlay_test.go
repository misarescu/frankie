package configedit

import "testing"

// A run that starts after a change merges reads the repo as the overlay shows
// it: written files as written, deleted files absent, the rest untouched.
func TestOverlay(t *testing.T) {
	repo := newRepo(map[string]string{"a.yaml": "old", "b.yaml": "keep", "c.yaml": "gone"})
	ov := newOverlay(repo, []File{{Path: "a.yaml", Content: "new"}, {Path: "c.yaml", Delete: true}, {Path: "d.yaml", Content: "added"}})
	for path, want := range map[string]string{"a.yaml": "new", "b.yaml": "keep", "d.yaml": "added"} {
		got, found, err := ov.FileAt(t.Context(), "acme/app", path, baseSHA)
		if err != nil || !found || string(got) != want {
			t.Errorf("%s = %q, %v, %v; want %q", path, got, found, err, want)
		}
	}
	if _, found, _ := ov.FileAt(t.Context(), "acme/app", "c.yaml", baseSHA); found {
		t.Error("a deleted file is still there")
	}
	if _, found, _ := ov.FileAt(t.Context(), "acme/app", "missing.yaml", baseSHA); found {
		t.Error("a file nobody wrote appeared")
	}
	if sha, err := ov.ResolveRef(t.Context(), "acme/app", "main"); err != nil || sha != baseSHA {
		t.Errorf("ResolveRef = %q, %v", sha, err)
	}
	if string(repo.files["a.yaml"]) != "old" {
		t.Error("the overlay changed the repo it covers")
	}
}
