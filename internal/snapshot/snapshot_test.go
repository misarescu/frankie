package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
)

const baseSHA = "1111111111111111111111111111111111111111"

// repo is a fake FileReader holding one commit; it fails reads of paths in broken.
type repo struct {
	files  map[string]string
	broken map[string]bool
	reads  []string // refs files were read at
}

func (r *repo) ResolveRef(_ context.Context, _, ref string) (string, error) {
	if ref != "main" {
		return "", errors.New("unknown ref " + ref)
	}
	return baseSHA, nil
}

func (r *repo) FileAt(_ context.Context, _, path, ref string) ([]byte, bool, error) {
	r.reads = append(r.reads, ref)
	if r.broken[path] {
		return nil, false, errors.New("github: 502")
	}
	s, ok := r.files[path]
	return []byte(s), ok, nil
}

const loopWorkflow = `
name: fast
version: 4
steps:
  - id: implement
    agent: {role: coder}
  - id: checks
    gate: {type: command, run: ["mise run test"], onFail: {goto: implement, maxLoops: 2}}
  - id: open
    action: change-request.open
`

func TestResolveBuiltIn(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "workflow: default-build\n"}}
	s, err := Resolve(t.Context(), r, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != "built-in" || s.Workflow.Name != "feature" || s.BaseSHA != baseSHA || s.Version() != "feature@5" {
		t.Errorf("snapshot = %+v", s)
	}
	if s.Roles["coder"].SystemPrompt == "" || s.Roles["code-reviewer"].OutputContract == "" || len(s.Roles) != 2 {
		t.Errorf("roles = %+v", s.Roles)
	}
	for _, ref := range r.reads {
		if ref != baseSHA {
			t.Errorf("read at %q; every file must be read at the resolved commit", ref)
		}
	}
}

func TestResolveRepoDefinitionAndRole(t *testing.T) {
	r := &repo{files: map[string]string{
		".factory/config.yaml":         "workflow: fast\nservices: [postgres:17]\n",
		".factory/workflows/fast.yaml": loopWorkflow,
		// The repo replaces the built-in coder.
		".factory/roles/coder.yaml":       "name: coder\nversion: 7\nsystem_prompt_file: prompts/coder.md\n",
		".factory/roles/prompts/coder.md": "Write Go like we do.\n",
		".factory/protected-paths.yaml":   "paths: [deploy/**/networkpolicy*]\n",
	}}
	s, err := Resolve(t.Context(), r, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != ".factory/workflows/fast.yaml" || s.Version() != "fast@4" {
		t.Errorf("source %q version %q", s.Source, s.Version())
	}
	if c := s.Roles["coder"]; c.Version != 7 || c.SystemPrompt != "Write Go like we do.\n" {
		t.Errorf("coder = %+v", c)
	}
	if !slices.Contains(s.ProtectedPaths, "deploy/**/networkpolicy*") || !slices.Contains(s.ProtectedPaths, ".factory/**") {
		t.Errorf("protected paths = %v (the repo's added to the defaults)", s.ProtectedPaths)
	}

	// Invariant 4: the snapshot travels as JSON in the workflow input.
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back Snapshot
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, back) {
		t.Errorf("JSON round trip changed the snapshot:\n%s", b)
	}
}

func TestResolveDefaultsToTheBuiltInWorkflow(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no project config":       {},
		"config without workflow": {".factory/config.yaml": "services: [redis:7]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Resolve(t.Context(), &repo{files: files}, "acme/app", "main")
			if err != nil {
				t.Fatal(err)
			}
			if s.Source != "built-in" || s.Workflow.Name != "feature" || len(s.Roles) != 2 || !slices.Equal(s.ProtectedPaths, config.DefaultProtectedPaths) {
				t.Errorf("snapshot = %+v", s)
			}
		})
	}
	// A repo may still replace the default definition with its own of that name.
	s, err := Resolve(t.Context(), &repo{files: map[string]string{
		".factory/workflows/feature.yaml": strings.Replace(loopWorkflow, "name: fast", "name: feature", 1)}}, "acme/app", "main")
	if err != nil || s.Source != ".factory/workflows/feature.yaml" {
		t.Errorf("repo feature: %+v, %v", s, err)
	}
}

