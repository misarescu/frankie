package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/misarescu/frankie/internal/domain"
)

// Workflow is a workflow definition (docs/spec/03-workflows-and-gates.md): the
// steps the generic interpreter runs for an issue. ParseWorkflow fills in every
// default except an agent step's harness and budget, which ApplyRoleDefaults
// fills from the step's role, so the definition snapshotted into a run's input
// (invariant 4) is explicit and does not depend on the defaults of a later
// control plane.
//
// The JSON form of these types is part of recorded workflow histories: renaming
// or retyping a field breaks replay of runs that snapshotted the old form.
type Workflow struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	// Selectable lets triage pick the workflow for an issue (D220, D269); the
	// Description is what triage reads to choose. Both are omitted from JSON
	// when unset so histories recorded before M21 replay.
	Selectable  bool   `json:"selectable,omitempty"`
	Description string `json:"description,omitempty"`
	Steps       []Step `json:"steps"`
}

// MaxDescriptionLength bounds a selectable workflow's description: triage
// reads every candidate's, so they stay short.
const MaxDescriptionLength = 300

// StepKind is what a step does.
type StepKind string

// Step kinds.
const (
	StepAgent    StepKind = "agent"
	StepGate     StepKind = "gate"
	StepParallel StepKind = "parallel"
	StepAction   StepKind = "action"
)

// Step is one entry of a workflow. Exactly one of Agent, Parallel, Action or a
// standalone Gate is set; a parallel group may also carry a trailing Gate that
// is evaluated after all its branches finish.
type Step struct {
	ID        string   `json:"id,omitempty"`
	Agent     *Agent   `json:"agent,omitempty"`
	Inputs    []string `json:"inputs,omitempty"`
	Timeout   Duration `json:"timeout,omitempty"`
	BudgetUSD float64  `json:"budgetUSD,omitempty"`
	Parallel  []Step   `json:"parallel,omitempty"`
	Gate      *Gate    `json:"gate,omitempty"`
	Action    string   `json:"action,omitempty"`
	// OnFail applies to a merge-queue.enqueue action (D89): what happens when
	// the queue sends the change request back (a conflict, or a failed check
	// after the update). fail (the default) or {goto, maxLoops}.
	OnFail *OnFail `json:"onFail,omitempty"`
	// When makes an agent step or a gate run only if an earlier step's result
	// says so (D94); a step whose condition does not hold is skipped.
	When *When `json:"when,omitempty"`
}

// When is a condition on an earlier step's structured result: the field of
// that step's output contract equals the value.
type When struct {
	Step   string `json:"step"`
	Field  string `json:"field"`
	Equals any    `json:"equals"`
}

// kind is the kind of value the condition compares with: bool or string.
func (w When) kind() string {
	switch w.Equals.(type) {
	case bool:
		return "bool"
	case string:
		return "string"
	}
	return ""
}

// Holds reports whether a result's field value meets the condition.
func (w When) Holds(value any) bool { return value == w.Equals }

// Kind reports the step's kind, or "" when the fields do not form exactly one kind.
func (s Step) Kind() StepKind {
	var kinds []StepKind
	if s.Agent != nil {
		kinds = append(kinds, StepAgent)
	}
	if s.Parallel != nil {
		kinds = append(kinds, StepParallel)
	}
	if s.Action != "" {
		kinds = append(kinds, StepAction)
	}
	if s.Gate != nil && s.Parallel == nil {
		kinds = append(kinds, StepGate)
	}
	if len(kinds) != 1 {
		return ""
	}
	return kinds[0]
}

// Agent says which role runs a step, with which harness and model.
type Agent struct {
	// Role is a role name, optionally pinned as "name@version".
	Role    string `json:"role"`
	Harness string `json:"harness,omitempty"`
	// Model is a model ref "<provider>/<model>". Empty means the role's default
	// model, then the platform's.
	Model string `json:"model,omitempty"`
}

// RoleName is the role without its version pin.
func (a Agent) RoleName() string {
	name, _, _ := strings.Cut(a.Role, "@")
	return name
}

