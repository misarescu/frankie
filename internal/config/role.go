package config

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/misarescu/frankie/internal/domain"
)

// Role is a resolved role (docs/spec/03-workflows-and-gates.md, Roles): the
// role file with its system prompt read in, ready to be snapshotted into a
// run's input with the workflow so a running workflow never sees a later
// prompt. Its JSON form is part of recorded workflow histories.
type Role struct {
	Name         string `json:"name"`
	Version      int    `json:"version"`
	SystemPrompt string `json:"systemPrompt"`
	// AllowedTools are harness-neutral tool names; empty means the harness's defaults.
	AllowedTools []string `json:"allowedTools,omitempty"`
	DefaultModel string   `json:"defaultModel,omitempty"`
	// DefaultHarness runs a step of the role that names no harness; empty
	// means the platform's (D169).
	DefaultHarness string `json:"defaultHarness,omitempty"`
	// DefaultBudgetUSD caps a step of the role that sets no budget of its
	// own; zero means the platform's (D169).
	DefaultBudgetUSD float64 `json:"defaultBudgetUSD,omitempty"`
	// OpenIssue offers a step of the role the open-issue tool: the agent may
	// open a follow-up issue, written at once as a draft labelled
	// agent-proposed (D177). Off by default.
	OpenIssue bool `json:"openIssue,omitempty"`
	// FactoryDriver offers a step of the role the factory-driver MCP server (M17,
	// D211): tools to read a stage and a flag's rollout and to propose a rollout
	// step. Only the release agent's sessions offer it; a workflow step of the
	// role does not. Off by default.
	FactoryDriver bool `json:"factoryDriver,omitempty"`
	// Verify offers a step of the role the verify MCP server (M20, D246): tools
	// to save evidence and to list the open findings of the target under test.
	// Only a Verify run's session offers it; a workflow step of the role does
	// not. Off by default.
	Verify bool `json:"verify,omitempty"`
	// OutputContract names the structured result the role returns, if any.
	OutputContract string `json:"outputContract,omitempty"`
	// MayAnswer lets a step of the role that pushes nothing on its first pass
	// end the run done with its final message posted on the issue, instead of
	// failing for making no changes (D284): the Verify mapper finding the map
	// current. Off by default.
	MayAnswer bool `json:"mayAnswer,omitempty"`
}

// ContractReviewVerdict is the output contract of reviewer roles: a
// domain.ReviewVerdict, described to the agent by roles/schemas/review-verdict.json.
const ContractReviewVerdict = "review-verdict"

// ContractRefinedSpec is the output contract of the refiner role: a
// domain.RefinedSpec, described by roles/schemas/refined-spec.json (D65). Only
// refinement runs such a role, never a workflow definition.
const ContractRefinedSpec = "refined-spec"

// ContractIssueBreakdown is the output contract of the planner role: a
// domain.IssueBreakdown, described by roles/schemas/issue-breakdown.json
// (D178). Only planning runs such a role, never a workflow definition.
const ContractIssueBreakdown = "issue-breakdown"

// ContractTriagePick is the output contract of the triage role: a
// domain.TriagePick, the workflow it picked for an issue and why, described by
// roles/schemas/triage-pick.json (D270). Only triage runs such a role, never a
// workflow definition.
const ContractTriagePick = "triage-pick"

// ContractVerifyReport is the output contract of the verifier role: a Verify
// run's report of journeys, findings and what it could not cover, described by
// roles/schemas/verify-report.json (D246). Only a Verify run executes such a
// role, never a workflow definition.
const ContractVerifyReport = "verify-report"

// roleFile is a role as written in roles/<name>.yaml or .factory/roles/<name>.yaml.
type roleFile struct {
	Name             string          `json:"name"`
	Version          int             `json:"version"`
	SystemPromptFile string          `json:"system_prompt_file"`
	Skills           []string        `json:"skills,omitempty"`
	AllowedTools     []string        `json:"allowed_tools,omitempty"`
	MCPServers       []string        `json:"mcp_servers,omitempty"`
	DefaultModel     string          `json:"default_model,omitempty"`
	DefaultHarness   string          `json:"default_harness,omitempty"`
	DefaultBudgetUSD float64         `json:"default_budget_usd,omitempty"`
	OpenIssue        bool            `json:"open_issue,omitempty"`
	FactoryDriver    bool            `json:"factory_driver,omitempty"`
	Verify           bool            `json:"verify,omitempty"`
	OutputContract   *outputContract `json:"output_contract,omitempty"`
	MayAnswer        bool            `json:"may_answer,omitempty"`
}

