// Package configedit lets a person change a project's workflows and roles in
// the web UI (M14, D169). It shows what runs resolve (the built-ins and the
// repo's `.factory/`), validates a proposed change with the checks a run's
// snapshot makes (D39-D41) and, on save, writes the change as one commit on a
// new branch with a change request, for an issue that carries it through the
// project's gates, a person's approval and the merge queue.
package configedit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

// Paths of the files a change may write, relative to the repo root.
const (
	WorkflowsDir = snapshot.WorkflowsDir
	RolesDir     = snapshot.RolesDir
)

// Limits on a change: a person's edit, not a bulk import.
const (
	maxFiles     = 20
	maxFileBytes = 64 << 10
)

// Repo is what the editor needs of the repository's git host; the connection
// router satisfies it (invariant 7).
type Repo interface {
	ResolveRef(ctx context.Context, repo, ref string) (string, error)
	FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error)
	ListFiles(ctx context.Context, repo, sha string) (paths []string, complete bool, err error)
	CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error)
	OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (domain.OpenedChangeRequest, error)
}

// Models are what the platform serves, for the model checks of a run's start
// (D48): the providers and the model steps and roles without one use.
type Models struct {
	Providers config.Providers
	Default   string
}

// Editor reads and changes one deployment's projects' workflows and roles.
type Editor struct {
	Repo   Repo
	Issues Issues
	// Trackers and Writer put the issue that carries a change on the project's
	// tracker first when it numbers its own issues (D231); without them every
	// issue is a native one.
	Trackers tracker.Resolver
	Writer   IssueWriter
	// Models says what the platform serves, read at each validation so a
	// provider added in the UI (D166) validates at once; nil, or a catalog
	// without providers, leaves the model checks out, with a warning. An error
	// fails the validation, as it fails a run's start.
	Models func(ctx context.Context) (Models, error)
}

// Target is the project's repository a change applies to.
type Target struct {
	ProjectID  uuid.UUID
	Repo       string
	BaseBranch string
	// Member is set when Repo is a repository of the project other than its
	// primary: a change to it opens its change request there (D189).
	Member bool
}

// File is one file of a proposed change: its new content, or its removal.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Delete  bool   `json:"delete,omitempty"`
}

// Workflow is a workflow definition as runs resolve it.
type Workflow struct {
	Name string `json:"name"`
	// Path is where an edit is written: the repo's `.factory/workflows/<name>.yaml`.
	Path string `json:"path"`
	// Source is "repo" when the repo has its own file of this name and
	// "built-in" when the platform's definition runs.
	Source string `json:"source"`
	// Builtin is whether the platform has a definition of this name, so a repo
	// file replaces it.
	Builtin bool   `json:"builtin"`
	YAML    string `json:"yaml"`
	// Parsed is the definition with every default made explicit; absent when
	// the YAML does not parse. Error says why a definition cannot run.
	Parsed *config.Workflow `json:"parsed,omitempty"`
	Error  string           `json:"error,omitempty"`
	// Roles are the roles its steps use.
	Roles []string `json:"roles"`
	// UsedFor says which issues run it: the project's choice, the platform's
	// default for bugs, and the labels that select a built-in one.
	UsedFor []string `json:"used_for"`
}

// RoleView is a role without its prompt.
type RoleView struct {
	Name             string   `json:"name"`
	Version          int      `json:"version"`
	DefaultModel     string   `json:"default_model,omitempty"`
	DefaultHarness   string   `json:"default_harness,omitempty"`
	DefaultBudgetUSD float64  `json:"default_budget_usd,omitempty"`
	AllowedTools     []string `json:"allowed_tools,omitempty"`
	OpenIssue        bool     `json:"open_issue,omitempty"`
	OutputContract   string   `json:"output_contract,omitempty"`
}

func roleView(r config.Role) *RoleView {
	return &RoleView{Name: r.Name, Version: r.Version, DefaultModel: r.DefaultModel, DefaultHarness: r.DefaultHarness,
		DefaultBudgetUSD: r.DefaultBudgetUSD, AllowedTools: r.AllowedTools, OpenIssue: r.OpenIssue, OutputContract: r.OutputContract}
}

// Role is a role as runs resolve it.
type Role struct {
	Name string `json:"name"`
	// Path is where an edit is written: the repo's `.factory/roles/<name>.yaml`.
	Path    string `json:"path"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin"`
	YAML    string `json:"yaml"`
	// PromptPath is the system prompt's path in the repo, beside the role
	// file; Prompt is its text.
	PromptPath string    `json:"prompt_path,omitempty"`
	Prompt     string    `json:"prompt,omitempty"`
	Parsed     *RoleView `json:"parsed,omitempty"`
	Error      string    `json:"error,omitempty"`
	// UsedBy are the workflows whose steps run it.
	UsedBy []string `json:"used_by"`
}