// Gate is a gate's definition. Which fields apply depends on Type.
type Gate struct {
	Type   domain.GateType   `json:"type"`
	Policy domain.GatePolicy `json:"policy,omitempty"`
	// OnFail is what a failed blocking gate does; advisory gates have none.
	OnFail *OnFail `json:"onFail,omitempty"`
	// Run lists the commands of a command gate, run in order in one fresh pod.
	Run []string `json:"run,omitempty"`
	// Suites selects the project's named suites instead of listing commands
	// (M20, D215, D242): by phase, tag or name. Exclusive with Run.
	Suites *SuiteSelector `json:"suites,omitempty"`
	// Require is how an agent-verdict gate combines its reviewers' verdicts.
	Require Require `json:"require,omitempty"`
	// Timeout bounds a command gate's pod or a human gate's wait.
	Timeout Duration `json:"timeout,omitempty"`
	// OnTimeout is what a human gate does when nobody decided in time.
	OnTimeout OnTimeout `json:"onTimeout,omitempty"`
	// Expect is what a command gate's commands must do to pass: pass (the
	// default) or fail, for a test that must show a bug before it is fixed
	// (D95).
	Expect Expect `json:"expect,omitempty"`
	// Repos is where a command gate runs when the issue spans several
	// repositories (D175): in every changed one (the default, also when empty), or in the
	// project's primary repository alone (D184), for a gate that belongs to
	// the project as a whole, such as its end-to-end suite (D116).
	Repos GateRepos `json:"repos,omitempty"`
	// Step is the earlier agent step whose changes a preserve gate keeps:
	// none of the files it changed may change again (D95).
	Step string `json:"step,omitempty"`
	// SendBack lets a person send the change back to an earlier step from a
	// human gate, with their comment as that step's feedback (D95).
	SendBack *OnFail `json:"sendBack,omitempty"`
	// Suite is the project's suite a benchmark gate runs, on the change and on
	// its base (M21, D272). The suite prints `METRIC <name> <value> [unit]`
	// lines.
	Suite string `json:"suite,omitempty"`
	// Runs is how many times a benchmark gate runs the suite on each side
	// (default DefaultBenchmarkRuns).
	Runs int `json:"runs,omitempty"`
	// Metric is the metric a benchmark gate compares: the first the suite
	// prints when empty.
	Metric string `json:"metric,omitempty"`
	// Better is the direction of improvement of the metric: lower (the
	// default) or higher.
	Better domain.Better `json:"better,omitempty"`
	// MinGain is the smallest improvement of the median, in percent of the
	// base's, a benchmark gate keeps.
	MinGain Percent `json:"minGain,omitempty"`
}

// Percent is a number of percent, written `2` or `2%`.
type Percent float64

// UnmarshalJSON accepts a number or a string with an optional trailing %.
func (p *Percent) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var f float64
		if err := json.Unmarshal(b, &f); err != nil {
			return errors.New(`percent must be a number like 2 or a string like "2%"`)
		}
		*p = Percent(f)
		return nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%")), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("percent %q must be a number like 2 or 2%%", s)
	}
	*p = Percent(f)
	return nil
}

// Expect is what a command gate's commands must do for the gate to pass.
type Expect string

// Expectations of a command gate.
const (
	ExpectPass Expect = "pass"
	ExpectFail Expect = "fail"
)

// GateRepos says in which repositories of a multi-repository run a command gate
// runs.
type GateRepos string

// Where a command gate runs.
const (
	GateReposChanged GateRepos = "changed"
	GateReposPrimary GateRepos = "primary"
)

// Require combines several reviewers' verdicts.
type Require string

// Ways to combine verdicts.
const (
	RequireAll      Require = "all"
	RequireAny      Require = "any"
	RequireMajority Require = "majority"
)

// OnTimeout is what a human gate does when its timeout passes.
type OnTimeout string

// Human gate timeout behaviors. Escalating a human gate needs a notification
// channel the platform does not have yet, so it is not accepted.
const (
	OnTimeoutFail   OnTimeout = "fail"
	OnTimeoutExtend OnTimeout = "extend"
)