// M21 (D269): default-build is an alias of feature. A repo's own file under the
// old name still wins when the project names it, and is not read otherwise.
func TestResolveDefaultBuildAlias(t *testing.T) {
	own := map[string]string{".factory/workflows/default-build.yaml": strings.Replace(loopWorkflow, "name: fast", "name: default-build", 1)}
	s, err := Resolve(t.Context(), &repo{files: map[string]string{".factory/config.yaml": "workflow: default-build\n"}}, "acme/app", "main")
	if err != nil || s.Workflow.Name != "feature" || s.Source != "built-in" {
		t.Errorf("workflow: default-build with no repo file: %q from %q, %v; want the built-in feature", s.Workflow.Name, s.Source, err)
	}
	own[".factory/config.yaml"] = "workflow: default-build\n"
	if s, err = Resolve(t.Context(), &repo{files: own}, "acme/app", "main"); err != nil || s.Source != ".factory/workflows/default-build.yaml" {
		t.Errorf("repo default-build named by the project: %q from %q, %v; want the repo's file", s.Workflow.Name, s.Source, err)
	}
	// The repo's feature.yaml answers a request for the old name too.
	feat := map[string]string{".factory/config.yaml": "workflow: default-build\n", ".factory/workflows/feature.yaml": strings.Replace(loopWorkflow, "name: fast", "name: feature", 1)}
	if s, err = Resolve(t.Context(), &repo{files: feat}, "acme/app", "main"); err != nil || s.Source != ".factory/workflows/feature.yaml" {
		t.Errorf("repo feature requested as default-build: %q from %q, %v", s.Workflow.Name, s.Source, err)
	}
	delete(own, ".factory/config.yaml")
	if s, err = Resolve(t.Context(), &repo{files: own}, "acme/app", "main"); err != nil || s.Workflow.Name != "feature" || s.Source != "built-in" {
		t.Errorf("an unnamed default ignores the repo's default-build.yaml: %q from %q, %v", s.Workflow.Name, s.Source, err)
	}
}

// M21 (D269): a workflow:<name> label picks the workflow over every other
// selection; an unknown name fails the run visibly as ErrInvalid.
func TestResolveForLabelsWorkflowLabel(t *testing.T) {
	files := map[string]string{
		".factory/config.yaml":         "workflow: fast\nworkflows: {task: fast}\n",
		".factory/workflows/fast.yaml": loopWorkflow,
	}
	resolve := func(typ string, labels ...string) (Snapshot, error) {
		return ResolveForLabels(t.Context(), &repo{files: files}, "acme/app", "main", typ, labels, nil)
	}
	for _, tc := range []struct {
		name   string
		typ    string
		labels []string
		want   string
	}{
		{"over the project's setting", "task", []string{"workflow:bug-fix"}, "bug-fix"},
		{"case-insensitive", "task", []string{"Workflow:Bug-Fix"}, "bug-fix"},
		{"over a built-in label", "task", []string{"flag-cleanup", "workflow:bug-fix"}, "bug-fix"},
		{"the old name", "task", []string{"workflow:default-build"}, "feature"},
		{"a repo's own", "bug", []string{"workflow:fast"}, "fast"},
		{"no label: the project's", "task", []string{"factory"}, "fast"},
	} {
		if s, err := resolve(tc.typ, tc.labels...); err != nil || s.Workflow.Name != tc.want {
			t.Errorf("%s: workflow %q, %v; want %s", tc.name, s.Workflow.Name, err, tc.want)
		}
	}
	if _, err := resolve("task", "workflow:nope"); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown workflow label: %v, want ErrInvalid", err)
	}
}

// M21 (D270): the workflow triage picked wins over the project's setting and
// the platform's default for the type, but not over a label.
func TestResolveForRepositoryTriagePick(t *testing.T) {
	files := map[string]string{
		".factory/config.yaml":         "workflow: fast\nworkflows: {task: fast}\n",
		".factory/workflows/fast.yaml": loopWorkflow,
	}
	resolve := func(typ, picked string, labels ...string) (Snapshot, error) {
		return ResolveForRepository(t.Context(), &repo{files: files}, "acme/app", "main", "", "", typ, labels, picked, nil)
	}
	for _, tc := range []struct {
		name        string
		typ, picked string
		labels      []string
		want        string
	}{
		{"over the project's setting", "task", "bug-fix", nil, "bug-fix"},
		{"over the default for a bug", "bug", "feature", nil, "feature"},
		{"a label first", "task", "feature", []string{"workflow:bug-fix"}, "bug-fix"},
		{"a built-in label first", "task", "feature", []string{"flag-cleanup"}, "flag-cleanup"},
		{"nothing picked: the project's", "task", "", nil, "fast"},
	} {
		if s, err := resolve(tc.typ, tc.picked, tc.labels...); err != nil || s.Workflow.Name != tc.want {
			t.Errorf("%s: workflow %q, %v; want %s", tc.name, s.Workflow.Name, err, tc.want)
		}
	}
	if _, err := resolve("task", "nope"); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown pick: %v, want ErrInvalid", err)
	}
}

