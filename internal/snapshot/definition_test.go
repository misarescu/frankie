package snapshot

import (
	"errors"
	"testing"
)

// D169: a definition resolves at a commit as a run's snapshot resolves it, so
// an editor can check a change before it is written.
func TestResolveDefinition(t *testing.T) {
	r := &repo{files: map[string]string{
		".factory/workflows/fast.yaml":    loopWorkflow,
		".factory/roles/coder.yaml":       "name: coder\nversion: 7\nsystem_prompt_file: prompts/coder.md\ndefault_harness: opencode\ndefault_budget_usd: 4\n",
		".factory/roles/prompts/coder.md": "Write Go.\n",
		".factory/workflows/broken.yaml":  "name: other\nversion: 1\nsteps:\n  - id: x\n    agent: {role: coder}\n",
	}}
	d, err := ResolveDefinition(t.Context(), r, "acme/app", baseSHA, "fast")
	if err != nil {
		t.Fatal(err)
	}
	if d.Source != ".factory/workflows/fast.yaml" || d.Roles["coder"].Version != 7 || d.Workflow.Steps[0].Agent.Harness != "opencode" || d.Workflow.Steps[0].BudgetUSD != 4 {
		t.Errorf("fast = %+v", d)
	}
	built, err := ResolveDefinition(t.Context(), r, "acme/app", baseSHA, "default-build")
	if err != nil || built.Source != "built-in" || built.Workflow.Name != "feature" || built.Roles["coder"].Version != 7 {
		t.Errorf("default-build = %+v, %v; want the built-in workflow with the repo's coder", built, err)
	}
	for _, ref := range r.reads {
		if ref != baseSHA {
			t.Errorf("read at %q, want the given commit", ref)
		}
	}
	if _, err := ResolveDefinition(t.Context(), r, "acme/app", baseSHA, "broken"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a file named differently: err = %v, want ErrInvalid", err)
	}
	if _, err := ResolveDefinition(t.Context(), r, "acme/app", baseSHA, "nope"); !errors.Is(err, ErrInvalid) {
		t.Errorf("no such workflow: err = %v, want ErrInvalid", err)
	}
	r.broken = map[string]bool{".factory/workflows/fast.yaml": true}
	if _, err := ResolveDefinition(t.Context(), r, "acme/app", baseSHA, "fast"); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("a failed read: err = %v, want a retryable error", err)
	}
}