// OnFailAction is what a failed blocking gate does.
type OnFailAction string

// onFail actions.
const (
	OnFailFail     OnFailAction = "fail"
	OnFailEscalate OnFailAction = "escalate" // route to a human gate
	OnFailGoto     OnFailAction = "goto"     // loop back to an earlier step
)

// OnFail is a gate's failure handling. In YAML it is "fail", "escalate" or
// {goto: <step-id>, maxLoops: N}.
type OnFail struct {
	Action   OnFailAction `json:"action"`
	Goto     string       `json:"goto,omitempty"`
	MaxLoops int          `json:"maxLoops,omitempty"`
}

// UnmarshalJSON accepts the string forms and the strict goto object.
func (o *OnFail) UnmarshalJSON(b []byte) error {
	var short string
	if err := json.Unmarshal(b, &short); err == nil {
		*o = OnFail{Action: OnFailAction(short)}
		return nil
	}
	type plain OnFail
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p plain
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("onFail: %w", err)
	}
	if p.Action == "" && p.Goto != "" {
		p.Action = OnFailGoto
	}
	*o = OnFail(p)
	return nil
}

// Duration is a time.Duration written as a Go duration string ("90m").
type Duration time.Duration

// UnmarshalJSON parses a duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"30m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON writes the duration string, so a snapshot round-trips.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// Defaults filled in by ParseWorkflow.
const (
	DefaultHarness      = "claude-code"
	DefaultHumanTimeout = Duration(72 * time.Hour)
	// Bounds of a benchmark gate's runs per side (M21, D272). Fewer than four
	// cannot be significant: three against three separated completely give a
	// one-sided p of 0.05, which is not below the level.
	MinBenchmarkRuns      = 4
	DefaultBenchmarkRuns  = 6
	MaxBenchmarkRuns      = 20
	maxBenchmarkMinGain   = 1000
	MaxLoopsLimit         = 10
	defaultCommandLint    = "mise run lint"
	defaultCommandTest    = "mise run test"
	maxIdentifierLength   = 40
	maxCommandsPerGate    = 10
	maxBranchesPerGroup   = 8
	maxStepsPerDefinition = 50
)

// Harnesses the definition may name: whether the runner supports it, the
// gateway APIs it speaks, which decide the providers it can use
// (providerAPIs), and the role tools it lacks.
var harnesses = map[string]struct {
	available bool
	apis      []API
	lacks     []string // role tools the harness cannot provide
}{
	"claude-code": {available: true, apis: []API{APIAnthropic}},
	"opencode":    {available: true, apis: []API{APIAnthropic, APIOpenAI}},
	"pi":          {available: true, apis: []API{APIAnthropic, APIOpenAI}, lacks: []string{"web-fetch"}},
	"codex":       {available: true, apis: []API{APIOpenAI}, lacks: []string{"web-fetch"}},
	// Antigravity speaks only the Gemini API (D168).
	"antigravity": {available: true, apis: []API{APIGemini}},
}

// Actions the merge queue's steps depend on.
const (
	ActionOpenChangeRequest = "change-request.open"
	ActionEnqueue           = "merge-queue.enqueue"
	// ActionAdoptBranch takes the branch the control plane wrote for the run as
	// the work the later steps check (D169): a config change has no agent step.
	ActionAdoptBranch = "config-change.adopt"
	// ActionVerifyProve proves a draft feature map with a Verify run on the
	// branch that holds it (M20, D251); its onFail may loop back like the
	// queue's.
	ActionVerifyProve = "verify.prove"
	// ActionPlanPropose records the breakdown the lead step returned as the
	// issue's plan, written at once or waiting in the inbox as the project's
	// planApproval says, and ends the run (M21, D274).
	ActionPlanPropose = "plan.propose"
	// ActionIssueComment posts the run's report, an investigation's or an
	// earlier step's findings, as a comment on the issue's tracker issue
	// (M21, D271). A run that ends with it and no change request leaves the
	// issue done.
	ActionIssueComment = "issue.comment"
)