// M6 (D94): an issue's type picks the project's definition for that type,
// else the project's, else the platform's.
func TestResolveForIssueType(t *testing.T) {
	files := map[string]string{
		".factory/config.yaml":            "workflow: fast\nworkflows: {bug: careful}\n",
		".factory/workflows/fast.yaml":    loopWorkflow,
		".factory/workflows/careful.yaml": strings.Replace(loopWorkflow, "name: fast", "name: careful", 1),
	}
	for typ, want := range map[string]string{"bug": "careful", "task": "fast", "": "fast"} {
		s, err := ResolveFor(t.Context(), &repo{files: files}, "acme/app", "main", typ, nil)
		if err != nil || s.Workflow.Name != want {
			t.Errorf("%q: workflow %q, %v; want %q", typ, s.Workflow.Name, err, want)
		}
	}
	// D96: without a project setting, a bug runs the built-in bug-fix with
	// its built-in roles, and a task the default.
	s, err := ResolveFor(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main", "bug", nil)
	if err != nil || s.Workflow.Name != "bug-fix" || s.Roles["bug-investigator"].OutputContract != config.ContractBugFindings {
		t.Errorf("a bug without a project setting: %q, %v", s.Workflow.Name, err)
	}
	if s, err := ResolveFor(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main", "task", nil); err != nil || s.Workflow.Name != "feature" {
		t.Errorf("a task without a project setting: %q, %v", s.Workflow.Name, err)
	}
}

// M13 (D163): the flag-cleanup label selects the built-in flag-cleanup
// workflow over what the project names; a repo's own definition of that name
// still replaces it, and other labels change nothing.
func TestResolveForLabelsSelectsFlagCleanup(t *testing.T) {
	files := map[string]string{
		".factory/config.yaml":         "workflow: fast\nworkflows: {task: fast}\n",
		".factory/workflows/fast.yaml": loopWorkflow,
	}
	labels := []string{"factory", "task", "no-flag", "flag-cleanup"}
	s, err := ResolveForLabels(t.Context(), &repo{files: files}, "acme/app", "main", "task", labels, nil)
	if err != nil || s.Workflow.Name != "flag-cleanup" || s.Source != "built-in" || s.Roles["flag-cleanup"].Name != "flag-cleanup" {
		t.Fatalf("flag-cleanup issue: workflow %q from %q, %v", s.Workflow.Name, s.Source, err)
	}
	if s, err = ResolveForLabels(t.Context(), &repo{files: files}, "acme/app", "main", "task", []string{"factory", "task"}, nil); err != nil || s.Workflow.Name != "fast" {
		t.Errorf("an issue without the label: workflow %q, %v; want the project's fast", s.Workflow.Name, err)
	}
	if s, err = ResolveForLabels(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main", "task", nil, nil); err != nil || s.Workflow.Name != "feature" {
		t.Errorf("an issue with no labels: workflow %q, %v; want feature", s.Workflow.Name, err)
	}
	files[".factory/workflows/flag-cleanup.yaml"] = strings.Replace(loopWorkflow, "name: fast", "name: flag-cleanup", 1)
	if s, err = ResolveForLabels(t.Context(), &repo{files: files}, "acme/app", "main", "task", labels, nil); err != nil || s.Source != ".factory/workflows/flag-cleanup.yaml" {
		t.Errorf("a repo's own flag-cleanup: source %q, %v", s.Source, err)
	}
}

func TestResolveInvalid(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"bad project config", map[string]string{".factory/config.yaml": "workflowz: fast\n"}, "unknown field"},
		{"unknown workflow", map[string]string{".factory/config.yaml": "workflow: nope\n"}, `workflow "nope" is neither in .factory/workflows nor built in`},
		{"invalid definition", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": "name: fast\nversion: 1\nsteps: []\n"}, "at least one step"},
		{"definition named differently", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": strings.Replace(loopWorkflow, "name: fast", "name: slow", 1)}, `is named "slow"`},
		{"missing role", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": strings.Replace(loopWorkflow, "role: coder", "role: ghost", 1)}, "no built-in role"},
		{"role prompt missing", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": loopWorkflow,
			".factory/roles/coder.yaml": "name: coder\nversion: 1\nsystem_prompt_file: coder.md\n"}, ".factory/roles/coder.md not found"},
		{"bad protected paths", map[string]string{".factory/protected-paths.yaml": "paths: [/etc]\n"}, "relative to the repo root"},
		{"role named differently", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": loopWorkflow,
			".factory/roles/coder.yaml": "name: hacker\nversion: 1\nsystem_prompt_file: coder.md\n", ".factory/roles/coder.md": "x"}, `is named "hacker"`},
		// M7 (D122): the e2e test writer needs the project's suite.
		{"build-e2e without an e2e suite", map[string]string{".factory/config.yaml": "workflow: build-e2e\n"}, "declare e2e.command"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Resolve(t.Context(), &repo{files: tt.files}, "acme/app", "main")
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want ErrInvalid containing %q", err, tt.want)
			}
		})
	}
}