type outputContract struct {
	Schema string `json:"schema"`
}

// Tools a role may allow, by harness-neutral name. bash:readonly is a shell
// limited to commands that do not change the workspace.
var roleTools = []string{"read", "grep", "glob", "edit", "write", "bash", "bash:readonly", "web-fetch"}

var outputContracts = []string{ContractReviewVerdict, ContractRefinedSpec, ContractBugFindings, ContractIssueBreakdown, ContractTriagePick, ContractVerifyReport, ContractInvestigationReport}

// ContractBugFindings is the output contract of an investigating role: a
// domain.BugFindings, described by roles/schemas/bug-findings.json (D94). Its
// step reads the code without changing it, and later steps can depend on it.
const ContractBugFindings = "bug-findings"

// ContractInvestigationReport is the output contract of the `investigate`
// playbook's role: a domain.InvestigationReport, described by
// roles/schemas/investigation-report.json (D271). Its step reads the code
// without changing it, and the issue.comment action posts the report.
const ContractInvestigationReport = "investigation-report"

// The release agent's output contracts (D129): a release's notes and the
// analysis of a failed verification. Its sessions pick one per step; a role
// file does not declare them, since no workflow step runs the release agent.
// ContractRolloutAdvice is a rollout step's advice session (D212): it has no
// result to read, its answer is the proposal it records through the
// factory-driver server, so it has no schema; the contract keeps it read-only.
const (
	ContractReleaseNotes    = "release-notes"
	ContractReleaseAnalysis = "release-analysis"
	ContractRolloutAdvice   = "rollout-advice"
)

// contractFields are the result fields of an output contract a step can be
// conditional on (`when`), with their kinds.
var contractFields = map[string]map[string]string{ContractBugFindings: domain.BugFindingsFields}

const maxSystemPrompt = 64 << 10

// maxRoleBudgetUSD bounds a role's default budget: a typo does not become a
// step that may spend thousands.
const maxRoleBudgetUSD = 1000

