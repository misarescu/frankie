package configedit

import (
	"context"

	"github.com/misarescu/frankie/internal/snapshot"
)

// overlay is a snapshot.FileReader that shows a repo with a proposed change
// applied: the files the change writes read as written, and the ones it
// deletes as absent. A run started after the change merges reads exactly this,
// so validating through it is the snapshot's own check (D169).
type overlay struct {
	base  snapshot.FileReader
	files map[string]*[]byte // nil value: deleted
}

func newOverlay(base snapshot.FileReader, changes []File) overlay {
	o := overlay{base: base, files: make(map[string]*[]byte, len(changes))}
	for _, f := range changes {
		if f.Delete {
			o.files[f.Path] = nil
			continue
		}
		b := []byte(f.Content)
		o.files[f.Path] = &b
	}
	return o
}

func (o overlay) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	return o.base.ResolveRef(ctx, repo, ref)
}

func (o overlay) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	if content, ok := o.files[path]; ok {
		if content == nil {
			return nil, false, nil
		}
		return *content, true, nil
	}
	return o.base.FileAt(ctx, repo, path, ref)
}