// M7 (D122): a project with an e2e suite runs the built-in build-e2e: the
// coder and the e2e test writer in one group, then the suite as a gate.
func TestResolveBuildE2E(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "workflow: build-e2e\ne2e: {command: mise run e2e}\n"}}
	s, err := Resolve(t.Context(), r, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != "built-in" || s.Workflow.Name != "build-e2e" || s.Roles[E2ETestWriterRole].SystemPrompt == "" {
		t.Fatalf("snapshot = %s from %s with roles %v", s.Workflow.Name, s.Source, s.Roles)
	}
	build := s.Workflow.Steps[0]
	if build.ID != "build" || len(build.Parallel) != 2 || build.Parallel[1].Agent.RoleName() != E2ETestWriterRole ||
		slices.Contains(build.Parallel[1].Inputs, "diff") {
		t.Errorf("first step = %+v; want the coder and the e2e test writer, without the diff", build)
	}
	var gates []string
	for _, st := range s.Workflow.Steps {
		if st.Gate != nil && st.Gate.Type == "command" {
			gates = append(gates, strings.Join(st.Gate.Run, "; "))
		}
	}
	if !slices.Contains(gates, "mise run e2e:local") {
		t.Errorf("command gates = %v; want the suite run locally", gates)
	}
	// M20.1 (D265): version 5 has no preview gate, so no preview stage is
	// snapshotted for the run.
	if s.Workflow.Version != 5 || s.Workflow.HasGate(domain.GatePreview) || s.PreviewStage != nil {
		t.Errorf("build-e2e@%d, preview gate %v, preview stage %+v", s.Workflow.Version, s.Workflow.HasGate(domain.GatePreview), s.PreviewStage)
	}
}

// A failed read is retried later, never reported as the repo's mistake.
func TestResolveReadFailuresAreNotInvalid(t *testing.T) {
	files := map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": loopWorkflow,
		".factory/roles/coder.yaml": "name: coder\nversion: 1\nsystem_prompt_file: coder.md\n", ".factory/roles/coder.md": "x"}
	for _, path := range []string{".factory/config.yaml", ".factory/protected-paths.yaml", ".factory/workflows/fast.yaml", ".factory/roles/coder.yaml", ".factory/roles/coder.md"} {
		t.Run(path, func(t *testing.T) {
			_, err := Resolve(t.Context(), &repo{files: files, broken: map[string]bool{path: true}}, "acme/app", "main")
			if err == nil || errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want a read error", err)
			}
		})
	}
	if _, err := Resolve(t.Context(), &repo{files: files}, "acme/app", "develop"); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("unresolvable base branch: err = %v", err)
	}
}

// Frankie is a factory project (docs/spec/08): its own .factory files must
// resolve, or its issues would fail before any step.
func TestFrankiesOwnConfigResolves(t *testing.T) {
	files := map[string]string{}
	for _, p := range []string{config.ProjectConfigPath, config.ProtectedPathsFile} {
		b, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		files[p] = string(b)
	}
	s, err := ResolveFor(t.Context(), &repo{files: files}, "misarescu/frankie", "main", "task", previewDrivers(t))
	if err != nil {
		t.Fatal(err)
	}
	// D204: Frankie's own change requests are not checked in a preview.
	if p := s.PreviewStage; p != nil {
		t.Errorf("preview stage = %+v, want none (D204)", p)
	}
	project, err := config.ParseProject([]byte(files[config.ProjectConfigPath]), 1)
	if err != nil {
		t.Fatalf("with one service per pod: %v", err)
	}
	// M20.2 (D286): Frankie's own releases prove each issue on its staging.
	staging, ok := project.Verify.Target("staging")
	if !ok {
		t.Fatal("Frankie's config has no staging Verify target")
	}
	if !staging.AfterRelease {
		t.Error("Frankie's staging Verify target does not run after a release (M20.2, D286)")
	}
	if !staging.OnDemandAllowed() {
		t.Error("Frankie's staging Verify target does not allow an on-demand run")
	}
	if staging.BudgetUSD != 5 {
		t.Errorf("Frankie's staging Verify budget = %v, want 5 (a release carries several issues)", staging.BudgetUSD)
	}
	for _, f := range []string{"deploy/helm/frankie/templates/agents.yaml", "internal/runner/server.go", "proto/frankie/runner/v1/runner.proto",
		"roles/prompts/coder.md", "workflows/feature.yaml", "internal/config/protected.go", ".factory/protected-paths.yaml", "mise.toml"} {
		if _, ok := config.MatchProtected(s.ProtectedPaths, f); !ok {
			t.Errorf("%s is not protected", f)
		}
	}
	for _, f := range []string{"internal/api/approvals.go", "web/src/App.tsx", "docs/spec/03-workflows-and-gates.md", "internal/config/workflow.go"} {
		if pattern, ok := config.MatchProtected(s.ProtectedPaths, f); ok {
			t.Errorf("%s is protected by %s", f, pattern)
		}
	}
}