// ParseRole parses and validates a role file. readFile reads the files it
// references (the system prompt), by slash-separated path relative to the
// directory holding the role.
func ParseRole(raw []byte, readFile func(name string) ([]byte, error)) (Role, error) {
	var f roleFile
	if err := yaml.UnmarshalStrict(raw, &f); err != nil {
		return Role{}, fmt.Errorf("role: %w", err)
	}
	r := Role{Name: f.Name, Version: f.Version, AllowedTools: f.AllowedTools, DefaultModel: f.DefaultModel,
		DefaultHarness: f.DefaultHarness, DefaultBudgetUSD: f.DefaultBudgetUSD, OpenIssue: f.OpenIssue, FactoryDriver: f.FactoryDriver, Verify: f.Verify, MayAnswer: f.MayAnswer}
	var errs []error
	errf := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !identifierRE.MatchString(f.Name) || len(f.Name) > maxIdentifierLength {
		errf("name: %q must be lowercase letters, digits and dashes, at most %d characters", f.Name, maxIdentifierLength)
	}
	if f.Version < 1 {
		errf("version: must be at least 1")
	}
	switch {
	case f.SystemPromptFile == "":
		errf("system_prompt_file: is required")
	case !fs.ValidPath(f.SystemPromptFile) || f.SystemPromptFile == ".":
		errf("system_prompt_file: %q must be a relative path inside the roles directory", f.SystemPromptFile)
	default:
		b, err := readFile(f.SystemPromptFile)
		switch {
		case err != nil:
			errf("system_prompt_file: %w", err)
		case len(b) > maxSystemPrompt:
			errf("system_prompt_file: %s is larger than %d bytes", f.SystemPromptFile, maxSystemPrompt)
		case strings.TrimSpace(string(b)) == "":
			errf("system_prompt_file: %s is empty", f.SystemPromptFile)
		default:
			r.SystemPrompt = string(b)
		}
	}
	// The runner cannot install skills or MCP servers yet (docs/spec/04).
	if len(f.Skills) > 0 {
		errf("skills: not available yet")
	}
	if len(f.MCPServers) > 0 {
		errf("mcp_servers: not available yet")
	}
	for _, t := range f.AllowedTools {
		if !slices.Contains(roleTools, t) {
			errf("allowed_tools: unknown tool %q (known: %s)", t, strings.Join(roleTools, ", "))
		}
	}
	if slices.Contains(f.AllowedTools, "bash") && slices.Contains(f.AllowedTools, "bash:readonly") {
		errf("allowed_tools: bash and bash:readonly together")
	}
	if f.DefaultModel != "" && !modelRefRE.MatchString(f.DefaultModel) {
		errf("default_model: %q must be a model ref <provider>/<model>", f.DefaultModel)
	}
	if h := f.DefaultHarness; h != "" {
		known, ok := harnesses[h]
		switch {
		case !ok:
			errf("default_harness: unknown harness %q (known: %s)", h, strings.Join(HarnessNames(), ", "))
		case !known.available:
			errf("default_harness: %q is not available yet", h)
		default:
			for _, tool := range f.AllowedTools {
				if slices.Contains(known.lacks, tool) {
					errf("default_harness: harness %s does not have the tool %s that allowed_tools lists", h, tool)
				}
			}
			if f.DefaultModel != "" && modelRefRE.MatchString(f.DefaultModel) {
				if err := harnessCanUse(h, f.DefaultModel); err != nil {
					errf("default_model: %s, which default_harness %s cannot use (%w)", f.DefaultModel, h, err)
				}
			}
		}
	}
	if f.DefaultBudgetUSD < 0 || f.DefaultBudgetUSD > maxRoleBudgetUSD {
		errf("default_budget_usd: %v must be between 0 and %v", f.DefaultBudgetUSD, maxRoleBudgetUSD)
	}
	if f.OutputContract != nil {
		if !slices.Contains(outputContracts, f.OutputContract.Schema) {
			errf("output_contract.schema: unknown contract %q (known: %s)", f.OutputContract.Schema, strings.Join(outputContracts, ", "))
		}
		r.OutputContract = f.OutputContract.Schema
	}
	if f.OpenIssue && r.OutputContract == ContractRefinedSpec {
		errf("open_issue: the refiner's step is read-only and its result is the spec; a role returning a refined spec cannot open issues")
	}
	if err := errors.Join(errs...); err != nil {
		return Role{}, fmt.Errorf("role %q: %w", f.Name, err)
	}
	return r, nil
}

// RoleLookup finds a role by name.
type RoleLookup func(name string) (Role, error)

// ResolveRoles cross-checks a validated workflow against its roles (FR-WF-5):
// every role exists, a pinned version matches the role's, the role's default
// model suits the step's harness, and reviewer roles (those returning a
// verdict) sit exactly in parallel groups judged by an agent-verdict gate. It
// returns the roles the workflow uses, by name, for the run's snapshot. A role
// returning a refined spec or an issue breakdown belongs to refinement or
// planning and is rejected here.
func ResolveRoles(w Workflow, lookup RoleLookup) (map[string]Role, error) {
	return resolveRoles(w, lookup, "")
}

// ResolveRefinementRoles is ResolveRoles for the refinement definition (D65):
// its agent steps must use a role returning a refined spec.
func ResolveRefinementRoles(w Workflow, lookup RoleLookup) (map[string]Role, error) {
	return resolveRoles(w, lookup, ContractRefinedSpec)
}

// ResolvePlanRoles is ResolveRoles for the planning definition (D178): its
// agent steps must use a role returning an issue breakdown.
func ResolvePlanRoles(w Workflow, lookup RoleLookup) (map[string]Role, error) {
	return resolveRoles(w, lookup, ContractIssueBreakdown)
}