// Actions the control plane knows; the value says whether it is implemented yet.
var actions = map[string]bool{
	"change-request.open": true,
	"merge-queue.enqueue": true,  // M6, D88
	"config-change.adopt": true,  // M14, D169
	"verify.prove":        true,  // M20, D251
	"plan.propose":        true,  // M21, D274
	"release.create":      false, // M7
	"issue.comment":       true,  // M21, D271
}

// Step inputs an agent may be given. Until the native issue store (M5)
// separates them, spec and acceptance_criteria both come from the issue body.
var stepInputs = []string{"spec", "acceptance_criteria", "diff", "feedback", "findings"}

var (
	identifierRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	roleRefRE    = regexp.MustCompile(`^[a-z][a-z0-9-]*(@[1-9][0-9]*)?$`)
	// A model ref is <provider>/<model id>; the id may itself contain slashes
	// (OpenRouter's "openai/gpt-5").
	modelRefRE = regexp.MustCompile(`^[a-z][a-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._:-]*)*$`)
)

// ParseWorkflow parses a workflow definition, fills in defaults and validates
// it (FR-WF-5). Cross-checks against roles and the repo come from the caller.
func ParseWorkflow(raw []byte) (Workflow, error) {
	var w Workflow
	if err := yaml.UnmarshalStrict(raw, &w); err != nil {
		return Workflow{}, fmt.Errorf("workflow: %w", err)
	}
	w.applyDefaults()
	if err := w.Validate(); err != nil {
		return Workflow{}, err
	}
	return w, nil
}

func (w *Workflow) applyDefaults() {
	for i := range w.Steps {
		s := &w.Steps[i]
		s.applyDefaults()
		for j := range s.Parallel {
			b := &s.Parallel[j]
			b.applyDefaults()
			if b.ID == "" && b.Agent != nil {
				b.ID = b.Agent.RoleName()
			}
		}
	}
}

func (s *Step) applyDefaults() {
	if s.Action == ActionEnqueue && s.OnFail == nil {
		s.OnFail = &OnFail{Action: OnFailFail}
	}
	if s.Agent != nil {
		// The harness and the budget stay as written: a step that names
		// none takes its role's, then the platform's (ApplyRoleDefaults, D169).
		if s.Inputs == nil {
			s.Inputs = slices.Clone(stepInputs)
		}
	}
	g := s.Gate
	if g == nil {
		return
	}
	if g.Policy == "" {
		g.Policy = domain.GateBlocking
	}
	if g.OnFail == nil && g.Policy == domain.GateBlocking {
		g.OnFail = &OnFail{Action: OnFailFail}
	}
	switch g.Type {
	case domain.GateCommand:
		if len(g.Run) == 0 && g.Suites == nil {
			g.Run = []string{defaultCommandLint, defaultCommandTest}
		}
		if g.Expect == "" {
			g.Expect = ExpectPass
		}
	case domain.GateAgentVerdict:
		if g.Require == "" {
			g.Require = RequireAll
		}
	case domain.GateBenchmark:
		if g.Runs == 0 {
			g.Runs = DefaultBenchmarkRuns
		}
		if g.Better == "" {
			g.Better = domain.BetterLower
		}
	case domain.GateHuman:
		if g.Timeout == 0 {
			g.Timeout = DefaultHumanTimeout
		}
		if g.OnTimeout == "" {
			g.OnTimeout = OnTimeoutFail
		}
	}
}

// HasGate reports whether any step of the definition, or a parallel group's
// gate, is a gate of type t.
func (w Workflow) HasGate(t domain.GateType) bool {
	for _, s := range w.Steps {
		if s.Gate != nil && s.Gate.Type == t {
			return true
		}
	}
	return false
}