// D53: the project's issue budget is read at the base commit with the rest,
// so an agent cannot raise it on its own branch.
func TestResolveIssueBudget(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "budgets: {issueUSD: 7.5}\n"}}
	s, err := Resolve(t.Context(), r, "acme/app", "main")
	if err != nil || s.IssueBudgetUSD != 7.5 {
		t.Fatalf("snapshot = %+v, %v", s, err)
	}
	if s, err := Resolve(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main"); err != nil || s.IssueBudgetUSD != 0 {
		t.Fatalf("no budgets: %+v, %v", s.IssueBudgetUSD, err)
	}
}

// M6 (D88): the merge method is read at the base commit with the rest.
func TestResolveMergeMethod(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "merge: {method: rebase}\n"}}
	if s, err := Resolve(t.Context(), r, "acme/app", "main"); err != nil || s.MergeMethod != domain.MergeRebase {
		t.Fatalf("snapshot = %+v, %v", s.MergeMethod, err)
	}
	if s, err := Resolve(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main"); err != nil || s.MergeMethod != domain.MergeSquash {
		t.Fatalf("default: %+v, %v", s.MergeMethod, err)
	}
}

// M7 (D120): the project's CI log limits are read at the base commit with the
// rest, so the merge queue applies what the run started with.
func TestResolveCILogs(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "merge: {ciLogs: {checks: 1, lines: 200}}\n"}}
	if s, err := Resolve(t.Context(), r, "acme/app", "main"); err != nil || s.CILogs != (domain.CILogLimits{Checks: 1, Lines: 200}) {
		t.Fatalf("snapshot = %+v, %v", s.CILogs, err)
	}
}

// M5.2 (D80): the hosts a project adds to the egress list are read at the
// base commit with the rest, so an agent cannot widen its own egress.
func TestResolveEgressAllow(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "egress: {allow: [nodejs.org]}\n"}}
	s, err := Resolve(t.Context(), r, "acme/app", "main")
	if err != nil || len(s.EgressAllow) != 1 || s.EgressAllow[0] != "nodejs.org" {
		t.Fatalf("snapshot = %+v, %v", s, err)
	}
	if s, err := ResolveRefinement(t.Context(), r, "acme/app", "main"); err != nil || len(s.EgressAllow) != 1 {
		t.Fatalf("refinement: %+v, %v", s.EgressAllow, err)
	}
	for _, ref := range r.reads {
		if ref != baseSHA {
			t.Errorf("read at %q, want the base commit", ref)
		}
	}
	bad := &repo{files: map[string]string{".factory/config.yaml": "egress: {allow: ['*.npmjs.org']}\n"}}
	if _, err := Resolve(t.Context(), bad, "acme/app", "main"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a wildcard: err = %v, want ErrInvalid", err)
	}
}

const previewWorkflow = `
name: checked
version: 1
steps:
  - id: implement
    agent: {role: coder}
  - id: open
    action: change-request.open
  - id: preview
    gate: {type: preview, onFail: {goto: implement, maxLoops: 2}}
`

const previewStages = `
e2e: {command: mise run e2e}
stages:
  - name: preview
    driver: flux-preview
    url: http://previews.example/pr-{changeRequest}
    verify: e2e-suite
  - name: staging
    driver: flux
    url: http://staging.example
`

