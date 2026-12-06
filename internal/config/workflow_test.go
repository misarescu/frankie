package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// The spec's example (docs/spec/03), with the harnesses available in M3.
const specExample = `
name: default-build
version: 1
steps:
  - parallel:
      - id: implement
        agent: { role: coder, harness: claude-code, model: anthropic/claude-opus-5-5 }
      - id: e2e-tests
        agent: { role: e2e-test-writer, model: anthropic/claude-sonnet-5-5 }
        inputs: [spec, acceptance_criteria]
  - id: checks
    gate:
      type: command
      run: ["mise run lint", "mise run test"]
      policy: blocking
      onFail: { goto: implement, maxLoops: 3 }
  - id: review
    parallel:
      - agent: { role: security-reviewer }
      - agent: { role: code-reviewer@3 }
    gate:
      type: agent-verdict
      require: all
      policy: blocking
      onFail: { goto: implement, maxLoops: 2 }
  - id: approve
    gate: { type: human, timeout: 24h }
  - id: open
    action: change-request.open
`

func TestParseWorkflowSpecExample(t *testing.T) {
	w, err := ParseWorkflow([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if w.Name != "default-build" || w.Version != 1 || len(w.Steps) != 5 {
		t.Fatalf("w = %+v", w)
	}
	t.Run("kinds", func(t *testing.T) {
		var kinds []StepKind
		for _, s := range w.Steps {
			kinds = append(kinds, s.Kind())
		}
		want := []StepKind{StepParallel, StepGate, StepParallel, StepGate, StepAction}
		if !slices.Equal(kinds, want) {
			t.Errorf("kinds = %v, want %v", kinds, want)
		}
	})
	t.Run("branches without an id are named after their role", func(t *testing.T) {
		b := w.Steps[2].Parallel
		if b[0].ID != "security-reviewer" || b[1].ID != "code-reviewer" {
			t.Errorf("branch ids = %q, %q", b[0].ID, b[1].ID)
		}
	})
	t.Run("goto into a parallel group", func(t *testing.T) {
		if o := *w.Steps[1].Gate.OnFail; o != (OnFail{Action: OnFailGoto, Goto: "implement", MaxLoops: 3}) {
			t.Errorf("onFail = %+v", o)
		}
	})
	t.Run("defaults", func(t *testing.T) {
		impl := w.Steps[0].Parallel[0]
		if impl.Agent.Harness != DefaultHarness || !slices.Equal(impl.Inputs, stepInputs) {
			t.Errorf("implement = %+v inputs %v", impl.Agent, impl.Inputs)
		}
		if e2e := w.Steps[0].Parallel[1]; !slices.Equal(e2e.Inputs, []string{"spec", "acceptance_criteria"}) {
			t.Errorf("e2e-tests inputs = %v (explicit inputs must be kept)", e2e.Inputs)
		}
		human := w.Steps[3].Gate
		if human.Policy != domain.GateBlocking || human.OnTimeout != OnTimeoutFail || human.Timeout != Duration(24*time.Hour) ||
			human.OnFail.Action != OnFailFail {
			t.Errorf("human gate = %+v", human)
		}
	})
}

func TestParseWorkflowDefaults(t *testing.T) {
	w, err := ParseWorkflow([]byte(`
name: minimal
version: 2
steps:
  - id: implement
    agent: { role: coder }
  - id: checks
    gate: { type: command }
  - id: approve
    gate: { type: human }
  - id: review
    parallel: [{agent: {role: code-reviewer}}]
    gate: { type: agent-verdict, policy: advisory }
`))
	if err != nil {
		t.Fatal(err)
	}
	checks, human, review := w.Steps[1].Gate, w.Steps[2].Gate, w.Steps[3].Gate
	if !slices.Equal(checks.Run, []string{"mise run lint", "mise run test"}) || checks.Policy != domain.GateBlocking ||
		checks.OnFail == nil || checks.OnFail.Action != OnFailFail {
		t.Errorf("command gate = %+v", checks)
	}
	if human.Timeout != DefaultHumanTimeout || human.OnTimeout != OnTimeoutFail {
		t.Errorf("human gate = %+v", human)
	}
	if review.Require != RequireAll || review.OnFail != nil {
		t.Errorf("advisory agent-verdict gate = %+v (no onFail default for advisory gates)", review)
	}
}

// Invariant 4: the parsed definition is what gets snapshotted, so it must
// survive a JSON round trip unchanged.
func TestWorkflowSnapshotRoundTrip(t *testing.T) {
	w, err := ParseWorkflow([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var back Workflow
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w, back) {
		t.Fatalf("round trip changed the definition:\n%s", b)
	}
	if err := back.Validate(); err != nil {
		t.Fatal(err)
	}
}

// M20, D242: a command gate selects suites instead of listing commands; the
// default commands are not filled in for it, and it survives a snapshot.
func TestParseWorkflowSuiteGatesM20(t *testing.T) {
	w, err := ParseWorkflow([]byte(`
name: w
version: 1
steps:
  - id: by-phase
    gate: {type: command, suites: {phase: run}}
  - id: by-tag
    gate: {type: command, suites: {tags: [test]}, expect: fail}
  - id: by-name
    gate: {type: command, suites: {names: [a, b]}}
  - id: plain
    gate: {type: command}
`))
	if err != nil {
		t.Fatal(err)
	}
	phase, tag, name, plain := w.Steps[0].Gate, w.Steps[1].Gate, w.Steps[2].Gate, w.Steps[3].Gate
	if phase.Suites == nil || phase.Suites.Phase != PhaseRun || len(phase.Run) != 0 {
		t.Errorf("by-phase = %+v: no default commands for a suites gate", phase)
	}
	if tag.Suites == nil || !slices.Equal(tag.Suites.Tags, []string{"test"}) || tag.Expect != ExpectFail {
		t.Errorf("by-tag = %+v", tag)
	}
	if name.Suites == nil || !slices.Equal(name.Suites.Names, []string{"a", "b"}) {
		t.Errorf("by-name = %+v", name)
	}
	if plain.Suites != nil || !slices.Equal(plain.Run, []string{"mise run lint", "mise run test"}) {
		t.Errorf("plain = %+v: a gate with neither keeps its default commands", plain)
	}
	b, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var back Workflow
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(w, back) {
		t.Fatalf("round trip changed the definition (%v):\n%s", err, b)
	}
	if strings.Contains(string(b), `"suites":null`) || strings.Count(string(b), `"suites"`) != 3 {
		t.Errorf("a gate without suites must not write the field: %s", b)
	}
}

// FR-WF-5: invalid definitions are rejected at save time.
func TestParseWorkflowRejects(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	const impl = "  - id: implement\n    agent: {role: coder}\n"
	const checks = "  - id: checks\n    gate: {type: command}\n"
	tests := []struct {
		name, yaml, want string
	}{
		{"unknown field", head + impl + "    retries: 3\n", "unknown field"},
		{"bad name", "name: Default_Build\nversion: 1\nsteps:\n" + impl, "name:"},
		{"no version", "name: w\nsteps:\n" + impl, "version: must be at least 1"},
		{"no steps", head, "at least one step"},
		{"two kinds", head + "  - id: x\n    agent: {role: coder}\n    action: change-request.open\n", "exactly one of"},
		{"agent with gate", head + "  - id: x\n    agent: {role: coder}\n    gate: {type: command}\n", "exactly one of"},
		{"missing id", head + "  - agent: {role: coder}\n", "steps[0].id: is required"},
		{"bad id", head + "  - id: Implement\n    agent: {role: coder}\n", "must be lowercase"},
		{"duplicate id", head + impl + impl, `duplicate step id "implement"`},
		{"branch duplicates earlier step", head + impl + "  - parallel: [{agent: {role: implement}}]\n", `duplicate step id "implement"`},
		{"duplicate branches", head + "  - parallel: [{agent: {role: coder}}, {agent: {role: coder}}]\n", `duplicate step id "coder"`},
		{"gated group without id", head + impl + checks + "  - parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: agent-verdict}\n", "steps[2].id: is required"},
		{"empty parallel", head + "  - id: p\n    parallel: []\n", "at least one branch"},
		{"non-agent branch", head + "  - parallel: [{id: g, gate: {type: command}}]\n", "branches must be agent steps"},
		{"bad role", head + "  - id: x\n    agent: {role: coder@latest}\n", "role name"},
		{"unknown harness", head + "  - id: x\n    agent: {role: coder, harness: aider}\n", `unknown harness "aider"`},
		{"opencode with a provider it reaches", head + "  - id: x\n    agent: {role: coder, harness: opencode, model: acme/x}\n", `unknown provider "acme"`},
		{"codex with a provider it cannot reach", head + "  - id: x\n    agent: {role: coder, harness: codex, model: anthropic/claude-opus-5-5}\n", `harness codex cannot use provider "anthropic"`},
		{"antigravity with a provider it cannot reach", head + "  - id: x\n    agent: {role: coder, harness: antigravity, model: anthropic/claude-sonnet-5-5}\n", `harness antigravity cannot use provider "anthropic"`},
		{"model without provider", head + "  - id: x\n    agent: {role: coder, model: opus}\n", "model ref"},
		{"provider the harness cannot reach", head + "  - id: x\n    agent: {role: coder, harness: claude-code, model: openai/gpt-x}\n", `harness claude-code cannot use provider "openai"`},
		{"provider with a slashed model id the harness cannot reach", head + "  - id: x\n    agent: {role: coder, harness: claude-code, model: openrouter/openai/gpt-x}\n", `harness claude-code cannot use provider "openrouter"`},
		{"unknown provider", head + "  - id: x\n    agent: {role: coder, model: acme/fast}\n", `unknown provider "acme"`},
		{"model ref with an empty segment", head + "  - id: x\n    agent: {role: coder, model: openrouter//gpt-x}\n", "model ref"},
		{"unknown input", head + "  - id: x\n    agent: {role: coder}\n    inputs: [secrets]\n", `unknown input "secrets"`},
		{"inputs on a gate", head + "  - id: g\n    inputs: [spec]\n    gate: {type: command}\n", "apply to agent steps only"},
		{"bad timeout", head + "  - id: x\n    agent: {role: coder}\n    timeout: 90\n", "duration"},
		{"unknown action", head + "  - id: x\n    action: deploy.prod\n", `unknown action "deploy.prod"`},
		{"action not yet available", head + "  - id: x\n    action: release.create\n", `"release.create" is not available yet`},
		{"enqueue without a change request", head + impl + "  - id: q\n    action: merge-queue.enqueue\n", "needs an earlier change-request.open step"},
		{"when on an action", head + impl + "  - id: o\n    action: change-request.open\n    when: {step: implement, field: testable, equals: true}\n", "applies to agent steps and gates only"},
		{"when on a later step", head + "  - id: g\n    gate: {type: command}\n    when: {step: implement, field: testable, equals: true}\n" + impl, `"implement" is not an earlier agent step`},
		{"when without a field", head + impl + "  - id: g\n    gate: {type: command}\n    when: {step: implement, equals: true}\n", "needs a step and a field"},
		{"when with a list", head + impl + "  - id: g\n    gate: {type: command}\n    when: {step: implement, field: testable, equals: [1]}\n", "must be true, false or a string"},
		{"expect on a human gate", head + "  - id: g\n    gate: {type: human, expect: fail}\n", "expect: applies to command gates only"},
		{"repos on a human gate", head + "  - id: g\n    gate: {type: human, repos: primary}\n", "repos: applies to command gates only"},
		{"unknown repos", head + "  - id: g\n    gate: {type: command, repos: all}\n", `"all" must be changed or primary`},
		{"unknown expectation", head + "  - id: g\n    gate: {type: command, expect: maybe}\n", `"maybe" must be pass or fail`},
		{"M20 suites and run", head + "  - id: g\n    gate: {type: command, run: [make], suites: {phase: run}}\n", "suites: is exclusive with run"},
		{"M20 suites on a human gate", head + "  - id: g\n    gate: {type: human, suites: {phase: run}}\n", "suites: applies to command gates only"},
		{"M20 empty selector", head + "  - id: g\n    gate: {type: command, suites: {}}\n", "suites: needs exactly one of phase, tags or names"},
		{"M20 two selectors", head + "  - id: g\n    gate: {type: command, suites: {phase: run, tags: [test]}}\n", "needs exactly one of phase, tags or names"},
		{"M20 unknown phase", head + "  - id: g\n    gate: {type: command, suites: {phase: merge}}\n", `phase "merge" must be run or queue`},
		{"M20 unknown selector key", head + "  - id: g\n    gate: {type: command, suites: {kind: test}}\n", "unknown field"},
		{"preserve without a step", head + "  - id: g\n    gate: {type: preserve}\n", `"" is not an earlier agent step`},
		{"preserve a later step", head + "  - id: g\n    gate: {type: preserve, step: implement}\n" + impl, `"implement" is not an earlier agent step`},
		{"step on a command gate", head + impl + "  - id: g\n    gate: {type: command, step: implement}\n", "step: applies to preserve gates only"},
		{"preview before the change request", head + impl + "  - id: p\n    gate: {type: preview}\n  - id: o\n    action: change-request.open\n", "put it after a change-request.open action"},
		{"preview on a group", head + impl + checks + "  - id: o\n    action: change-request.open\n  - id: r\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: preview}\n", "make it a step of its own"},
		{"run on a preview gate", head + impl + "  - id: o\n    action: change-request.open\n  - id: p\n    gate: {type: preview, run: [make]}\n", "run: applies to command gates only"},
		{"sendBack on a command gate", head + impl + "  - id: g\n    gate: {type: command, sendBack: {goto: implement, maxLoops: 1}}\n", "sendBack: applies to human gates only"},
		{"sendBack that fails", head + impl + "  - id: g\n    gate: {type: human, sendBack: fail}\n", "sendBack: must be {goto, maxLoops}"},
		{"sendBack without a bound", head + impl + "  - id: g\n    gate: {type: human, sendBack: {goto: implement}}\n", "sendBack.maxLoops"},
		{"enqueue escalates", head + impl + "  - id: o\n    action: change-request.open\n  - id: q\n    action: merge-queue.enqueue\n    onFail: escalate\n", "onFail here is fail or {goto, maxLoops}"},
		{"enqueue loops forward", head + "  - id: o\n    action: change-request.open\n  - id: q\n    action: merge-queue.enqueue\n    onFail: {goto: later, maxLoops: 1}\n", `"later" is not an earlier step`},
		{"enqueue loops without a bound", head + impl + "  - id: o\n    action: change-request.open\n  - id: q\n    action: merge-queue.enqueue\n    onFail: {goto: implement}\n", "steps[2].onFail.maxLoops"},
		{"prove escalates", head + impl + "  - id: p\n    action: verify.prove\n    onFail: escalate\n", "onFail here is fail or {goto, maxLoops}"},
		{"prove loops forward", head + "  - id: p\n    action: verify.prove\n    onFail: {goto: later, maxLoops: 1}\n", `"later" is not an earlier step`},
		{"onFail on an agent step", head + "  - id: x\n    agent: {role: coder}\n    onFail: fail\n", "applies to merge-queue.enqueue and verify.prove only"},
		{"step after enqueue", head + impl + "  - id: o\n    action: change-request.open\n  - id: q\n    action: merge-queue.enqueue\n" + checks, "must be the last step"},
		{"unknown gate type", head + "  - id: g\n    gate: {type: vibes}\n", `unknown gate type "vibes"`},
		{"provider checks are the queue's", head + "  - id: g\n    gate: {type: provider-checks}\n", `unknown gate type "provider-checks"`},
		{"unknown policy", head + "  - id: g\n    gate: {type: command, policy: maybe}\n", `unknown policy "maybe"`},
		{"run on a human gate", head + "  - id: g\n    gate: {type: human, run: [make]}\n", "run: applies to command gates only"},
		{"empty command", head + "  - id: g\n    gate: {type: command, run: [\"mise run lint\", \" \"]}\n", "run[1]: is empty"},
		{"require on a command gate", head + "  - id: g\n    gate: {type: command, require: any}\n", "require: applies to agent-verdict"},
		{"bad require", head + checks + "  - id: r\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: agent-verdict, require: most}\n", "must be all, any or majority"},
		{"standalone agent-verdict", head + checks + "  - id: r\n    gate: {type: agent-verdict}\n", "put it on a parallel step"},
		{"LLM gate before deterministic gate", head + impl + "  - id: r\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: agent-verdict}\n" + checks, "add a command gate before it"},
		{"onTimeout on a command gate", head + "  - id: g\n    gate: {type: command, onTimeout: fail}\n", "onTimeout: applies to human gates only"},
		{"escalating human timeout", head + "  - id: g\n    gate: {type: human, onTimeout: escalate}\n", "must be fail or extend"},
		{"advisory human gate", head + "  - id: g\n    gate: {type: human, policy: advisory}\n", "always blocking"},
		{"human gate loops", head + impl + "  - id: g\n    gate: {type: human, onFail: {goto: implement, maxLoops: 1}}\n", "a rejected human gate fails the run"},
		{"advisory gate with onFail", head + "  - id: g\n    gate: {type: command, policy: advisory, onFail: fail}\n", "advisory gate does not stop the run"},
		{"unknown onFail", head + "  - id: g\n    gate: {type: command, onFail: retry}\n", "must be fail, escalate or {goto, maxLoops}"},
		{"onFail object with unknown field", head + impl + "  - id: g\n    gate: {type: command, onFail: {goto: implement, max: 2}}\n", "unknown field"},
		{"goto without bound", head + impl + "  - id: g\n    gate: {type: command, onFail: {goto: implement}}\n", "maxLoops: must be between 1 and 10"},
		{"goto with huge bound", head + impl + "  - id: g\n    gate: {type: command, onFail: {goto: implement, maxLoops: 50}}\n", "maxLoops: must be between 1 and 10"},
		{"goto unknown step", head + impl + "  - id: g\n    gate: {type: command, onFail: {goto: nowhere, maxLoops: 1}}\n", `"nowhere" is not an earlier step`},
		{"goto later step", head + "  - id: g\n    gate: {type: command, onFail: {goto: implement, maxLoops: 1}}\n" + impl, `"implement" is not an earlier step`},
		{"goto itself", head + "  - id: g\n    gate: {type: command, onFail: {goto: g, maxLoops: 1}}\n", `"g" is not an earlier step`},
		{"goto own group", head + checks + "  - id: r\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: agent-verdict, onFail: {goto: code-reviewer, maxLoops: 1}}\n", `"code-reviewer" is not an earlier step`},
		{"goto a gate", head + impl + checks + "  - id: g\n    gate: {type: command, onFail: {goto: checks, maxLoops: 1}}\n", "loops go back to an agent or parallel step"},
		{"fail with goto fields", head + impl + "  - id: g\n    gate: {type: command, onFail: {action: fail, goto: implement}}\n", "goto and maxLoops apply to loops only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseWorkflow([]byte(tt.yaml))
			if err == nil {
				t.Fatalf("accepted:\n%s", tt.yaml)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v\nwant it to contain %q", err, tt.want)
			}
		})
	}
}

func TestParseWorkflowReportsEveryError(t *testing.T) {
	_, err := ParseWorkflow([]byte("name: w\nversion: 0\nsteps:\n  - id: a\n    action: nope\n  - id: b\n    agent: {role: coder, harness: aider}\n"))
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"version:", "steps[0].action", "steps[1].agent.harness"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v\nmissing %q", err, want)
		}
	}
}