// Validate checks the definition's structure: step kinds, unique IDs, gate
// fields per type, loops that go back to earlier steps with a bound, harness
// and model compatibility, and that deterministic gates come before LLM gates.
func (w Workflow) Validate() error {
	v := validator{seen: map[string]StepKind{}}
	if !identifierRE.MatchString(w.Name) || len(w.Name) > maxIdentifierLength {
		v.errf("name", "%q must be lowercase letters, digits and dashes, at most %d characters", w.Name, maxIdentifierLength)
	}
	if w.Version < 1 {
		v.errf("version", "must be at least 1")
	}
	switch {
	case w.Selectable && strings.TrimSpace(w.Description) == "":
		v.errf("description", "a selectable workflow needs a description, which triage reads to choose it")
	case len(w.Description) > MaxDescriptionLength:
		v.errf("description", "%d characters, at most %d", len(w.Description), MaxDescriptionLength)
	}
	switch {
	case len(w.Steps) == 0:
		v.errf("steps", "at least one step is required")
	case len(w.Steps) > maxStepsPerDefinition:
		v.errf("steps", "%d steps, at most %d", len(w.Steps), maxStepsPerDefinition)
	}
	for i, s := range w.Steps {
		openedBefore := v.opened
		if s.Action == ActionAdoptBranch && i != 0 {
			v.errf(fmt.Sprintf("steps[%d].action", i), "%s must be the first step", ActionAdoptBranch)
		}
		if s.Action == ActionPlanPropose && i != len(w.Steps)-1 {
			// The proposal ends the run: the issue waits for its sub-issues.
			v.errf(fmt.Sprintf("steps[%d].action", i), "%s must be the last step", ActionPlanPropose)
		}
		v.step(fmt.Sprintf("steps[%d]", i), s, false)
		if s.Action == ActionEnqueue {
			// The queue merges the change request the run opened; nothing
			// runs after the merge (D88).
			if !openedBefore {
				v.errf(fmt.Sprintf("steps[%d].action", i), "%s needs an earlier %s step", ActionEnqueue, ActionOpenChangeRequest)
			}
			if i != len(w.Steps)-1 {
				v.errf(fmt.Sprintf("steps[%d].action", i), "%s must be the last step", ActionEnqueue)
			}
		}
	}
	if err := errors.Join(v.errs...); err != nil {
		return fmt.Errorf("workflow %q: %w", w.Name, err)
	}
	return nil
}

type validator struct {
	errs []error
	// seen holds the IDs of the steps validated so far (the earlier steps) and
	// their kinds, for goto targets.
	seen         map[string]StepKind
	commandGates int
	// opened: an earlier step opens the change request.
	opened bool
}

func (v *validator) errf(path, format string, args ...any) {
	v.errs = append(v.errs, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...)))
}