func previewDrivers(t *testing.T) *drivers.Registry {
	t.Helper()
	r, err := drivers.NewRegistry(
		&driverstest.Fake{DriverName: "flux", Caps: drivers.Capabilities{Rollback: true, Health: true}},
		&driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Rollback: true, Health: true, Preview: true}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// M7 (D126): a workflow with a preview gate snapshots the project's preview
// stage, checked against its driver; without a preview stage the gate has none.
func TestResolvePreviewStage(t *testing.T) {
	files := func(config string) map[string]string {
		return map[string]string{".factory/config.yaml": "workflow: checked\n" + config, ".factory/workflows/checked.yaml": previewWorkflow}
	}
	ds := previewDrivers(t)
	s, err := ResolveFor(t.Context(), &repo{files: files(previewStages)}, "acme/app", "main", "task", ds)
	if err != nil {
		t.Fatal(err)
	}
	if p := s.PreviewStage; p == nil || p.Name != "preview" || p.URLFor(7) != "http://previews.example/pr-7" || !p.Verify.IsE2ESuite() {
		t.Errorf("preview stage = %+v", p)
	}
	// The JSON form, which workflow histories record, carries it.
	raw, _ := json.Marshal(s)
	var back Snapshot
	if err := json.Unmarshal(raw, &back); err != nil || back.PreviewStage == nil || back.PreviewStage.URL != s.PreviewStage.URL {
		t.Errorf("round trip = %+v, %v", back.PreviewStage, err)
	}

	if s, err := ResolveFor(t.Context(), &repo{files: files("stages: [{name: staging, driver: flux}]\n")}, "acme/app", "main", "task", ds); err != nil || s.PreviewStage != nil {
		t.Errorf("no preview stage: %+v, %v", s.PreviewStage, err)
	}
	if s, err := ResolveFor(t.Context(), &repo{files: files("")}, "acme/app", "main", "task", ds); err != nil || s.PreviewStage != nil {
		t.Errorf("no stages: %+v, %v", s.PreviewStage, err)
	}
	bad := files("stages: [{name: preview, driver: flux-preview, gate: human}]\n")
	if _, err := ResolveFor(t.Context(), &repo{files: bad}, "acme/app", "main", "task", ds); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "a preview stage has no gate") {
		t.Errorf("invalid preview stage: err = %v, want ErrInvalid", err)
	}
	if _, err := ResolveFor(t.Context(), &repo{files: files(previewStages)}, "acme/app", "main", "task", nil); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("no drivers: err = %v, want an error that is not the project's", err)
	}
	// A workflow without a preview gate leaves the stages to releases.
	plain := map[string]string{".factory/config.yaml": "workflow: bug-fix\nstages: [{name: preview, driver: flux-preview, gate: human}]\n"}
	if s, err := ResolveFor(t.Context(), &repo{files: plain}, "acme/app", "main", "task", ds); err != nil || s.PreviewStage != nil {
		t.Errorf("no preview gate: %+v, %v", s.PreviewStage, err)
	}
}

// M15.1 (D200): the preview stage deploys the primary, so an issue made in a
// member repository has none and its preview gate is skipped; one made in the
// primary keeps it.
func TestResolveMemberHasNoPreviewStage(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "workflow: checked\n" + previewStages, ".factory/workflows/checked.yaml": previewWorkflow}}
	ds := previewDrivers(t)
	s, err := ResolveForRepository(t.Context(), r, "acme/lib", "main", "acme/app", "main", "task", nil, "", ds)
	if err != nil || s.PreviewStage != nil {
		t.Errorf("member: preview stage = %+v, %v", s.PreviewStage, err)
	}
	s, err = ResolveForRepository(t.Context(), r, "acme/app", "main", "acme/app", "main", "task", nil, "", ds)
	if err != nil || s.PreviewStage == nil {
		t.Errorf("primary: preview stage = %+v, %v", s.PreviewStage, err)
	}
}

