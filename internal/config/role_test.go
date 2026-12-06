package config

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func promptFiles(files map[string]string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		s, ok := files[name]
		if !ok {
			return nil, fmt.Errorf("open %s: %w", name, fs.ErrNotExist)
		}
		return []byte(s), nil
	}
}

func TestParseRole(t *testing.T) {
	r, err := ParseRole([]byte(`
name: code-reviewer
version: 3
system_prompt_file: prompts/code-reviewer.md
allowed_tools: [read, grep, glob, bash:readonly]
mcp_servers: []
default_model: anthropic/claude-sonnet-5-5
output_contract:
  schema: review-verdict
`), promptFiles(map[string]string{"prompts/code-reviewer.md": "Review the change.\n"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Role{Name: "code-reviewer", Version: 3, SystemPrompt: "Review the change.\n",
		AllowedTools: []string{"read", "grep", "glob", "bash:readonly"}, DefaultModel: "anthropic/claude-sonnet-5-5", OutputContract: ContractReviewVerdict}
	if r.Name != want.Name || r.Version != want.Version || r.SystemPrompt != want.SystemPrompt || !slices.Equal(r.AllowedTools, want.AllowedTools) ||
		r.DefaultModel != want.DefaultModel || r.OutputContract != want.OutputContract {
		t.Fatalf("r = %+v", r)
	}
}

// D177: a role offers the open-issue tool only when its file says so, also to a
// reviewer; the default is off.
func TestParseRoleOpenIssue(t *testing.T) {
	files := promptFiles(map[string]string{"p.md": "Do the work."})
	for yaml, want := range map[string]bool{
		"name: r\nversion: 1\nsystem_prompt_file: p.md\n":                                                              false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nopen_issue: false\n":                                           false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nopen_issue: true\n":                                            true,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nopen_issue: true\noutput_contract: {schema: review-verdict}\n": true,
	} {
		r, err := ParseRole([]byte(yaml), files)
		if err != nil || r.OpenIssue != want {
			t.Errorf("%q: OpenIssue = %v, %v; want %v", yaml, r.OpenIssue, err, want)
		}
	}
}

// M17, D211: a role offers the factory-driver server only when its file says
// so; the default is off, and the setting is a boolean.
func TestParseRoleFactoryDriver(t *testing.T) {
	files := promptFiles(map[string]string{"p.md": "Do the work."})
	for yaml, want := range map[string]bool{
		"name: r\nversion: 1\nsystem_prompt_file: p.md\n":                        false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nfactory_driver: false\n": false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nfactory_driver: true\n":  true,
	} {
		r, err := ParseRole([]byte(yaml), files)
		if err != nil || r.FactoryDriver != want {
			t.Errorf("%q: FactoryDriver = %v, %v; want %v", yaml, r.FactoryDriver, err, want)
		}
	}
	if _, err := ParseRole([]byte("name: r\nversion: 1\nsystem_prompt_file: p.md\nfactory_driver: sometimes\n"), files); err == nil {
		t.Error("factory_driver: sometimes was accepted")
	}
}

// M20, D246: a role offers the verify server only when its file says so, and a
// role returning a verify report belongs to Verify runs, not to a workflow.
func TestParseRoleVerify(t *testing.T) {
	files := promptFiles(map[string]string{"p.md": "Do the work."})
	for yaml, want := range map[string]bool{
		"name: r\nversion: 1\nsystem_prompt_file: p.md\n":                false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nverify: false\n": false,
		"name: r\nversion: 1\nsystem_prompt_file: p.md\nverify: true\n":  true,
	} {
		r, err := ParseRole([]byte(yaml), files)
		if err != nil || r.Verify != want {
			t.Errorf("%q: Verify = %v, %v; want %v", yaml, r.Verify, err, want)
		}
	}
	if _, err := ParseRole([]byte("name: r\nversion: 1\nsystem_prompt_file: p.md\nverify: sometimes\n"), files); err == nil {
		t.Error("verify: sometimes was accepted")
	}
	r, err := ParseRole([]byte("name: r\nversion: 1\nsystem_prompt_file: p.md\noutput_contract: {schema: verify-report}\n"), files)
	if err != nil || r.OutputContract != ContractVerifyReport {
		t.Errorf("verify-report contract: %+v, %v", r, err)
	}
}

func TestParseRoleRejects(t *testing.T) {
	files := promptFiles(map[string]string{"p.md": "Do the work.", "empty.md": " \n", "big.md": strings.Repeat("x", maxSystemPrompt+1)})
	const head = "name: r\nversion: 1\n"
	tests := []struct{ name, yaml, want string }{
		{"unknown field", head + "system_prompt_file: p.md\ntemperature: 0\n", "unknown field"},
		{"bad name", "name: Coder\nversion: 1\nsystem_prompt_file: p.md\n", "name:"},
		{"no version", "name: r\nsystem_prompt_file: p.md\n", "version: must be at least 1"},
		{"no prompt", head, "system_prompt_file: is required"},
		{"prompt outside the roles directory", head + "system_prompt_file: ../secrets.md\n", "relative path inside the roles directory"},
		{"absolute prompt path", head + "system_prompt_file: /etc/passwd\n", "relative path inside the roles directory"},
		{"missing prompt", head + "system_prompt_file: nope.md\n", "file does not exist"},
		{"empty prompt", head + "system_prompt_file: empty.md\n", "is empty"},
		{"huge prompt", head + "system_prompt_file: big.md\n", "larger than"},
		{"skills", head + "system_prompt_file: p.md\nskills: [go-review]\n", "skills: not available yet"},
		{"mcp servers", head + "system_prompt_file: p.md\nmcp_servers: [github]\n", "mcp_servers: not available yet"},
		{"unknown tool", head + "system_prompt_file: p.md\nallowed_tools: [kubectl]\n", `unknown tool "kubectl"`},
		{"both shells", head + "system_prompt_file: p.md\nallowed_tools: [bash, bash:readonly]\n", "bash and bash:readonly together"},
		{"bad model", head + "system_prompt_file: p.md\ndefault_model: sonnet\n", "model ref"},
		{"model ref with a trailing slash", head + "system_prompt_file: p.md\ndefault_model: openrouter/openai/\n", "model ref"},
		{"a refiner opening issues", head + "system_prompt_file: p.md\nopen_issue: true\noutput_contract: {schema: refined-spec}\n", "cannot open issues"},
		{"open_issue not a bool", head + "system_prompt_file: p.md\nopen_issue: sometimes\n", "open_issue"},
		{"unknown contract", head + "system_prompt_file: p.md\noutput_contract: {schema: schemas/mine.json}\n", "unknown contract"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseRole([]byte(tt.yaml), files)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

var errNoRole = errors.New("no such role")

func lookupIn(roles ...Role) RoleLookup {
	return func(name string) (Role, error) {
		for _, r := range roles {
			if r.Name == name {
				return r, nil
			}
		}
		return Role{}, fmt.Errorf("%q: %w", name, errNoRole)
	}
}

var (
	coderRole    = Role{Name: "coder", Version: 2, SystemPrompt: "code"}
	reviewerRole = Role{Name: "code-reviewer", Version: 3, SystemPrompt: "review", OutputContract: ContractReviewVerdict}
)

// FR-WF-5: roles exist and are pinned to a version.
func TestResolveRoles(t *testing.T) {
	w, err := ParseWorkflow([]byte(`
name: w
version: 1
steps:
  - id: implement
    agent: {role: coder@2}
  - id: checks
    gate: {type: command, onFail: {goto: implement, maxLoops: 2}}
  - id: review
    parallel: [{agent: {role: code-reviewer}}]
    gate: {type: agent-verdict, onFail: {goto: implement, maxLoops: 2}}
  - id: fixup
    agent: {role: coder}
`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveRoles(w, lookupIn(coderRole, reviewerRole))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["coder"].Version != 2 || got["code-reviewer"].OutputContract != ContractReviewVerdict {
		t.Fatalf("roles = %+v", got)
	}
}

func TestResolveRolesRejects(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	const checks = "  - id: checks\n    gate: {type: command}\n"
	foreign := Role{Name: "gpt-coder", Version: 1, SystemPrompt: "x", DefaultModel: "openai/gpt-x"}
	browser := Role{Name: "browser", Version: 1, SystemPrompt: "x", AllowedTools: []string{"read", "web-fetch"}}
	tests := []struct{ name, yaml, want string }{
		{"missing role", head + "  - id: x\n    agent: {role: ghost}\n", "no such role"},
		{"stale pin", head + "  - id: x\n    agent: {role: coder@1}\n", "pins version 1, the role is at version 2"},
		{"default model the harness cannot use", head + "  - id: x\n    agent: {role: gpt-coder}\n", "defaults to openai/gpt-x, which harness claude-code cannot use"},
		{"a tool the harness lacks", head + "  - id: x\n    agent: {role: browser, harness: pi}\n", "role browser allows web-fetch, which harness pi does not have"},
		{"a tool codex lacks", head + "  - id: x\n    agent: {role: browser, harness: codex}\n", "role browser allows web-fetch, which harness codex does not have"},
		{"reviewer outside a verdict group", head + "  - id: x\n    agent: {role: code-reviewer}\n", "put it in a parallel group with an agent-verdict gate"},
		{"coder judged by an agent-verdict gate", head + checks + "  - id: r\n    parallel: [{agent: {role: coder}}]\n    gate: {type: agent-verdict}\n", "does not return a review verdict"},
		{"refiner in a workflow", head + "  - id: x\n    agent: {role: refiner}\n", "only refinement runs it"},
		// M7 (D122): writers of one group run at the same time.
		{"a group of writers without an id", head + "  - parallel: [{id: a, agent: {role: coder}}, {id: b, agent: {role: coder}}]\n",
			"a group of writers needs an id"},
		{"a group of writers with a gate", head + "  - id: g\n    parallel: [{id: a, agent: {role: coder}}, {id: b, agent: {role: coder}}]\n    gate: {type: command}\n",
			"a group of writers runs them at the same time and has no gate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := ParseWorkflow([]byte(tt.yaml))
			if err != nil {
				t.Fatal(err)
			}
			_, err = ResolveRoles(w, lookupIn(coderRole, reviewerRole, foreign, browser, refinerRole))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("a group of writers with an id and no gate, and a single writer without", func(t *testing.T) {
		for _, y := range []string{
			head + "  - id: g\n    parallel: [{id: a, agent: {role: coder}}, {id: b, agent: {role: coder}}]\n",
			head + "  - parallel: [{id: a, agent: {role: coder}}]\n    id: one\n    gate: {type: command}\n",
		} {
			w, err := ParseWorkflow([]byte(y))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveRoles(w, lookupIn(coderRole)); err != nil {
				t.Errorf("%s: %v", y, err)
			}
		}
	})
	t.Run("an explicit model overrides the role default", func(t *testing.T) {
		w, err := ParseWorkflow([]byte(head + "  - id: x\n    agent: {role: gpt-coder, model: anthropic/claude-sonnet-5-5}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveRoles(w, lookupIn(foreign)); err != nil {
			t.Fatal(err)
		}
	})
}

var refinerRole = Role{Name: "refiner", Version: 1, SystemPrompt: "x", AllowedTools: []string{"read", "grep"}, OutputContract: ContractRefinedSpec}

// D65: refinement runs only a role returning a refined spec.
func TestResolveRefinementRoles(t *testing.T) {
	w, err := ParseWorkflow([]byte("name: refine\nversion: 1\nsteps:\n  - id: refine\n    agent: {role: refiner}\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveRefinementRoles(w, lookupIn(refinerRole))
	if err != nil || got["refiner"].OutputContract != ContractRefinedSpec {
		t.Fatalf("ResolveRefinementRoles = %+v, %v", got, err)
	}
	coderOnly, _ := ParseWorkflow([]byte("name: refine\nversion: 1\nsteps:\n  - id: refine\n    agent: {role: coder}\n"))
	if _, err := ResolveRefinementRoles(coderOnly, lookupIn(coderRole)); err == nil || !strings.Contains(err.Error(), "does not return a refined spec") {
		t.Fatalf("a coder as refiner: err = %v", err)
	}
}

var plannerRole = Role{Name: "planner", Version: 1, SystemPrompt: "x", AllowedTools: []string{"read", "grep"}, OutputContract: ContractIssueBreakdown}

// D178: planning runs only a role returning an issue breakdown, and no
// workflow or refinement runs one.
func TestResolvePlanRoles(t *testing.T) {
	plan, err := ParseWorkflow([]byte("name: plan\nversion: 1\nsteps:\n  - id: plan\n    agent: {role: planner}\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolvePlanRoles(plan, lookupIn(plannerRole))
	if err != nil || got["planner"].OutputContract != ContractIssueBreakdown {
		t.Fatalf("ResolvePlanRoles = %+v, %v", got, err)
	}
	if _, err := ResolvePlanRoles(plan, lookupIn(Role{Name: "planner", Version: 1, SystemPrompt: "x", OutputContract: ContractRefinedSpec})); err == nil || !strings.Contains(err.Error(), "does not return an issue breakdown") {
		t.Errorf("a refiner as planner: err = %v", err)
	}
	if _, err := ResolveRefinementRoles(plan, lookupIn(plannerRole)); err == nil || !strings.Contains(err.Error(), "does not return a refined spec") {
		t.Errorf("a planner as refiner: err = %v", err)
	}
	if _, err := ResolveRoles(plan, lookupIn(plannerRole)); err == nil || !strings.Contains(err.Error(), "only planning runs it") {
		t.Errorf("a planner in a workflow: err = %v", err)
	}
}

// M21 (D274): a workflow may run a role returning an issue breakdown only as
// the one step before plan.propose, and plan.propose proposes only such a step.
func TestResolveRolesDelegation(t *testing.T) {
	const lead = "name: delegate\nversion: 1\nsteps:\n  - id: lead\n    agent: {role: planner}\n"
	ok, err := ParseWorkflow([]byte(lead + "  - id: delegate\n    action: plan.propose\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveRoles(ok, lookupIn(plannerRole)); err != nil || got["planner"].OutputContract != ContractIssueBreakdown {
		t.Fatalf("delegating workflow: %+v, %v", got, err)
	}
	for name, tc := range map[string]struct{ yaml, want string }{
		"a planner with no proposal": {lead, "only planning runs it"},
		"a planner not followed by the proposal": {lead + "  - id: code\n    agent: {role: coder}\n  - id: delegate\n    action: plan.propose\n",
			"plan.propose must be the next step"},
		"a proposal after a coder": {"name: w\nversion: 1\nsteps:\n  - id: code\n    agent: {role: coder}\n  - id: delegate\n    action: plan.propose\n",
			"proposes the issue breakdown the step before returns"},
		"a lead in a group": {"name: w\nversion: 1\nsteps:\n  - id: g\n    parallel:\n      - {id: a, agent: {role: planner}}\n      - {id: b, agent: {role: planner}}\n  - id: delegate\n    action: plan.propose\n",
			"not in a parallel group"},
	} {
		t.Run(name, func(t *testing.T) {
			w, err := ParseWorkflow([]byte(tc.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveRoles(w, lookupIn(plannerRole, coderRole)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := ParseWorkflow([]byte(lead + "  - id: delegate\n    action: plan.propose\n  - id: code\n    agent: {role: coder}\n")); err == nil || !strings.Contains(err.Error(), "plan.propose must be the last step") {
		t.Errorf("a step after the proposal: err = %v", err)
	}
}

var investigatorRole = Role{Name: "bug-investigator", Version: 1, SystemPrompt: "x", AllowedTools: []string{"read"}, OutputContract: ContractBugFindings}

// M6 (D94): a step can be conditional on an investigation's findings; the
// condition must name a field of that step's result with a value of its kind.
func TestResolveRolesConditions(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n  - id: investigate\n    agent: {role: bug-investigator}\n"
	ok := head + "  - id: reproduce\n    agent: {role: coder}\n    when: {step: investigate, field: testable, equals: true}\n" +
		"  - id: decide\n    gate: {type: human}\n    when: {step: investigate, field: confidence, equals: low}\n"
	w, err := ParseWorkflow([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveRoles(w, lookupIn(coderRole, investigatorRole)); err != nil {
		t.Fatalf("valid conditions: %v", err)
	}
	if w.Steps[1].When.Equals != true {
		t.Errorf("when = %+v", w.Steps[1].When)
	}
	tests := []struct{ name, yaml, want string }{
		{"a field the result lacks", head + "  - id: r\n    agent: {role: coder}\n    when: {step: investigate, field: root_cause, equals: x}\n", `has no field "root_cause"`},
		{"a value of the wrong kind", head + "  - id: r\n    agent: {role: coder}\n    when: {step: investigate, field: testable, equals: maybe}\n", "testable is a bool, not a string"},
		{"a step without a result", "name: w\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: r\n    agent: {role: coder}\n    when: {step: implement, field: testable, equals: true}\n", "returns no result a step can depend on"},
		{"an investigator in a group", "name: w\nversion: 1\nsteps:\n  - id: p\n    parallel: [{agent: {role: bug-investigator}}]\n", "run it as its own step"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := ParseWorkflow([]byte(tt.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveRoles(w, lookupIn(coderRole, investigatorRole)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}
