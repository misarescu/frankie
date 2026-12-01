package snapshot

import (
	"errors"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
)

// D178: planning runs the built-in planner on the base branch head, with the
// project's issue budget.
func TestResolvePlan(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "budgets: {issueUSD: 7}\n"}}
	s, err := ResolvePlan(t.Context(), r, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if s.Version() != "plan@1" || s.BaseSHA != baseSHA || s.IssueBudgetUSD != 7 || s.Source != "built-in" {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Workflow.Steps) != 1 || s.Workflow.Steps[0].Agent.RoleName() != "planner" {
		t.Errorf("steps = %+v", s.Workflow.Steps)
	}
	if s.Roles["planner"].OutputContract != config.ContractIssueBreakdown || len(s.Roles) != 1 {
		t.Errorf("roles = %+v", s.Roles)
	}
	for _, ref := range r.reads {
		if ref != baseSHA {
			t.Errorf("read at %q; every file must be read at the resolved commit", ref)
		}
	}
}

// A repo may replace the planner's prompt, but its role must still return an issue breakdown.
func TestResolvePlanRepoRole(t *testing.T) {
	files := map[string]string{
		".factory/roles/planner.yaml": "name: planner\nversion: 2\nsystem_prompt_file: planner.md\nallowed_tools: [read]\noutput_contract: {schema: issue-breakdown}\n",
		".factory/roles/planner.md":   "Plan for this repo.",
	}
	s, err := ResolvePlan(t.Context(), &repo{files: files}, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Roles["planner"]; got.Version != 2 || !strings.HasPrefix(got.SystemPrompt, "Plan for this repo.") {
		t.Errorf("planner = %+v", got)
	}

	files[".factory/roles/planner.yaml"] = "name: planner\nversion: 2\nsystem_prompt_file: planner.md\n"
	if _, err := ResolvePlan(t.Context(), &repo{files: files}, "acme/app", "main"); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "does not return an issue breakdown") {
		t.Fatalf("a planner without the contract: err = %v", err)
	}
}

// The built-in workflows must not be able to select the planner.
func TestPlanIsNotASelectableWorkflow(t *testing.T) {
	r := &repo{files: map[string]string{".factory/config.yaml": "workflow: plan\n"}}
	if _, err := Resolve(t.Context(), r, "acme/app", "main"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("workflow: plan resolved: %v", err)
	}
}