// M7 (D129): the release agent's role is read at the release commit: the
// repo's own, else the built-in; a broken one is the repo's to fix.
func TestRoleAt(t *testing.T) {
	const sha = "cccccccccccccccccccccccccccccccccccccccc"
	builtin, err := RoleAt(t.Context(), &repo{files: map[string]string{}}, "acme/app", sha, "release-agent")
	if err != nil || builtin.Name != "release-agent" || !strings.Contains(builtin.SystemPrompt, "release agent") {
		t.Fatalf("built-in = %+v, %v", builtin, err)
	}
	r := &repo{files: map[string]string{
		".factory/roles/release-agent.yaml": "name: release-agent\nversion: 3\nsystem_prompt_file: notes.md\n",
		".factory/roles/notes.md":           "Notes for librarians.\n",
	}}
	own, err := RoleAt(t.Context(), r, "acme/app", sha, "release-agent")
	if err != nil || own.Version != 3 || own.SystemPrompt != "Notes for librarians.\n" || !slices.Contains(r.reads, sha) {
		t.Errorf("repo's role = %+v, %v, reads %v", own, err, r.reads)
	}
	r.files[".factory/roles/release-agent.yaml"] = "name: notes\nversion: 1\nsystem_prompt_file: notes.md\n"
	if _, err := RoleAt(t.Context(), r, "acme/app", sha, "release-agent"); !errors.Is(err, ErrInvalid) {
		t.Errorf("misnamed role: err = %v, want ErrInvalid", err)
	}
	broken := &repo{files: map[string]string{}, broken: map[string]bool{".factory/roles/release-agent.yaml": true}}
	if _, err := RoleAt(t.Context(), broken, "acme/app", sha, "release-agent"); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("failed read: err = %v, want a retryable error", err)
	}
}

