package config

import (
	"slices"
	"strings"
	"testing"
)

// TestApplyRoleDefaults checks the precedence a role's harness and budget
// follow (D169): the step's own, the role's, then the platform's.
func TestApplyRoleDefaults(t *testing.T) {
	roles := map[string]Role{
		"coder":     {Name: "coder", Version: 1},
		"opencoder": {Name: "opencoder", Version: 1, DefaultHarness: "opencode", DefaultBudgetUSD: 7.5},
	}
	w, err := ParseWorkflow([]byte(`
name: w
version: 1
steps:
  - id: plain
    agent: {role: coder}
  - id: by-role
    agent: {role: opencoder}
  - id: own-harness
    agent: {role: opencoder, harness: pi}
    budgetUSD: 2
  - id: group
    parallel:
      - agent: {role: opencoder}
`))
	if err != nil {
		t.Fatal(err)
	}
	if w.Steps[0].Agent.Harness != "" || w.Steps[1].BudgetUSD != 0 {
		t.Fatalf("parsing filled what the role decides: %+v", w.Steps[0].Agent)
	}
	got := ApplyRoleDefaults(w, roles)
	tests := []struct {
		name    string
		step    Step
		harness string
		budget  float64
	}{
		{"platform default", got.Steps[0], "claude-code", 0},
		{"role default", got.Steps[1], "opencode", 7.5},
		{"the step's own wins", got.Steps[2], "pi", 2},
		{"a branch takes its role's", got.Steps[3].Parallel[0], "opencode", 7.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.step.Agent.Harness != tt.harness || tt.step.BudgetUSD != tt.budget {
				t.Errorf("harness %q budget %v, want %q %v", tt.step.Agent.Harness, tt.step.BudgetUSD, tt.harness, tt.budget)
			}
		})
	}
	if w.Steps[1].Agent.Harness != "" || w.Steps[3].Parallel[0].Agent.Harness != "" {
		t.Error("ApplyRoleDefaults changed the definition it was given")
	}
}

func TestResolveRolesChecksTheRolesHarness(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	// The role's default harness cannot use the step's model: only the role
	// knows the harness, so ResolveRoles reports it.
	r := Role{Name: "coder", Version: 1, SystemPrompt: "x", DefaultHarness: "opencode"}
	w, err := ParseWorkflow([]byte(head + "  - id: x\n    agent: {role: coder, model: openai/gpt-x}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveRoles(w, lookupIn(r)); err != nil {
		t.Fatalf("opencode speaks the OpenAI API: %v", err)
	}
	r.DefaultHarness = ""
	_, err = ResolveRoles(w, lookupIn(r))
	if err == nil || !strings.Contains(err.Error(), `harness claude-code cannot use provider "openai"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRoleHarnessAndBudget(t *testing.T) {
	files := promptFiles(map[string]string{"p.md": "Do the work."})
	const head = "name: r\nversion: 1\nsystem_prompt_file: p.md\n"
	r, err := ParseRole([]byte(head+"default_harness: opencode\ndefault_model: openai/gpt-x\ndefault_budget_usd: 12.5\n"), files)
	if err != nil {
		t.Fatal(err)
	}
	if r.DefaultHarness != "opencode" || r.DefaultBudgetUSD != 12.5 || r.DefaultModel != "openai/gpt-x" {
		t.Fatalf("r = %+v", r)
	}
	tests := []struct{ name, yaml, want string }{
		{"unknown harness", head + "default_harness: aider\n", `unknown harness "aider"`},
		{"a model the harness cannot use", head + "default_harness: claude-code\ndefault_model: openai/gpt-x\n", "default_harness claude-code cannot use"},
		{"a tool the harness lacks", head + "default_harness: pi\nallowed_tools: [web-fetch]\n", "harness pi does not have the tool web-fetch"},
		{"negative budget", head + "default_budget_usd: -1\n", "default_budget_usd:"},
		{"absurd budget", head + "default_budget_usd: 100000\n", "default_budget_usd:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseRole([]byte(tt.yaml), files); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestHarnesses(t *testing.T) {
	hs := Harnesses()
	names := make([]string, len(hs))
	defaults := 0
	for i, h := range hs {
		names[i] = h.Name
		if h.Default {
			defaults++
			if h.Name != DefaultHarness {
				t.Errorf("default harness = %s", h.Name)
			}
		}
		if len(h.APIs) == 0 {
			t.Errorf("harness %s speaks no API", h.Name)
		}
	}
	if !slices.IsSorted(names) || defaults != 1 || !slices.Contains(names, "claude-code") {
		t.Errorf("harnesses = %v, defaults %d", names, defaults)
	}
	if api, ok := ModelAPI("openrouter/openai/gpt-5"); !ok || api != APIOpenAI {
		t.Errorf("ModelAPI = %v %v", api, ok)
	}
	if _, ok := ModelAPI("acme/x"); ok {
		t.Error("an unknown provider has no API")
	}
}