func (v *validator) step(path string, s Step, branch bool) {
	kind := s.Kind()
	if kind == "" {
		v.errf(path, "a step has exactly one of agent, parallel, action or gate (a parallel group may add a gate)")
		return
	}
	if branch && kind != StepAgent {
		v.errf(path, "parallel branches must be agent steps")
		return
	}
	if kind != StepAgent && (s.Inputs != nil || s.BudgetUSD != 0 || s.Timeout != 0) {
		v.errf(path, "inputs, timeout and budgetUSD apply to agent steps only")
	}

	// The step's own ID becomes a goto target only after its gate is checked:
	// a gate may not loop back to its own group.
	needsID := kind != StepParallel || s.Gate != nil
	switch {
	case s.ID == "" && needsID:
		v.errf(path+".id", "is required")
	case s.ID == "":
	case !identifierRE.MatchString(s.ID) || len(s.ID) > maxIdentifierLength:
		v.errf(path+".id", "%q must be lowercase letters, digits and dashes, at most %d characters", s.ID, maxIdentifierLength)
	case v.seen[s.ID] != "":
		v.errf(path+".id", "duplicate step id %q", s.ID)
	}

	if w := s.When; w != nil {
		switch {
		case kind != StepAgent && kind != StepGate:
			v.errf(path+".when", "applies to agent steps and gates only")
		case w.Step == "" || w.Field == "":
			v.errf(path+".when", "needs a step and a field")
		case v.seen[w.Step] != StepAgent:
			v.errf(path+".when.step", "%q is not an earlier agent step", w.Step)
		case w.kind() == "":
			v.errf(path+".when.equals", "must be true, false or a string")
		}
	}
	if s.OnFail != nil && s.Action != ActionEnqueue && s.Action != ActionVerifyProve {
		v.errf(path+".onFail", "applies to merge-queue.enqueue and verify.prove only; a gate's onFail goes in its gate")
	}
	switch kind {
	case StepAgent:
		v.agent(path, s)
	case StepAction:
		implemented, known := actions[s.Action]
		switch {
		case !known:
			v.errf(path+".action", "unknown action %q", s.Action)
		case !implemented:
			v.errf(path+".action", "%q is not available yet", s.Action)
		}
		if s.Action == ActionOpenChangeRequest {
			v.opened = true
		}
		if s.Action == ActionIssueComment && !slices.Contains(slices.Collect(maps.Values(v.seen)), StepAgent) {
			v.errf(path+".action", "%s posts what an earlier agent step returned; add an agent step before it", ActionIssueComment)
		}
		if s.OnFail != nil && (s.Action == ActionEnqueue || s.Action == ActionVerifyProve) {
			if s.OnFail.Action == OnFailEscalate {
				v.errf(path+".onFail", "nothing can accept a conflict, a failed check or a failed proof, so onFail here is fail or {goto, maxLoops}")
			} else {
				v.onFail(path+".onFail", *s.OnFail)
			}
		}
	case StepGate:
		v.gate(path+".gate", *s.Gate, false)
	case StepParallel:
		switch {
		case len(s.Parallel) == 0:
			v.errf(path+".parallel", "needs at least one branch")
		case len(s.Parallel) > maxBranchesPerGroup:
			v.errf(path+".parallel", "%d branches, at most %d", len(s.Parallel), maxBranchesPerGroup)
		}
		// Branches become goto targets with the group, after its gate.
		var branchIDs []string
		for j, b := range s.Parallel {
			bp := fmt.Sprintf("%s.parallel[%d]", path, j)
			v.step(bp, b, true)
			if b.ID != "" && (slices.Contains(branchIDs, b.ID) || b.ID == s.ID) {
				v.errf(bp+".id", "duplicate step id %q (a branch without an id is named after its role)", b.ID)
			}
			branchIDs = append(branchIDs, b.ID)
		}
		if s.Gate != nil {
			v.gate(path+".gate", *s.Gate, true)
		}
		for _, id := range branchIDs {
			if id != "" && v.seen[id] == "" {
				v.seen[id] = StepAgent
			}
		}
	}
	if !branch && s.ID != "" && v.seen[s.ID] == "" {
		v.seen[s.ID] = kind
	}
}

func (v *validator) agent(path string, s Step) {
	a := s.Agent
	if !roleRefRE.MatchString(a.Role) {
		v.errf(path+".agent.role", "%q must be a role name, optionally pinned as name@version", a.Role)
	}
	// A step that names no harness takes its role's (D169); ResolveRoles checks
	// that one, since the role is not known here.
	h, ok := harnesses[a.Harness]
	switch {
	case a.Harness == "":
	case !ok:
		v.errf(path+".agent.harness", "unknown harness %q", a.Harness)
	case !h.available:
		v.errf(path+".agent.harness", "%q is not available yet", a.Harness)
	}
	if a.Model != "" {
		switch {
		case !modelRefRE.MatchString(a.Model):
			v.errf(path+".agent.model", "%q must be a model ref <provider>/<model>", a.Model)
		case ok || a.Harness == "":
			if err := harnessCanUse(a.Harness, a.Model); err != nil {
				v.errf(path+".agent.model", "%s", err)
			}
		}
	}
	for _, in := range s.Inputs {
		if !slices.Contains(stepInputs, in) {
			v.errf(path+".inputs", "unknown input %q (known: %s)", in, strings.Join(stepInputs, ", "))
		}
	}
	if s.Timeout < 0 {
		v.errf(path+".timeout", "must be positive")
	}
	if s.BudgetUSD < 0 {
		v.errf(path+".budgetUSD", "must not be negative")
	}
}

