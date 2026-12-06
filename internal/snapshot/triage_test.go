package snapshot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// listingRepo is a repo that also lists its files, as the git router does.
type listingRepo struct{ *repo }

func (r listingRepo) ListFiles(context.Context, string, string) ([]string, bool, error) {
	paths := make([]string, 0, len(r.files))
	for p := range r.files {
		paths = append(paths, p)
	}
	return paths, true, nil
}

func names(cs []domain.TriageCandidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

const selectableWorkflow = `
name: docs
version: 1
selectable: true
description: Change documentation only.
steps:
  - id: implement
    agent: {role: coder}
  - id: open
    action: change-request.open
`

// M21 (D270): triage runs the built-in triage role on the base branch head,
// with the project's issue budget, and chooses among the selectable workflows.
func TestResolveTriage(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "budgets: {issueUSD: 7}\n"}}
	tr, err := ResolveTriage(t.Context(), r, "acme/app", "main", "task")
	if err != nil {
		t.Fatal(err)
	}
	s := tr.Snapshot
	if s.Version() != "triage@1" || s.BaseSHA != baseSHA || s.IssueBudgetUSD != 7 || s.Source != "built-in" {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Workflow.Steps) != 1 || s.Workflow.Steps[0].Agent.RoleName() != "triage" {
		t.Errorf("steps = %+v", s.Workflow.Steps)
	}
	step := s.Workflow.Steps[0].Agent
	if s.Roles["triage"].OutputContract != config.ContractTriagePick || step.Harness != "antigravity" || len(s.Roles) != 1 {
		t.Errorf("roles = %+v, harness %q", s.Roles, step.Harness)
	}
	// Built-in selectable workflows only: the reader cannot list files.
	if got := names(tr.Candidates); !slices.Contains(got, "feature") || !slices.Contains(got, "bug-fix") || slices.Contains(got, "build-e2e") || slices.Contains(got, "flag-cleanup") {
		t.Errorf("candidates = %v", got)
	}
	for _, c := range tr.Candidates {
		if strings.TrimSpace(c.Description) == "" {
			t.Errorf("candidate %s has no description", c.Name)
		}
	}
	if tr.Fallback != "feature" {
		t.Errorf("fallback = %q, want the default for a task", tr.Fallback)
	}
	for _, ref := range r.reads {
		if ref != baseSHA {
			t.Errorf("read at %q; every file must be read at the resolved commit", ref)
		}
	}
}

// M21 (D270): a repo's own selectable workflow is a candidate, a repo file
// replaces the built-in of its name (selectable or not), and one that does not
// parse is not a candidate.
func TestResolveTriageRepoCandidates(t *testing.T) {
	files := map[string]string{
		".factory/workflows/docs.yaml":   selectableWorkflow,
		".factory/workflows/fast.yaml":   loopWorkflow, // not selectable
		".factory/workflows/broken.yaml": "name: broken\nselectable: [",
		// The repo turns the built-in bug-fix off for triage.
		".factory/workflows/bug-fix.yaml": strings.Replace(loopWorkflow, "name: fast", "name: bug-fix", 1),
		"README.md":                       "x",
	}
	tr, err := ResolveTriage(t.Context(), listingRepo{&repo{files: files}}, "acme/app", "main", "task")
	if err != nil {
		t.Fatal(err)
	}
	got := names(tr.Candidates)
	if !slices.Contains(got, "docs") || !slices.Contains(got, "feature") || slices.Contains(got, "fast") || slices.Contains(got, "broken") || slices.Contains(got, "bug-fix") {
		t.Errorf("candidates = %v", got)
	}
	if !slices.IsSorted(got) {
		t.Errorf("candidates are not in name order: %v", got)
	}
	for _, c := range tr.Candidates {
		if c.Name == "docs" && c.Description != "Change documentation only." {
			t.Errorf("docs description = %q", c.Description)
		}
	}
}

// M21 (D270): the fallback is the workflow the issue would run without triage.
func TestResolveTriageFallback(t *testing.T) {
	files := map[string]string{".factory/config.yaml": "workflows: {task: fast}\n", ".factory/workflows/fast.yaml": loopWorkflow}
	for typ, want := range map[string]string{"task": "fast", "bug": "bug-fix", "story": "feature"} {
		files[".factory/config.yaml"] = "workflows: {task: fast}\n"
		tr, err := ResolveTriage(t.Context(), &repo{files: files}, "acme/app", "main", typ)
		if err != nil || tr.Fallback != want {
			t.Errorf("%s: fallback %q, %v; want %s", typ, tr.Fallback, err, want)
		}
	}
	files[".factory/config.yaml"] = "workflow: default-build\n"
	if tr, err := ResolveTriage(t.Context(), &repo{files: files}, "acme/app", "main", "task"); err != nil || tr.Fallback != "feature" {
		t.Errorf("an alias: fallback %q, %v; want feature", tr.Fallback, err)
	}
}

// A repo's triage role replaces the built-in, but must still return a pick.
func TestResolveTriageRepoRole(t *testing.T) {
	files := map[string]string{
		".factory/roles/triage.yaml": "name: triage\nversion: 2\nsystem_prompt_file: triage.md\nallowed_tools: [read]\noutput_contract: {schema: triage-pick}\n",
		".factory/roles/triage.md":   "Triage for this repo.",
	}
	tr, err := ResolveTriage(t.Context(), &repo{files: files}, "acme/app", "main", "task")
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.Snapshot.Roles["triage"]; got.Version != 2 || !strings.HasPrefix(got.SystemPrompt, "Triage for this repo.") {
		t.Errorf("triage = %+v", got)
	}
	files[".factory/roles/triage.yaml"] = "name: triage\nversion: 2\nsystem_prompt_file: triage.md\n"
	if _, err := ResolveTriage(t.Context(), &repo{files: files}, "acme/app", "main", "task"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "does not return a triage pick") {
		t.Fatalf("a triage role without the contract: err = %v", err)
	}
}

const benchWorkflow = `
name: perf
version: 1
selectable: true
description: Make something faster, measured by the bench suite.
steps:
  - id: implement
    agent: {role: coder}
  - id: bench
    gate:
      type: command
      suites: {names: [bench]}
  - id: open
    action: change-request.open
`

// M21 (D270): triage chooses only among workflows the project can run: one
// whose command gates select a suite the project lacks, or whose role does not
// resolve, is not a candidate; with the suite declared it is.
func TestResolveTriageDropsWorkflowsTheProjectCannotRun(t *testing.T) {
	files := map[string]string{
		".factory/workflows/perf.yaml":  benchWorkflow,
		".factory/workflows/ghost.yaml": strings.NewReplacer("name: perf", "name: ghost", "role: coder", "role: no-such-role").Replace(benchWorkflow),
	}
	resolve := func(project string) []string {
		t.Helper()
		files[".factory/config.yaml"] = project
		tr, err := ResolveTriage(t.Context(), listingRepo{&repo{files: files}}, "acme/app", "main", "task")
		if err != nil {
			t.Fatal(err)
		}
		return names(tr.Candidates)
	}
	if got := resolve(""); slices.Contains(got, "perf") || slices.Contains(got, "ghost") || !slices.Contains(got, "feature") {
		t.Errorf("without a bench suite: candidates = %v", got)
	}
	if got := resolve("checks:\n  bench: {run: mise run bench}\n"); !slices.Contains(got, "perf") || slices.Contains(got, "ghost") || !slices.Contains(got, "feature") {
		t.Errorf("with a bench suite: candidates = %v", got)
	}
}
