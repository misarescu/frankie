package configedit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

// Problem is something wrong with a proposed change, at a file of it.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Change is what a proposed change does to one file.
type Change struct {
	Path string `json:"path"`
	// Action is add, modify or delete; a file that already reads as proposed is
	// not listed.
	Action string `json:"action"`
}

// Parsed is a proposed file as it parses, so the editor can draw the step
// graph or fill the role's fields while a person types, even when the change
// does not pass yet.
type Parsed struct {
	Workflow *config.Workflow `json:"workflow,omitempty"`
	Role     *RoleView        `json:"role,omitempty"`
}

// Result is the outcome of validating a proposed change against a base commit.
type Result struct {
	OK       bool      `json:"ok"`
	BaseSHA  string    `json:"base_sha"`
	Problems []Problem `json:"problems"`
	Warnings []string  `json:"warnings"`
	Changes  []Change  `json:"changes"`
	// Parsed is each proposed workflow and role file that parses, by path.
	Parsed map[string]Parsed `json:"parsed"`
}

// InvalidError is a change that did not pass validation.
type InvalidError struct{ Problems []Problem }

func (e *InvalidError) Error() string {
	msgs := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		msgs[i] = p.Path + ": " + p.Message
	}
	return "invalid change: " + strings.Join(msgs, "; ")
}

var promptRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*\.md$`)

// checkPaths refuses what the editor does not write: only workflow and role
// files and the prompts beside roles (never `.factory/config.yaml` or the
// protected-paths list), by clean paths, of bounded size.
func checkPaths(files []File) []Problem {
	var ps []Problem
	add := func(p, format string, args ...any) {
		ps = append(ps, Problem{Path: p, Message: fmt.Sprintf(format, args...)})
	}
	if len(files) == 0 {
		return []Problem{{Message: "the change has no files"}}
	}
	if len(files) > maxFiles {
		return []Problem{{Message: fmt.Sprintf("the change has %d files, at most %d", len(files), maxFiles)}}
	}
	seen := map[string]bool{}
	for _, f := range files {
		switch {
		case seen[f.Path]:
			add(f.Path, "the change names this file twice")
			continue
		case path.Clean(f.Path) != f.Path || strings.HasPrefix(f.Path, "/") || strings.Contains(f.Path, ".."):
			add(f.Path, "is not a clean path inside the repository")
			continue
		}
		seen[f.Path] = true
		if _, ok := nameIn(f.Path, WorkflowsDir); !ok {
			if _, ok := nameIn(f.Path, RolesDir); !ok && !isPrompt(f.Path) {
				add(f.Path, "the editor writes workflows (%s/<name>.yaml), roles (%s/<name>.yaml) and role prompts (%s/**/*.md) only", WorkflowsDir, RolesDir, RolesDir)
				continue
			}
		}
		switch {
		case f.Delete && f.Content != "":
			add(f.Path, "a deleted file has no content")
		case len(f.Content) > maxFileBytes:
			add(f.Path, "is larger than %d bytes", maxFileBytes)
		case !f.Delete && strings.TrimSpace(f.Content) == "":
			add(f.Path, "is empty; delete it to remove it")
		}
	}
	return ps
}

func isPrompt(p string) bool {
	rel, ok := strings.CutPrefix(p, RolesDir+"/")
	return ok && promptRE.MatchString(rel)
}

// Validate checks a proposed change the way a run started after it merged
// would: each workflow it writes, and each workflow that uses a role it
// writes, is parsed, resolved with its roles (harness, tools, models) and
// checked against what the platform serves and the interpreter runs (D39-D41,
// D48). It also classifies what the change does to each file.
func (e *Editor) Validate(ctx context.Context, t Target, files []File) (Result, error) {
	sha, err := e.Repo.ResolveRef(ctx, t.Repo, t.BaseBranch)
	if err != nil {
		return Result{}, fmt.Errorf("configedit: resolve %s@%s: %w", t.Repo, t.BaseBranch, err)
	}
	return e.validateAt(ctx, t, sha, files)
}

func (e *Editor) validateAt(ctx context.Context, t Target, sha string, files []File) (Result, error) {
	e = e.reading()
	res := Result{BaseSHA: sha, Problems: []Problem{}, Warnings: []string{}, Changes: []Change{}, Parsed: map[string]Parsed{}}
	if res.Problems = append(res.Problems, checkPaths(files)...); len(res.Problems) > 0 {
		return res, nil
	}
	changes, err := e.classify(ctx, t.Repo, sha, files)
	if err != nil {
		return Result{}, err
	}
	res.Changes = changes
	ov := newOverlay(e.Repo, files)
	l, err := e.list(ctx, t.Repo, sha, files)
	if err != nil {
		return Result{}, err
	}
	if !l.complete {
		res.Warnings = append(res.Warnings, "the git host did not list every file, so a workflow of the repo may be missing from the checks")
	}
	var models Models
	if e.Models != nil {
		if models, err = e.Models(ctx); err != nil {
			return Result{}, fmt.Errorf("configedit: read the platform's models: %w", err)
		}
	}
	if len(models.Providers) == 0 {
		res.Warnings = append(res.Warnings, "the platform's models are not known here, so the models are not checked against what it serves")
	}
	problem := func(p string, err error) { res.Problems = append(res.Problems, Problem{Path: p, Message: clean(err)}) }

	// Roles first: what changed in a role, whether its file or its prompt.
	changedRoles := map[string]bool{}
	for _, f := range files {
		if name, ok := nameIn(f.Path, RolesDir); ok {
			changedRoles[name] = true
		}
	}
	for _, f := range files {
		if !isPrompt(f.Path) {
			continue
		}
		rel := strings.TrimPrefix(f.Path, RolesDir+"/")
		for name := range l.repoRoles {
			if raw, found, err := ov.FileAt(ctx, t.Repo, path.Join(RolesDir, name+".yaml"), sha); err == nil && found && bytes.Contains(raw, []byte(rel)) {
				changedRoles[name] = true
			}
		}
	}
	for _, f := range files {
		if _, ok := nameIn(f.Path, RolesDir); ok && !f.Delete {
			if role, err := parseRoleFile(ctx, ov, t.Repo, sha, f); err == nil {
				res.Parsed[f.Path] = Parsed{Role: roleView(role)}
			}
		}
	}
	roleNamesChanged := make([]string, 0, len(changedRoles))
	for name := range changedRoles {
		roleNamesChanged = append(roleNamesChanged, name)
	}
	slices.Sort(roleNamesChanged)
	for _, name := range roleNamesChanged {
		if _, err := roles.Raw(name); err != nil && !l.repoRoles[name] {
			continue // a role the change removes: the workflows that run it say so
		}
		role, err := snapshot.RoleAt(ctx, ov, t.Repo, sha, name)
		switch {
		case errors.Is(err, snapshot.ErrInvalid):
			problem(path.Join(RolesDir, name+".yaml"), err)
			continue
		case err != nil:
			return Result{}, fmt.Errorf("configedit: resolve role %s: %w", name, err)
		}
		if ref := role.DefaultModel; ref != "" && len(models.Providers) > 0 && !models.Providers.Serves(ref) {
			problem(path.Join(RolesDir, name+".yaml"), fmt.Errorf("default_model %s is not served by this platform's providers", ref))
		}
	}

	// Then the workflows: those written, and those that run a changed role.
	changedWorkflows := map[string]bool{}
	writes := map[string]bool{} // the workflow files the change writes
	for _, f := range files {
		if name, ok := nameIn(f.Path, WorkflowsDir); ok {
			changedWorkflows[name] = true
			writes[f.Path] = true
		}
	}
	for _, name := range l.workflows {
		if changedWorkflows[name] {
			continue
		}
		raw, found, err := ov.FileAt(ctx, t.Repo, path.Join(WorkflowsDir, name+".yaml"), sha)
		if err != nil {
			return Result{}, err
		}
		var w config.Workflow
		if found {
			w, err = config.ParseWorkflow(raw)
		} else {
			w, err = workflows.Get(name) // the platform's definition runs
		}
		if err == nil && usesAny(w, changedRoles) {
			changedWorkflows[name] = true
		}
	}
	for _, name := range l.workflows {
		if !changedWorkflows[name] {
			continue
		}
		wfPath := path.Join(WorkflowsDir, name+".yaml")
		for _, f := range files {
			if f.Path == wfPath && !f.Delete {
				if w, err := config.ParseWorkflow([]byte(f.Content)); err == nil {
					res.Parsed[wfPath] = Parsed{Workflow: &w}
				}
			}
		}
		def, problems, err := checkWorkflow(ctx, ov, t.Repo, sha, name, models)
		if err != nil {
			return Result{}, err
		}
		if def != nil {
			if _, ok := res.Parsed[wfPath]; ok {
				res.Parsed[wfPath] = Parsed{Workflow: &def.Workflow}
			}
		}
		if len(problems) == 0 {
			continue
		}
		// A workflow the change does not write that already failed before it is
		// not the change's doing: say so, but do not hold the change for it.
		if !writes[wfPath] {
			if _, before, err := checkWorkflow(ctx, e.Repo, t.Repo, sha, name, models); err != nil {
				return Result{}, err
			} else if len(before) > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s already fails without this change: %s", wfPath, clean(before[0])))
				continue
			}
		}
		for _, err := range problems {
			problem(wfPath, err)
		}
	}
	// A workflow the change removes must not be one the project still names: a
	// run of it would find nothing. A repo copy of a built-in is no such case,
	// since removing it brings the platform's definition back.
	project := e.project(ctx, t.Repo, sha)
	for _, f := range files {
		name, ok := nameIn(f.Path, WorkflowsDir)
		if !ok || !f.Delete {
			continue
		}
		if _, builtin := builtinWorkflow(name); builtin {
			continue
		}
		if _, found, err := e.Repo.FileAt(ctx, t.Repo, f.Path, sha); err != nil {
			return Result{}, fmt.Errorf("configedit: read %s: %w", f.Path, err)
		} else if !found {
			continue
		}
		if used := usedFor(project, name); len(used) > 0 {
			problem(f.Path, fmt.Errorf("cannot be removed: %s still runs it, as .factory/config.yaml says; change that file first", strings.Join(used, " and ")))
		}
	}
	res.OK = len(res.Problems) == 0
	return res, nil
}

// checkWorkflow resolves the workflow called name as a run would and checks
// what the interpreter runs and the platform serves. It returns the
// definition when it resolved, and what is wrong with it; an error is a
// failure to read.
func checkWorkflow(ctx context.Context, r snapshot.FileReader, repo, sha, name string, models Models) (*snapshot.Definition, []error, error) {
	def, err := snapshot.ResolveDefinition(ctx, r, repo, sha, name)
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		return nil, []error{err}, nil
	case err != nil:
		return nil, nil, fmt.Errorf("configedit: resolve workflow %s: %w", name, err)
	}
	var problems []error
	if err := workflow.CheckSupported(def.Workflow); err != nil {
		problems = append(problems, err)
	}
	if len(models.Providers) > 0 {
		if err := config.CheckModels(def.Workflow, def.Roles, models.Default, models.Providers); err != nil {
			problems = append(problems, err)
		}
	}
	// A gate that selects suites must find them in the project's `checks`
	// (D242). A project config that does not parse is its own problem, not the
	// workflow's.
	raw, found, err := r.FileAt(ctx, repo, config.ProjectConfigPath, sha)
	if err != nil {
		return nil, nil, fmt.Errorf("configedit: read %s: %w", config.ProjectConfigPath, err)
	}
	var project config.Project
	if found {
		project, err = config.ParseProject(raw, math.MaxInt)
	}
	if err == nil {
		if err := def.Workflow.CheckSuites(project.Suites()); err != nil {
			problems = append(problems, err)
		}
	}
	return &def, problems, nil
}

// parseRoleFile parses a role file of the change on its own, for its fields.
func parseRoleFile(ctx context.Context, ov overlay, repo, sha string, f File) (config.Role, error) {
	return config.ParseRole([]byte(f.Content), func(name string) ([]byte, error) {
		b, found, err := ov.FileAt(ctx, repo, path.Join(RolesDir, name), sha)
		if err == nil && !found {
			err = fmt.Errorf("%s not found", path.Join(RolesDir, name))
		}
		return b, err
	})
}

// usesAny reports whether a workflow's steps run one of the roles.
func usesAny(w config.Workflow, roles map[string]bool) bool {
	for _, name := range roleNames(w) {
		if roles[name] {
			return true
		}
	}
	return false
}

// classify says what the change does to each file against the base commit; a
// file that already reads as proposed is left out.
func (e *Editor) classify(ctx context.Context, repo, sha string, files []File) ([]Change, error) {
	out := []Change{}
	for _, f := range files {
		cur, found, err := e.Repo.FileAt(ctx, repo, f.Path, sha)
		if err != nil {
			return nil, fmt.Errorf("configedit: read %s: %w", f.Path, err)
		}
		switch {
		case f.Delete && found:
			out = append(out, Change{Path: f.Path, Action: "delete"})
		case f.Delete:
		case !found:
			out = append(out, Change{Path: f.Path, Action: "add"})
		case string(cur) != f.Content:
			out = append(out, Change{Path: f.Path, Action: "modify"})
		}
	}
	return out, nil
}
