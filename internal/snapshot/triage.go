package snapshot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/workflows"
)

// TriageName is the name of the definition triage runs, as recorded on its Run
// ("triage@1").
const TriageName = "triage"

// triageDefinition is what triage runs (D220, D270): one read-only agent step
// with the triage role. Like refinement and planning it is not a workflow
// projects can select.
const triageDefinition = `
name: ` + TriageName + `
version: 1
steps:
  - id: triage
    agent: {role: triage}
`

// FileLister lists the files of a repo at a commit. A FileReader that is one
// lets triage find the workflows a repo marks selectable; the git router is.
type FileLister interface {
	ListFiles(ctx context.Context, repo, sha string) (paths []string, complete bool, err error)
}

// Triage is what starting an issue's triage needs, read at one commit (D270).
type Triage struct {
	// Snapshot is what the triage run executes: triage@1 with the triage role
	// (the repo's `.factory/roles/triage.yaml` when it has one, else the
	// built-in).
	Snapshot Snapshot
	// Candidates are the workflows triage may pick: the built-in ones marked
	// selectable and the repo's own `.factory/workflows/*.yaml` that are, a
	// repo file replacing the built-in of its name. By name.
	Candidates []domain.TriageCandidate
	// Fallback is the workflow the issue runs when triage fails: the one it
	// would have run without triage.
	Fallback string
}

// ResolveTriage reads what the triage of an issue of issueType in repo needs,
// at the head of baseBranch: its snapshot, the candidates and the fallback.
func ResolveTriage(ctx context.Context, r FileReader, repo, baseBranch, issueType string) (Triage, error) {
	rd, err := open(ctx, r, repo, baseBranch)
	if err != nil {
		return Triage{}, err
	}
	project, err := rd.project()
	if err != nil {
		return Triage{}, err
	}
	snap, err := rd.ownSnapshot(project, triageDefinition, config.ResolveTriageRoles)
	if err != nil {
		return Triage{}, err
	}
	candidates, err := rd.triageCandidates(project)
	if err != nil {
		return Triage{}, err
	}
	return Triage{Snapshot: snap, Candidates: candidates,
		Fallback: workflows.Canonical(cmp.Or(project.WorkflowFor(issueType), workflows.DefaultFor(issueType)))}, nil
}

// triageCandidates lists the selectable workflows at the reader's commit that
// the project can run: one whose roles do not resolve, or whose command gates
// select a test suite the project does not declare (a perf playbook's `bench`
// suite, say), is left out, so triage never picks a workflow its run would
// refuse (D270).
func (rd *reader) triageCandidates(project config.Project) ([]domain.TriageCandidate, error) {
	by := map[string]string{}
	for _, name := range workflows.Names() {
		w, err := workflows.Get(name)
		if err != nil {
			return nil, fmt.Errorf("snapshot: %w", err) // a platform bug, not the repo's
		}
		if w.Selectable {
			by[name] = w.Description
		}
	}
	if lister, ok := rd.r.(FileLister); ok {
		paths, _, err := lister.ListFiles(rd.ctx, rd.repo, rd.sha)
		if err != nil {
			return nil, fmt.Errorf("snapshot: list files of %s@%s: %w", rd.repo, rd.sha, err)
		}
		for _, p := range paths {
			if path.Dir(p) != WorkflowsDir || path.Ext(p) != ".yaml" {
				continue
			}
			name := strings.TrimSuffix(path.Base(p), ".yaml")
			raw, found, err := rd.read(p)
			if err != nil {
				return nil, fmt.Errorf("snapshot: %w", err)
			}
			// A file that does not parse fails the run that picks it, visibly;
			// it is not a candidate, and it does not hide a built-in one.
			w, perr := config.ParseWorkflow(raw)
			if !found || perr != nil || w.Name != name {
				continue
			}
			// The repo's file replaces the built-in of its name, selectable or
			// not (D269): a repo that turns it off removes it.
			delete(by, name)
			if w.Selectable {
				by[name] = w.Description
			}
		}
	}
	out := make([]domain.TriageCandidate, 0, len(by))
	suites := project.Suites()
	for name, d := range by {
		def, err := rd.definition(name)
		if errors.Is(err, ErrInvalid) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if def.Workflow.CheckSuites(suites) != nil {
			continue
		}
		out = append(out, domain.TriageCandidate{Name: name, Description: d})
	}
	slices.SortFunc(out, func(a, b domain.TriageCandidate) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}