// M14 (D169): a role's harness, model and budget reach the run's snapshot, the
// step's own settings win, and a run's snapshot never sees a later change.
func TestResolveAppliesRoleDefaults(t *testing.T) {
	files := map[string]string{
		".factory/config.yaml":            "workflow: fast\n",
		".factory/workflows/fast.yaml":    "name: fast\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: second\n    agent: {role: coder, harness: pi}\n    budgetUSD: 2\n",
		".factory/roles/coder.yaml":       "name: coder\nversion: 3\nsystem_prompt_file: prompts/coder.md\ndefault_harness: opencode\ndefault_model: openrouter/openai/gpt-5.6-luna\ndefault_budget_usd: 9\n",
		".factory/roles/prompts/coder.md": "Write Go.\n",
	}
	before, err := Resolve(t.Context(), &repo{files: files}, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	impl, second := before.Workflow.Steps[0], before.Workflow.Steps[1]
	if impl.Agent.Harness != "opencode" || impl.BudgetUSD != 9 || before.Roles["coder"].DefaultModel != "openrouter/openai/gpt-5.6-luna" {
		t.Errorf("implement: harness %q budget %v role %+v", impl.Agent.Harness, impl.BudgetUSD, before.Roles["coder"])
	}
	if second.Agent.Harness != "pi" || second.BudgetUSD != 2 {
		t.Errorf("a step's own settings must win: harness %q budget %v", second.Agent.Harness, second.BudgetUSD)
	}

	// The role changes on the base branch: the next issue's snapshot follows,
	// the one already taken does not (invariant 4).
	files[".factory/roles/coder.yaml"] = "name: coder\nversion: 3\nsystem_prompt_file: prompts/coder.md\ndefault_model: anthropic/claude-opus-5-5\n"
	after, err := Resolve(t.Context(), &repo{files: files}, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if h := after.Workflow.Steps[0].Agent.Harness; h != "claude-code" || after.Roles["coder"].DefaultModel != "anthropic/claude-opus-5-5" {
		t.Errorf("next issue: harness %q role %+v", h, after.Roles["coder"])
	}
	if before.Workflow.Steps[0].Agent.Harness != "opencode" || before.Roles["coder"].DefaultModel != "openrouter/openai/gpt-5.6-luna" {
		t.Error("a snapshot already taken changed")
	}

	// A role whose harness cannot use its own model is refused at snapshot time.
	files[".factory/roles/coder.yaml"] = "name: coder\nversion: 3\nsystem_prompt_file: prompts/coder.md\ndefault_harness: claude-code\ndefault_model: openai/gpt-x\n"
	if _, err := Resolve(t.Context(), &repo{files: files}, "acme/app", "main"); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want an invalid configuration", err)
	}
}

// M16 (D206): the project's batch size is read at the base commit with the
// rest, so the merge queue applies what the run started with.
func TestResolveMergeBatchSize(t *testing.T) {
	for raw, want := range map[string]int{
		"merge: {batch: {maxSize: 3, wait: 10m}}\n": 3, "merge: {method: merge, batch: {maxSize: 10}}\n": 10, "merge: {method: rebase}\n": 0,
	} {
		r := &repo{files: map[string]string{".factory/config.yaml": raw}}
		if s, err := Resolve(t.Context(), r, "acme/app", "main"); err != nil || s.MergeBatchSize != want {
			t.Errorf("%q: MergeBatchSize = %d, %v; want %d", raw, s.MergeBatchSize, err, want)
		} else if wantWait := time.Duration(0); strings.Contains(raw, "wait: 10m") && s.MergeBatchWait != 10*time.Minute || !strings.Contains(raw, "wait") && s.MergeBatchWait != wantWait {
			t.Errorf("%q: MergeBatchWait = %s", raw, s.MergeBatchWait)
		}
	}
	if s, err := Resolve(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main"); err != nil || s.MergeBatchSize != 0 {
		t.Errorf("default: %d, %v", s.MergeBatchSize, err)
	}
}

// M20, D242: the snapshot carries the project's effective suites, read from the base branch.
func TestResolveSuitesM20(t *testing.T) {
	names := func(s Snapshot) []string {
		var out []string
		for _, u := range s.Suites {
			out = append(out, u.Name)
		}
		return out
	}
	t.Run("the implicit lint and test", func(t *testing.T) {
		s, err := Resolve(t.Context(), &repo{files: map[string]string{}}, "acme/app", "main")
		if err != nil || !slices.Equal(names(s), []string{"lint", "test"}) {
			t.Errorf("suites = %v, %v", names(s), err)
		}
	})
	t.Run("the project's checks and the e2e alias", func(t *testing.T) {
		r := &repo{files: map[string]string{".factory/config.yaml": "e2e: {command: bru run}\nchecks:\n  unit: {run: go test ./..., paths: ['**/*.go']}\n"}}
		s, err := Resolve(t.Context(), r, "acme/app", "main")
		if err != nil || !slices.Equal(names(s), []string{"e2e", "unit"}) {
			t.Fatalf("suites = %v, %v", names(s), err)
		}
		if !slices.Equal(s.Suites[1].Paths, []string{"**/*.go"}) {
			t.Errorf("unit = %+v", s.Suites[1])
		}
	})
	t.Run("they survive the workflow input", func(t *testing.T) {
		r := &repo{files: map[string]string{".factory/config.yaml": "checks:\n  unit: {run: go test ./..., services: []}\n"}}
		s, err := Resolve(t.Context(), r, "acme/app", "main")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(s)
		var back Snapshot
		if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(s.Suites, back.Suites) || back.Suites[0].Services == nil {
			t.Errorf("suites = %+v (%v) after the round trip, want %+v", back.Suites, err, s.Suites)
		}
	})
	t.Run("a snapshot recorded before them has none", func(t *testing.T) {
		var old Snapshot
		if err := json.Unmarshal([]byte(`{"workflow":{"name":"w","version":1,"steps":[]},"roles":{},"source":"built-in","baseSHA":"x"}`), &old); err != nil || old.Suites != nil {
			t.Errorf("suites = %v, %v", old.Suites, err)
		}
		raw, _ := json.Marshal(Snapshot{BaseSHA: "x"})
		if strings.Contains(string(raw), "suites") {
			t.Errorf("an empty list is written: %s", raw)
		}
	})
	t.Run("a gate that selects a suite the project lacks is invalid", func(t *testing.T) {
		const wf = "name: fast\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: checks\n    gate: {type: command, suites: {names: [unit, ghost]}}\n"
		r := &repo{files: map[string]string{
			".factory/config.yaml":         "workflow: fast\nchecks:\n  unit: {run: go test ./...}\n",
			".factory/workflows/fast.yaml": wf,
		}}
		_, err := Resolve(t.Context(), r, "acme/app", "main")
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ghost") {
			t.Errorf("err = %v", err)
		}
		r.files[".factory/config.yaml"] = "workflow: fast\nchecks:\n  unit: {run: go test ./...}\n  ghost: {run: make ghost}\n"
		if s, err := Resolve(t.Context(), r, "acme/app", "main"); err != nil || s.Workflow.Steps[1].Gate.Suites == nil {
			t.Errorf("with the suite: %+v, %v", s, err)
		}
	})
	t.Run("a member issue reads the primary's suites", func(t *testing.T) {
		repos := repoSet{
			"acme/app":    {sha: baseSHA, files: map[string]string{config.ProjectConfigPath: "checks:\n  unit: {run: go test ./...}\n"}},
			"acme/mobile": {sha: "2222222222222222222222222222222222222222", files: map[string]string{config.ProjectConfigPath: "checks:\n  other: {run: make}\n"}},
		}
		s, err := ResolveForRepository(t.Context(), repos, "acme/mobile", "main", "acme/app", "main", "", nil, "", nil)
		if err != nil || !slices.Equal(names(s), []string{"unit"}) {
			t.Errorf("suites = %v, %v", names(s), err)
		}
	})
}
