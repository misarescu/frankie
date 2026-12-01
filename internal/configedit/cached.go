package configedit

import "context"

// cached is a Repo that remembers the files it read, for one request: the
// checks of a run read the same few files for each workflow and role, and a
// request resolves them all (D169).
type cached struct {
	Repo
	files map[string]cachedFile
}

type cachedFile struct {
	content []byte
	found   bool
}

func newCached(r Repo) *cached { return &cached{Repo: r, files: map[string]cachedFile{}} }

func (c *cached) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	key := ref + ":" + path
	if f, ok := c.files[key]; ok {
		return f.content, f.found, nil
	}
	content, found, err := c.Repo.FileAt(ctx, repo, path, ref)
	if err != nil {
		return nil, false, err
	}
	c.files[key] = cachedFile{content: content, found: found}
	return content, found, nil
}

// reading returns the editor with a Repo that remembers the files one request
// reads.
func (e *Editor) reading() *Editor {
	c := *e
	c.Repo = newCached(e.Repo)
	return &c
}