// ResolveTriageRoles is ResolveRoles for the triage definition (D270): its
// agent step must use a role returning a triage pick.
func ResolveTriageRoles(w Workflow, lookup RoleLookup) (map[string]Role, error) {
	return resolveRoles(w, lookup, ContractTriagePick)
}

// ownContracts are the output contracts of roles that only one built-in run
// executes, not a workflow definition: refinement (D65) and planning (D178).
var ownContracts = map[string]string{ContractRefinedSpec: "refinement", ContractIssueBreakdown: "planning", ContractTriagePick: "triage", ContractVerifyReport: "a Verify run"}

// resolveRoles checks the roles of a workflow; own is the contract every role
// must return when the definition is refinement's or planning's, and empty for
// a workflow, where no role may return one.
func resolveRoles(w Workflow, lookup RoleLookup, own string) (map[string]Role, error) {
	out := map[string]Role{}
	var errs []error
	// A definition that proposes a plan (D274) is the one workflow whose lead
	// step returns an issue breakdown.
	delegates := slices.ContainsFunc(w.Steps, func(s Step) bool { return s.Action == ActionPlanPropose })
	check := func(path string, s Step, verdictGroup bool) {
		a := s.Agent
		name := a.RoleName()
		r, ok := out[name]
		if !ok {
			var err error
			if r, err = lookup(name); err != nil {
				errs = append(errs, fmt.Errorf("%s.agent.role: %w", path, err))
				return
			}
			out[name] = r
		}
		if _, pin, pinned := strings.Cut(a.Role, "@"); pinned && pin != fmt.Sprint(r.Version) {
			errs = append(errs, fmt.Errorf("%s.agent.role: %s pins version %s, the role is at version %d", path, a.Role, pin, r.Version))
		}
		harness := a.harness(r)
		if _, ok := harnesses[harness]; !ok {
			errs = append(errs, fmt.Errorf("%s.agent: role %s defaults to harness %q, which is not known", path, name, harness))
		}
		for _, tool := range r.AllowedTools {
			if slices.Contains(harnesses[harness].lacks, tool) {
				errs = append(errs, fmt.Errorf("%s.agent: role %s allows %s, which harness %s does not have", path, name, tool, harness))
			}
		}
		switch {
		case a.Model != "" && a.Harness == "":
			// The parse left this to the role's harness (D169).
			if err := harnessCanUse(harness, a.Model); err != nil {
				errs = append(errs, fmt.Errorf("%s.agent.model: %w", path, err))
			}
		case a.Model == "" && r.DefaultModel != "":
			if err := harnessCanUse(harness, r.DefaultModel); err != nil {
				errs = append(errs, fmt.Errorf("%s.agent: role %s defaults to %s, which harness %s cannot use (%w); set a model", path, name, r.DefaultModel, harness, err))
			}
		}
		used, ownRun := ownContracts[r.OutputContract]
		switch reviewer := r.OutputContract == ContractReviewVerdict; {
		case own != "" && r.OutputContract != own:
			errs = append(errs, fmt.Errorf("%s.agent.role: %s does not return %s, so %s cannot use it", path, name, contractNouns[own], ownContracts[own]))
		case own == "" && r.OutputContract == ContractIssueBreakdown && delegates && strings.Contains(path, ".parallel["):
			errs = append(errs, fmt.Errorf("%s.agent.role: %s returns an issue breakdown; run it as its own step, not in a parallel group", path, name))
		case own == "" && ownRun && (!delegates || r.OutputContract != ContractIssueBreakdown):
			errs = append(errs, fmt.Errorf("%s.agent.role: %s returns %s; only %s runs it, not a workflow", path, name, contractNouns[r.OutputContract], used))
		case verdictGroup && !reviewer:
			errs = append(errs, fmt.Errorf("%s.agent.role: %s does not return a review verdict, so an agent-verdict gate cannot judge it", path, name))
		case !verdictGroup && reviewer:
			errs = append(errs, fmt.Errorf("%s.agent.role: %s returns a review verdict; put it in a parallel group with an agent-verdict gate", path, name))
		case r.OutputContract == ContractBugFindings && strings.Contains(path, ".parallel["):
			errs = append(errs, fmt.Errorf("%s.agent.role: %s returns bug findings; run it as its own step, not in a parallel group", path, name))
		}
	}
	for i, s := range w.Steps {
		path := fmt.Sprintf("steps[%d]", i)
		switch s.Kind() {
		case StepAgent:
			check(path, s, false)
		case StepParallel:
			verdictGroup := s.Gate != nil && s.Gate.Type == domain.GateAgentVerdict
			for j, b := range s.Parallel {
				check(fmt.Sprintf("%s.parallel[%d]", path, j), b, verdictGroup)
			}
			// Writers of one group run at the same time and their branches
			// are merged as the group's <id>-merge step (D122).
			if !verdictGroup && len(s.Parallel) > 1 {
				if s.ID == "" {
					errs = append(errs, fmt.Errorf("%s: a group of writers needs an id, which names its merge step (<id>-merge)", path))
				}
				if s.Gate != nil {
					errs = append(errs, fmt.Errorf("%s.gate: a group of writers runs them at the same time and has no gate; add the gate as the next step", path))
				}
			}
		}
	}
	if own == "" {
		errs = append(errs, checkConditions(w, out)...)
		errs = append(errs, checkLead(w, out)...)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("workflow %q: %w", w.Name, err)
	}
	return out, nil
}

