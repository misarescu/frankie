package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RepoResult is what Publish did in one repository of a Set.
type RepoResult struct {
	Dir       string `json:"dir"`
	Branch    string `json:"branch"`
	CommitSHA string `json:"commit_sha"`
	Pushed    bool   `json:"pushed"`
}

// Set is a step's checkouts of several repositories (M15), each in its own
// directory next to the others. Each is prepared and published like a single
// Workspace.
type Set struct {
	members []member
}

type member struct {
	dir string // directory name, the last element of the checkout's path
	ws  *Workspace
}

// ValidDir reports why name cannot be a directory name under the workspace
// root: it must be one plain path segment.
func ValidDir(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("workspace: dir %q is not a directory name", name)
	case strings.ContainsAny(name, `/\`+"\x00"):
		return fmt.Errorf("workspace: dir %q must be a single path segment", name)
	}
	return nil
}

// PrepareSet prepares each config's checkout, in order. Every Dir must have a
// valid, distinct last element. When one fails, the checkouts made so far are
// removed, so a retried start finds the root as it was.
func PrepareSet(ctx context.Context, cfgs []Config) (*Set, error) {
	if len(cfgs) == 0 {
		return nil, errors.New("workspace: a set needs at least one checkout")
	}
	seen := map[string]bool{}
	for _, c := range cfgs {
		name := filepath.Base(c.Dir)
		if err := ValidDir(name); err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, fmt.Errorf("workspace: dir %q is used twice", name)
		}
		seen[name] = true
	}
	s := &Set{}
	for _, c := range cfgs {
		ws, err := Prepare(ctx, c)
		if err != nil {
			for _, m := range s.members {
				_ = os.RemoveAll(m.ws.cfg.Dir)
			}
			return nil, fmt.Errorf("%s: %w", filepath.Base(c.Dir), err)
		}
		s.members = append(s.members, member{dir: filepath.Base(c.Dir), ws: ws})
	}
	return s, nil
}

// Branch is the first checkout's branch, which is every checkout's.
func (s *Set) Branch() string { return s.members[0].ws.Branch() }

// Publish publishes every checkout, whether or not an earlier one failed, so
// the work of the others is kept. The result lists each repository in the
// order of the set, takes the first one's commit, is pushed when any was, and
// carries every file diff with its path prefixed by the repository's
// directory. It is returned with the error when some failed.
func (s *Set) Publish(ctx context.Context) (Result, error) {
	var res Result
	var errs []error
	for i, m := range s.members {
		r, err := m.ws.Publish(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m.dir, err))
			r = Result{CommitSHA: m.ws.BaseSHA()}
		}
		if i == 0 {
			res.CommitSHA = r.CommitSHA
		}
		res.Pushed = res.Pushed || r.Pushed
		res.Truncated = res.Truncated || r.Truncated
		for _, d := range r.Diffs {
			d.Path = m.dir + "/" + d.Path
			res.Diffs = append(res.Diffs, d)
		}
		res.Repos = append(res.Repos, RepoResult{Dir: m.dir, Branch: m.ws.Branch(), CommitSHA: r.CommitSHA, Pushed: r.Pushed})
	}
	return res, errors.Join(errs...)
}