func (v *validator) gate(path string, g Gate, trailing bool) {
	if !g.Type.Valid() || g.Type == domain.GateProviderChecks {
		v.errf(path+".type", "unknown gate type %q", g.Type)
		return
	}
	if !g.Policy.Valid() {
		v.errf(path+".policy", "unknown policy %q", g.Policy)
	}
	if g.Type != domain.GateCommand && g.Run != nil {
		v.errf(path+".run", "applies to command gates only")
	}
	if g.Type != domain.GateCommand && g.Suites != nil {
		v.errf(path+".suites", "applies to command gates only")
	}
	if g.Type != domain.GateAgentVerdict && g.Require != "" {
		v.errf(path+".require", "applies to agent-verdict gates only")
	}
	if g.Type != domain.GateHuman && g.OnTimeout != "" {
		v.errf(path+".onTimeout", "applies to human gates only")
	}
	if g.Type != domain.GateCommand && g.Expect != "" {
		v.errf(path+".expect", "applies to command gates only")
	} else if g.Expect != "" && g.Expect != ExpectPass && g.Expect != ExpectFail {
		v.errf(path+".expect", "%q must be pass or fail", g.Expect)
	}
	if g.Type != domain.GateCommand && g.Repos != "" {
		v.errf(path+".repos", "applies to command gates only")
	} else if g.Repos != "" && g.Repos != GateReposChanged && g.Repos != GateReposPrimary {
		v.errf(path+".repos", "%q must be changed or primary", g.Repos)
	}
	if g.Type != domain.GateBenchmark {
		for _, f := range []struct {
			name string
			set  bool
		}{{"suite", g.Suite != ""}, {"runs", g.Runs != 0}, {"metric", g.Metric != ""}, {"better", g.Better != ""}, {"minGain", g.MinGain != 0}} {
			if f.set {
				v.errf(path+"."+f.name, "applies to benchmark gates only")
			}
		}
	}
	if g.Type != domain.GatePreserve && g.Step != "" {
		v.errf(path+".step", "applies to preserve gates only")
	}
	if g.Type == domain.GatePreserve && v.seen[g.Step] != StepAgent {
		v.errf(path+".step", "%q is not an earlier agent step", g.Step)
	}
	if g.SendBack != nil {
		switch {
		case g.Type != domain.GateHuman:
			v.errf(path+".sendBack", "applies to human gates only")
		case g.SendBack.Action != OnFailGoto:
			v.errf(path+".sendBack", "must be {goto, maxLoops}")
		default:
			v.onFail(path+".sendBack", *g.SendBack)
		}
	}
	if g.Type == domain.GateAgentVerdict && g.Timeout != 0 {
		v.errf(path+".timeout", "an agent-verdict gate is bounded by its reviewers' timeouts")
	}
	if g.Timeout < 0 {
		v.errf(path+".timeout", "must be positive")
	}

	switch g.Type {
	case domain.GateCommand:
		v.commandGates++
		if len(g.Run) > maxCommandsPerGate {
			v.errf(path+".run", "%d commands, at most %d", len(g.Run), maxCommandsPerGate)
		}
		if g.Suites != nil {
			if len(g.Run) > 0 {
				v.errf(path+".suites", "is exclusive with run: a gate lists commands or selects suites")
			}
			for _, err := range g.Suites.validate() {
				v.errf(path+".suites", "%s", err)
			}
		}
		for i, c := range g.Run {
			if strings.TrimSpace(c) == "" {
				v.errf(fmt.Sprintf("%s.run[%d]", path, i), "is empty")
			}
		}
	case domain.GateBenchmark:
		v.benchmark(path, g, trailing)
	case domain.GateAgentVerdict:
		if !trailing {
			v.errf(path, "an agent-verdict gate judges its parallel group's reviewers; put it on a parallel step")
		}
		if v.commandGates == 0 {
			v.errf(path, "deterministic gates run before LLM gates: add a command gate before it")
		}
		if !slices.Contains([]Require{RequireAll, RequireAny, RequireMajority}, g.Require) {
			v.errf(path+".require", "%q must be all, any or majority", g.Require)
		}
	case domain.GatePreview:
		if trailing {
			v.errf(path, "a preview gate checks the change request, not a parallel group: make it a step of its own")
		}
		if !v.opened {
			v.errf(path, "a preview gate checks the run's change request: put it after a %s action", ActionOpenChangeRequest)
		}
	case domain.GateTestsUnchanged:
		if trailing {
			v.errf(path, "a tests-unchanged gate checks the change, not a parallel group: make it a step of its own")
		}
	case domain.GateHuman:
		if g.Policy == domain.GateAdvisory {
			v.errf(path+".policy", "a human gate is always blocking")
		}
		if g.OnTimeout != OnTimeoutFail && g.OnTimeout != OnTimeoutExtend {
			v.errf(path+".onTimeout", "%q must be fail or extend", g.OnTimeout)
		}
	}

	if g.Policy == domain.GateAdvisory {
		if g.OnFail != nil {
			v.errf(path+".onFail", "an advisory gate does not stop the run, so it has no onFail")
		}
		return
	}
	if g.OnFail == nil {
		return
	}
	o := *g.OnFail
	if g.Type == domain.GateHuman && o.Action != OnFailFail {
		v.errf(path+".onFail", "a rejected human gate fails the run")
		return
	}
	v.onFail(path+".onFail", o)
}