// checkLead checks the two steps of a delegating workflow (D274): the action
// proposes what the step before returned, so one agent step of a role that
// returns an issue breakdown comes right before it, and nothing else returns one.
func checkLead(w Workflow, roles map[string]Role) []error {
	var errs []error
	for i, s := range w.Steps {
		returns := s.Kind() == StepAgent && roles[s.Agent.RoleName()].OutputContract == ContractIssueBreakdown
		follows := i+1 < len(w.Steps) && w.Steps[i+1].Action == ActionPlanPropose
		if returns && !follows {
			errs = append(errs, fmt.Errorf("steps[%d]: %s returns an issue breakdown, so %s must be the next step", i, s.Agent.RoleName(), ActionPlanPropose))
		}
		if s.Action == ActionPlanPropose && (i == 0 || w.Steps[i-1].Kind() != StepAgent || roles[w.Steps[i-1].Agent.RoleName()].OutputContract != ContractIssueBreakdown) {
			errs = append(errs, fmt.Errorf("steps[%d]: %s proposes the issue breakdown the step before returns; that step must be an agent step of a role that returns one", i, ActionPlanPropose))
		}
	}
	return errs
}

// contractNouns say what an own contract returns, for messages.
var contractNouns = map[string]string{ContractRefinedSpec: "a refined spec", ContractIssueBreakdown: "an issue breakdown", ContractTriagePick: "a triage pick", ContractVerifyReport: "a Verify report"}

// checkConditions checks each `when` against the role of the step it reads:
// that step returns a contract with the field, and the value has its kind (D94).
func checkConditions(w Workflow, roles map[string]Role) []error {
	contracts := map[string]string{}
	for _, s := range w.Steps {
		if s.Kind() == StepAgent {
			contracts[s.ID] = roles[s.Agent.RoleName()].OutputContract
		}
	}
	var errs []error
	for i, s := range w.Steps {
		if s.When == nil {
			continue
		}
		path := fmt.Sprintf("steps[%d].when", i)
		fields := contractFields[contracts[s.When.Step]]
		kind, ok := fields[s.When.Field]
		switch {
		case fields == nil:
			errs = append(errs, fmt.Errorf("%s: step %q returns no result a step can depend on", path, s.When.Step))
		case !ok:
			errs = append(errs, fmt.Errorf("%s: step %q's result has no field %q", path, s.When.Step, s.When.Field))
		case kind != s.When.kind():
			errs = append(errs, fmt.Errorf("%s: %s is a %s, not a %s", path, s.When.Field, kind, s.When.kind()))
		}
	}
	return errs
}