// M6 (D89): the merge queue's step loops back to the coder like a gate, and
// fails the run by default.
func TestParseWorkflowEnqueueOnFail(t *testing.T) {
	const def = "name: w\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: o\n    action: change-request.open\n  - id: q\n    action: merge-queue.enqueue\n"
	w, err := ParseWorkflow([]byte(def))
	if err != nil {
		t.Fatal(err)
	}
	if o := w.Steps[2].OnFail; o == nil || o.Action != OnFailFail {
		t.Errorf("default onFail = %+v, want fail", o)
	}
	w, err = ParseWorkflow([]byte(def + "    onFail: {goto: implement, maxLoops: 2}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if o := w.Steps[2].OnFail; o.Action != OnFailGoto || o.Goto != "implement" || o.MaxLoops != 2 {
		t.Errorf("onFail = %+v", o)
	}
}

// M6 (D95): a command gate that must fail, a gate that keeps a step's
// changes, and a human gate that can send the change back.
func TestParseWorkflowBugGates(t *testing.T) {
	w, err := ParseWorkflow([]byte(`
name: w
version: 1
steps:
  - id: reproduce
    agent: {role: coder}
  - id: shows-bug
    gate: {type: command, run: ["mise run test"], expect: fail, onFail: {goto: reproduce, maxLoops: 2}}
  - id: fix
    agent: {role: coder}
  - id: keeps-test
    gate: {type: preserve, step: reproduce, onFail: {goto: fix, maxLoops: 2}}
  - id: decide
    gate: {type: human, sendBack: {goto: reproduce, maxLoops: 1}}
  - id: checks
    gate: {type: command}
`))
	if err != nil {
		t.Fatal(err)
	}
	if g := w.Steps[1].Gate; g.Expect != ExpectFail {
		t.Errorf("shows-bug = %+v", g)
	}
	if g := w.Steps[5].Gate; g.Expect != ExpectPass {
		t.Errorf("checks expect = %q, want the default pass", g.Expect)
	}
	if g := w.Steps[3].Gate; g.Step != "reproduce" || g.OnFail.Goto != "fix" {
		t.Errorf("keeps-test = %+v", g)
	}
	if g := w.Steps[4].Gate; g.SendBack == nil || g.SendBack.Goto != "reproduce" || g.SendBack.MaxLoops != 1 {
		t.Errorf("decide = %+v", g)
	}
}

// M7 (D126): a preview gate checks the change request the run opened, before
// it is enqueued, and loops back like any gate.
func TestParseWorkflowPreviewGate(t *testing.T) {
	w, err := ParseWorkflow([]byte(`
name: w
version: 1
steps:
  - id: implement
    agent: {role: coder}
  - id: open
    action: change-request.open
  - id: preview
    gate: {type: preview, onFail: {goto: implement, maxLoops: 2}}
  - id: merge
    action: merge-queue.enqueue
`))
	if err != nil {
		t.Fatal(err)
	}
	if g := w.Steps[2].Gate; g.Type != domain.GatePreview || g.Policy != domain.GateBlocking || g.OnFail.Goto != "implement" {
		t.Errorf("preview gate = %+v", g)
	}
	if !w.HasGate(domain.GatePreview) || w.HasGate(domain.GateHuman) {
		t.Errorf("HasGate(preview) = %v, HasGate(human) = %v", w.HasGate(domain.GatePreview), w.HasGate(domain.GateHuman))
	}
}

// M14 (D169): config-change.adopt takes the branch the control plane wrote, so
// it can only start a definition.
func TestParseWorkflowAdoptBranch(t *testing.T) {
	const checks = "  - id: checks\n    gate: {type: command}\n"
	if _, err := ParseWorkflow([]byte("name: w\nversion: 1\nsteps:\n  - id: adopt\n    action: config-change.adopt\n" + checks)); err != nil {
		t.Fatalf("adopt first: %v", err)
	}
	_, err := ParseWorkflow([]byte("name: w\nversion: 1\nsteps:\n" + checks + "  - id: adopt\n    action: config-change.adopt\n"))
	if err == nil || !strings.Contains(err.Error(), "config-change.adopt must be the first step") {
		t.Fatalf("adopt after another step: err = %v", err)
	}
}

// M21 (D269): a selectable workflow carries the description triage reads.
func TestWorkflowSelectable(t *testing.T) {
	const body = "version: 1\nsteps:\n  - id: implement\n    agent: { role: coder }\n"
	tests := []struct {
		name, head, want string
	}{
		{"selectable with a description", "name: w\nselectable: true\ndescription: Does a thing.\n", ""},
		{"a description alone", "name: w\ndescription: Does a thing.\n", ""},
		{"neither", "name: w\n", ""},
		{"selectable without a description", "name: w\nselectable: true\n", "needs a description"},
		{"selectable with a blank description", "name: w\nselectable: true\ndescription: \"   \"\n", "needs a description"},
		{"description at the limit", "name: w\nselectable: true\ndescription: " + strings.Repeat("a", MaxDescriptionLength) + "\n", ""},
		{"description over the limit", "name: w\nselectable: true\ndescription: " + strings.Repeat("a", MaxDescriptionLength+1) + "\n", "at most 300"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := ParseWorkflow([]byte(tt.head + body))
			switch {
			case tt.want == "" && err != nil:
				t.Fatal(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want %q", err, tt.want)
			case tt.want == "" && strings.Contains(tt.head, "selectable: true") && !w.Selectable:
				t.Errorf("Selectable = false")
			}
		})
	}
}

// M21 (D269): the new fields are left out of JSON when unset, so snapshots
// recorded in workflow histories before them still match.
func TestWorkflowJSONOmitsUnsetSelectable(t *testing.T) {
	b, err := json.Marshal(Workflow{Name: "w", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "selectable") || strings.Contains(string(b), "description") {
		t.Errorf("json = %s", b)
	}
}

// M21 (D271): issue.comment posts what an earlier agent step returned, and a
// tests-unchanged gate is a step of its own.
func TestParseWorkflowInvestigateAndRefactorSteps(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	const impl = "  - id: implement\n    agent: {role: coder}\n"
	tests := []struct {
		name, yaml, want string
	}{
		{"comment after an agent step", head + impl + "  - id: report\n    action: issue.comment\n", ""},
		{"comment with no agent step before it", head + "  - id: report\n    action: issue.comment\n", "add an agent step before it"},
		{"comment before the agent step", head + "  - id: report\n    action: issue.comment\n" + impl, "add an agent step before it"},
		{"tests-unchanged after the checks", head + impl + "  - id: checks\n    gate: {type: command}\n  - id: keeps-tests\n    gate: {type: tests-unchanged, onFail: {goto: implement, maxLoops: 2}}\n", ""},
		{"tests-unchanged on a parallel group", head + impl + "  - id: checks\n    gate: {type: command}\n  - id: p\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: tests-unchanged}\n", "make it a step of its own"},
		{"tests-unchanged with commands", head + impl + "  - id: g\n    gate: {type: tests-unchanged, run: [make]}\n", "run: applies to command gates only"},
		{"tests-unchanged loops to an unknown step", head + impl + "  - id: g\n    gate: {type: tests-unchanged, onFail: {goto: nowhere, maxLoops: 2}}\n", "nowhere"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseWorkflow([]byte(tt.yaml))
			switch {
			case tt.want == "" && err != nil:
				t.Fatal(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// M21 (D272): a benchmark gate keeps a change only when a suite's metric
// improves past noise; its fields are checked at save time.
func TestParseWorkflowBenchmarkGateM21(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	const impl = "  - id: implement\n    agent: {role: coder}\n"
	t.Run("defaults and percent forms", func(t *testing.T) {
		for _, minGain := range []string{"2%", "2", `"2%"`, "2.0"} {
			w, err := ParseWorkflow([]byte(head + impl + "  - id: bench\n    gate: {type: benchmark, suite: bench, minGain: " + minGain + ", onFail: {goto: implement, maxLoops: 2}}\n"))
			if err != nil {
				t.Fatalf("minGain %s: %v", minGain, err)
			}
			g := w.Steps[1].Gate
			if g.Runs != DefaultBenchmarkRuns || g.Better != domain.BetterLower || g.MinGain != 2 || g.Suite != "bench" || g.Policy != domain.GateBlocking {
				t.Errorf("minGain %s: gate = %+v", minGain, g)
			}
			if !w.HasGate(domain.GateBenchmark) {
				t.Error("HasGate(benchmark) is false")
			}
			raw, err := json.Marshal(w)
			if err != nil {
				t.Fatal(err)
			}
			var back Workflow
			if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(w, back) {
				t.Errorf("snapshot round trip: %v\n%+v\n%+v", err, w, back)
			}
		}
	})
	t.Run("all fields", func(t *testing.T) {
		w, err := ParseWorkflow([]byte(head + impl + "  - id: bench\n    gate: {type: benchmark, suite: bench, runs: 10, metric: p95.latency, better: higher, minGain: 0.5%, timeout: 1h}\n"))
		if err != nil {
			t.Fatal(err)
		}
		g := w.Steps[1].Gate
		if g.Runs != 10 || g.Metric != "p95.latency" || g.Better != domain.BetterHigher || g.MinGain != 0.5 || time.Duration(g.Timeout) != time.Hour {
			t.Errorf("gate = %+v", g)
		}
	})
	rejects := []struct{ name, yaml, want string }{
		{"no suite", head + impl + "  - id: b\n    gate: {type: benchmark}\n", "suite:"},
		{"too few runs", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, runs: 3}\n", "runs: 3 must be between 4 and 20"},
		{"too many runs", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, runs: 21}\n", "runs: 21 must be between 4 and 20"},
		{"bad direction", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, better: faster}\n", `better: "faster" must be lower or higher`},
		{"negative gain", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, minGain: -1}\n", "minGain:"},
		{"gain not a number", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, minGain: lots}\n", "percent"},
		{"bad metric", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, metric: two words}\n", "metric:"},
		{"before any agent step", head + "  - id: b\n    gate: {type: benchmark, suite: bench}\n", "put it after one"},
		{"in a parallel group", head + impl + "  - id: p\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: benchmark, suite: bench}\n", "step of its own"},
		{"commands of its own", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, run: [x]}\n", "run: applies to command gates only"},
		{"expect", head + impl + "  - id: b\n    gate: {type: benchmark, suite: bench, expect: fail}\n", "expect: applies to command gates only"},
		{"suite on a command gate", head + impl + "  - id: g\n    gate: {type: command, suite: bench}\n", "suite: applies to benchmark gates only"},
		{"runs on a human gate", head + impl + "  - id: g\n    gate: {type: human, runs: 6}\n", "runs: applies to benchmark gates only"},
	}
	for _, tt := range rejects {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseWorkflow([]byte(tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}