// metricNameRE is a metric name a suite prints: no whitespace, which separates
// the fields of a METRIC line.
var metricNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/-]{0,63}$`)

// benchmark checks a benchmark gate's fields (M21, D272).
func (v *validator) benchmark(path string, g Gate, trailing bool) {
	if trailing {
		v.errf(path, "a benchmark gate measures the last commit, not a parallel group: make it a step of its own")
	}
	if !slices.Contains(slices.Collect(maps.Values(v.seen)), StepAgent) {
		v.errf(path, "a benchmark gate measures what an agent step pushed: put it after one")
	}
	if !suiteNameRE.MatchString(g.Suite) {
		v.errf(path+".suite", "%q is not a suite name; name the suite of the project's checks that prints the metric", g.Suite)
	}
	if g.Runs < MinBenchmarkRuns || g.Runs > MaxBenchmarkRuns {
		v.errf(path+".runs", "%d must be between %d and %d", g.Runs, MinBenchmarkRuns, MaxBenchmarkRuns)
	}
	if g.Metric != "" && !metricNameRE.MatchString(g.Metric) {
		v.errf(path+".metric", "%q is not a metric name (letters, digits and _ . : / -, up to 64)", g.Metric)
	}
	if !g.Better.Valid() {
		v.errf(path+".better", "%q must be lower or higher", g.Better)
	}
	if g.MinGain < 0 || float64(g.MinGain) > maxBenchmarkMinGain {
		v.errf(path+".minGain", "%v must be between 0 and %d percent", float64(g.MinGain), maxBenchmarkMinGain)
	}
}

// onFail checks a gate's or the merge queue's onFail: fail, escalate, or a
// bounded loop back to an earlier agent or parallel step.
func (v *validator) onFail(path string, o OnFail) {
	switch o.Action {
	case OnFailFail, OnFailEscalate:
		if o.Goto != "" || o.MaxLoops != 0 {
			v.errf(path, "goto and maxLoops apply to loops only")
		}
	case OnFailGoto:
		switch kind := v.seen[o.Goto]; {
		case o.Goto == "":
			v.errf(path+".goto", "is required")
		case kind == "":
			v.errf(path+".goto", "%q is not an earlier step", o.Goto)
		case kind != StepAgent && kind != StepParallel:
			v.errf(path+".goto", "%q is a %s step; loops go back to an agent or parallel step", o.Goto, kind)
		}
		if o.MaxLoops < 1 || o.MaxLoops > MaxLoopsLimit {
			v.errf(path+".maxLoops", "must be between 1 and %d", MaxLoopsLimit)
		}
	default:
		v.errf(path, "%q must be fail, escalate or {goto, maxLoops}", o.Action)
	}
}