// View is a project's effective workflows and roles at its base branch head.
type View struct {
	BaseBranch string     `json:"base_branch"`
	BaseSHA    string     `json:"base_sha"`
	Workflows  []Workflow `json:"workflows"`
	Roles      []Role     `json:"roles"`
	// Incomplete: the host did not list every file, so a repo workflow or role
	// may be missing from the lists.
	Incomplete bool `json:"incomplete,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

// listing is the names of the workflows and roles, and which of them the repo
// has its own file of.
type listing struct {
	workflows, roles         []string
	repoWorkflows, repoRoles map[string]bool
	complete                 bool
}

// list reads the names from the files of commit sha, with changes applied.
func (e *Editor) list(ctx context.Context, repo, sha string, changes []File) (listing, error) {
	paths, complete, err := e.Repo.ListFiles(ctx, repo, sha)
	if err != nil {
		return listing{}, fmt.Errorf("configedit: list files: %w", err)
	}
	set := map[string]bool{}
	for _, p := range paths {
		set[p] = true
	}
	for _, c := range changes {
		set[c.Path] = !c.Delete
	}
	l := listing{repoWorkflows: map[string]bool{}, repoRoles: map[string]bool{}, complete: complete}
	for p, present := range set {
		if !present {
			continue
		}
		if name, ok := nameIn(p, WorkflowsDir); ok {
			l.repoWorkflows[name] = true
		}
		if name, ok := nameIn(p, RolesDir); ok {
			l.repoRoles[name] = true
		}
	}
	l.workflows = union(workflows.Names(), l.repoWorkflows)
	l.roles = union(roles.Names(), l.repoRoles)
	return l, nil
}

// nameIn is the name of the definition file p directly in dir ("dir/name.yaml").
func nameIn(p, dir string) (string, bool) {
	if path.Dir(p) != dir || path.Ext(p) != ".yaml" {
		return "", false
	}
	name := strings.TrimSuffix(path.Base(p), ".yaml")
	return name, nameRE.MatchString(name)
}

func union(builtin []string, repo map[string]bool) []string {
	set := map[string]bool{}
	for _, n := range builtin {
		set[n] = true
	}
	for n := range repo {
		set[n] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// View lists the project's workflows and roles as a run started now would
// resolve them.
func (e *Editor) View(ctx context.Context, t Target) (View, error) {
	e = e.reading()
	sha, err := e.Repo.ResolveRef(ctx, t.Repo, t.BaseBranch)
	if err != nil {
		return View{}, fmt.Errorf("configedit: resolve %s@%s: %w", t.Repo, t.BaseBranch, err)
	}
	l, err := e.list(ctx, t.Repo, sha, nil)
	if err != nil {
		return View{}, err
	}
	project := e.project(ctx, t.Repo, sha)
	v := View{BaseBranch: t.BaseBranch, BaseSHA: sha, Incomplete: !l.complete}
	usedBy := map[string][]string{}
	for _, name := range l.workflows {
		w, err := e.workflow(ctx, t.Repo, sha, name, l.repoWorkflows[name], project)
		if err != nil {
			return View{}, err
		}
		for _, r := range w.Roles {
			usedBy[r] = append(usedBy[r], name)
		}
		v.Workflows = append(v.Workflows, w)
	}
	for _, name := range l.roles {
		r, err := e.role(ctx, t.Repo, sha, name, l.repoRoles[name])
		if err != nil {
			return View{}, err
		}
		r.UsedBy = usedBy[name]
		if r.UsedBy == nil {
			r.UsedBy = []string{}
		}
		v.Roles = append(v.Roles, r)
	}
	return v, nil
}

// project reads the repo's `.factory/config.yaml` at sha, for which issues run
// which workflow; a missing or invalid one is the defaults.
func (e *Editor) project(ctx context.Context, repo, sha string) config.Project {
	raw, found, err := e.Repo.FileAt(ctx, repo, config.ProjectConfigPath, sha)
	if err != nil || !found {
		return config.Project{}
	}
	p, err := config.ParseProject(raw, math.MaxInt)
	if err != nil {
		return config.Project{}
	}
	return p
}

// workflow resolves one definition.
func (e *Editor) workflow(ctx context.Context, repo, sha, name string, inRepo bool, project config.Project) (Workflow, error) {
	w := Workflow{Name: name, Path: path.Join(WorkflowsDir, name+".yaml"), Source: "built-in", Roles: []string{}, UsedFor: usedFor(project, name)}
	_, w.Builtin = builtinWorkflow(name)
	var raw []byte
	if inRepo {
		w.Source = "repo"
		b, found, err := e.Repo.FileAt(ctx, repo, w.Path, sha)
		if err != nil {
			return Workflow{}, fmt.Errorf("configedit: read %s: %w", w.Path, err)
		}
		if !found {
			return Workflow{}, fmt.Errorf("configedit: %s is listed but cannot be read", w.Path)
		}
		raw = b
	} else {
		b, err := workflows.Raw(name)
		if err != nil {
			return Workflow{}, err
		}
		raw = b
	}
	w.YAML = string(raw)
	if parsed, err := config.ParseWorkflow(raw); err == nil {
		w.Parsed = &parsed
		w.Roles = roleNames(parsed)
	}
	def, err := snapshot.ResolveDefinition(ctx, e.Repo, repo, sha, name)
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		w.Error = clean(err)
	case err != nil:
		return Workflow{}, fmt.Errorf("configedit: resolve workflow %s: %w", name, err)
	default:
		w.Parsed = &def.Workflow
	}
	return w, nil
}

func builtinWorkflow(name string) (config.Workflow, bool) {
	w, err := workflows.Get(name)
	return w, err == nil
}

// role resolves one role.
func (e *Editor) role(ctx context.Context, repo, sha, name string, inRepo bool) (Role, error) {
	r := Role{Name: name, Path: path.Join(RolesDir, name+".yaml"), Source: "built-in", UsedBy: []string{}}
	_, err := roles.Raw(name)
	r.Builtin = err == nil
	var raw []byte
	if inRepo {
		r.Source = "repo"
		b, found, err := e.Repo.FileAt(ctx, repo, r.Path, sha)
		if err != nil {
			return Role{}, fmt.Errorf("configedit: read %s: %w", r.Path, err)
		}
		if !found {
			return Role{}, fmt.Errorf("configedit: %s is listed but cannot be read", r.Path)
		}
		raw = b
		r.PromptPath, r.Prompt = e.promptOf(ctx, repo, sha, raw)
	} else {
		src, err := roles.Raw(name)
		if err != nil {
			return Role{}, err
		}
		raw, r.PromptPath, r.Prompt = src.YAML, src.PromptPath, string(src.Prompt)
	}
	r.YAML = string(raw)
	role, err := snapshot.RoleAt(ctx, e.Repo, repo, sha, name)
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		r.Error = clean(err)
	case err != nil:
		return Role{}, fmt.Errorf("configedit: resolve role %s: %w", name, err)
	default:
		r.Parsed = roleView(role)
	}
	return r, nil
}

// promptOf finds the system prompt a repo role file names, and reads it.
func (e *Editor) promptOf(ctx context.Context, repo, sha string, rawRole []byte) (promptPath, prompt string) {
	_, _ = config.ParseRole(rawRole, func(name string) ([]byte, error) {
		promptPath = name
		b, found, err := e.Repo.FileAt(ctx, repo, path.Join(RolesDir, name), sha)
		if err == nil && !found {
			err = errors.New("not found")
		}
		prompt = string(b)
		return b, err
	})
	return promptPath, prompt
}

// roleNames lists the roles a workflow's steps use, in order of first use.
func roleNames(w config.Workflow) []string {
	names := []string{}
	add := func(s config.Step) {
		if s.Agent != nil && !slices.Contains(names, s.Agent.RoleName()) {
			names = append(names, s.Agent.RoleName())
		}
	}
	for _, s := range w.Steps {
		add(s)
		for _, b := range s.Parallel {
			add(b)
		}
	}
	return names
}

// usedFor says which issues run the workflow called name in a project.
func usedFor(p config.Project, name string) []string {
	out := []string{}
	// A project naming a workflow by an old name (D269) uses the one it is an
	// alias of: both a repo's file under the old name and the built-in match.
	is := func(n string) bool { return n == name || workflows.Canonical(n) == name }
	if is(cmp.Or(p.Workflow, workflows.Default)) {
		out = append(out, "issues")
	}
	types := make([]string, 0, len(p.Workflows))
	for t := range p.Workflows {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, t := range types {
		if is(p.Workflows[t]) {
			out = append(out, t+" issues")
		}
	}
	if _, set := p.Workflows["bug"]; !set && is(workflows.DefaultFor("bug")) && p.Workflow == "" {
		out = append(out, "bug issues")
	}
	for _, label := range []string{domain.LabelFlagCleanup, domain.LabelConfigChange, domain.LabelVerifyMap, domain.LabelVerifyMaintain} {
		if workflows.ForLabels([]string{label}) == name {
			out = append(out, "issues labelled "+label)
		}
	}
	return out
}

// clean shortens an error from the snapshot's checks for a person to read.
func clean(err error) string {
	msg := strings.TrimPrefix(err.Error(), "snapshot: ")
	return strings.TrimPrefix(msg, snapshot.ErrInvalid.Error()+": ")
}
