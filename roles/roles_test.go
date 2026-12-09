package roles

import (
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

func TestEveryBuiltInIsValid(t *testing.T) {
	names := Names()
	for _, want := range []string{"coder", "code-reviewer", "refiner", "bug-investigator", "bug-reproducer", "bug-reviewer"} {
		if !slices.Contains(names, want) {
			t.Errorf("Names() = %v, missing %q", names, want)
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if _, err := Get(name); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCodeReviewerReturnsAVerdict(t *testing.T) {
	r, err := Get("code-reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractReviewVerdict {
		t.Errorf("contract = %q", r.OutputContract)
	}
	if slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("a reviewer must not change the workspace: tools = %v", r.AllowedTools)
	}
	schema, _ := ContractSchema(config.ContractReviewVerdict)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) || !strings.Contains(r.SystemPrompt, "final message must be only") {
		t.Errorf("the platform's contract instructions are not appended:\n%s", r.SystemPrompt)
	}
}

func TestCoderHasNoContract(t *testing.T) {
	r, err := Get("coder")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != "" || strings.Contains(r.SystemPrompt, "JSON Schema") {
		t.Errorf("coder = %+v", r)
	}
}

// The JSON Schema shown to reviewers and the Go parser the gate uses must agree.
func TestReviewVerdictSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractReviewVerdict)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Verdict  struct{ Enum []string } `json:"verdict"`
			Findings struct {
				MaxItems int `json:"maxItems"`
				Items    struct {
					Required   []string `json:"required"`
					Properties struct {
						Severity struct{ Enum []string } `json:"severity"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"findings"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Properties.Verdict.Enum, []string{string(domain.GatePass), string(domain.GateFail)}) {
		t.Errorf("verdict enum = %v", s.Properties.Verdict.Enum)
	}
	var sev []string
	for _, v := range domain.Severities {
		sev = append(sev, string(v))
	}
	if !slices.Equal(s.Properties.Findings.Items.Properties.Severity.Enum, sev) {
		t.Errorf("severity enum = %v, Go has %v", s.Properties.Findings.Items.Properties.Severity.Enum, sev)
	}
	if !slices.Equal(s.Required, []string{"verdict", "findings"}) || !slices.Equal(s.Properties.Findings.Items.Required, []string{"severity", "message"}) {
		t.Errorf("required = %v / %v", s.Required, s.Properties.Findings.Items.Required)
	}
	tooMany := `{"verdict":"fail","findings":[` + strings.Repeat(`{"severity":"info","message":"x"},`, s.Properties.Findings.MaxItems) + `{"severity":"info","message":"x"}]}`
	if _, err := domain.ParseReviewVerdict([]byte(tooMany)); err == nil {
		t.Errorf("the parser accepts more than the schema's maxItems (%d)", s.Properties.Findings.MaxItems)
	}
}

func TestParseRepoRoleGetsContractInstructions(t *testing.T) {
	r, err := Parse([]byte("name: go-reviewer\nversion: 2\nsystem_prompt_file: go.md\noutput_contract: {schema: review-verdict}\n"),
		func(string) ([]byte, error) { return []byte("Review Go code.\n"), nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.SystemPrompt, "Review Go code.\n\nYour final message") {
		t.Errorf("prompt = %q", r.SystemPrompt[:min(80, len(r.SystemPrompt))])
	}
}

func TestGetUnknown(t *testing.T) {
	if _, err := Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// D65: the refiner is read-only, returns a refined spec, and is told the format.
func TestRefinerReturnsARefinedSpec(t *testing.T) {
	r, err := Get("refiner")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractRefinedSpec {
		t.Errorf("contract = %q", r.OutputContract)
	}
	if slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("the refiner must not change the workspace: tools = %v", r.AllowedTools)
	}
	schema, _ := ContractSchema(config.ContractRefinedSpec)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) {
		t.Error("the platform's contract instructions are not appended")
	}
}

// The JSON Schema shown to the refiner and the Go parser must agree.
func TestRefinedSpecSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractRefinedSpec)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
			MaxItems  int `json:"maxItems"`
			Items     struct {
				MaxLength int `json:"maxLength"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Required, []string{"spec", "acceptance_criteria"}) {
		t.Errorf("required = %v", s.Required)
	}
	keys := slices.Sorted(maps.Keys(s.Properties))
	if !slices.Equal(keys, []string{"acceptance_criteria", "file_hints", "flag", "spec", "summary"}) {
		t.Errorf("properties = %v, the parser knows acceptance_criteria, file_hints, flag, spec, summary", keys)
	}
	p := s.Properties
	at := func(field string, n int, extra string) []byte {
		switch field {
		case "spec":
			return []byte(`{"spec":"` + strings.Repeat("x", n) + `","acceptance_criteria":["c"]` + extra + `}`)
		case "criteria":
			return []byte(`{"spec":"x","acceptance_criteria":[` + strings.TrimSuffix(strings.Repeat(`"c",`, n), ",") + `]}`)
		case "criterion":
			return []byte(`{"spec":"x","acceptance_criteria":["` + strings.Repeat("c", n) + `"]}`)
		case "hints":
			return []byte(`{"spec":"x","acceptance_criteria":["c"],"file_hints":[` + strings.TrimSuffix(strings.Repeat(`"a/b",`, n), ",") + `]}`)
		}
		return []byte(`{"spec":"x","acceptance_criteria":["c"],"summary":"` + strings.Repeat("x", n) + `"}`)
	}
	for _, tt := range []struct {
		field string
		limit int
	}{
		{"spec", p["spec"].MaxLength}, {"criteria", p["acceptance_criteria"].MaxItems},
		{"criterion", p["acceptance_criteria"].Items.MaxLength}, {"hints", p["file_hints"].MaxItems},
		{"summary", p["summary"].MaxLength},
	} {
		if _, err := domain.ParseRefinedSpec(at(tt.field, tt.limit, "")); err != nil {
			t.Errorf("%s at the schema's limit %d: %v", tt.field, tt.limit, err)
		}
		if _, err := domain.ParseRefinedSpec(at(tt.field, tt.limit+1, "")); err == nil {
			t.Errorf("%s over the schema's limit %d is accepted", tt.field, tt.limit)
		}
	}
}

// D178: the planner is read-only, returns an issue breakdown, and is told the format.
func TestPlannerReturnsAnIssueBreakdown(t *testing.T) {
	r, err := Get("planner")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractIssueBreakdown {
		t.Errorf("contract = %q", r.OutputContract)
	}
	if slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("the planner must not change the workspace: tools = %v", r.AllowedTools)
	}
	schema, _ := ContractSchema(config.ContractIssueBreakdown)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) {
		t.Error("the platform's contract instructions are not appended")
	}
	for _, want := range []string{"`blocked_by`", "`flags: {enabled: true}`", "Never emit an epic", "sent back"} {
		if !strings.Contains(r.SystemPrompt, want) {
			t.Errorf("planner prompt lacks %q", want)
		}
	}
}

// The JSON Schema shown to the planner and the Go parser must agree.
func TestIssueBreakdownSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractIssueBreakdown)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Summary struct {
				MaxLength int `json:"maxLength"`
			} `json:"summary"`
			// Edges are the split of a story's (D198).
			Edges struct {
				MaxItems int `json:"maxItems"`
				Items    struct {
					Required   []string `json:"required"`
					Properties map[string]struct {
						Enum []string `json:"enum"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"edges"`
			Items struct {
				MaxItems int `json:"maxItems"`
				Items    struct {
					Required   []string `json:"required"`
					Properties map[string]struct {
						MaxLength int      `json:"maxLength"`
						MaxItems  int      `json:"maxItems"`
						Pattern   string   `json:"pattern"`
						Enum      []string `json:"enum"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	item := s.Properties.Items.Items
	if !slices.Equal(s.Required, []string{"items"}) || !slices.Equal(item.Required, []string{"id", "type", "title", "body"}) {
		t.Errorf("required = %v and %v", s.Required, item.Required)
	}
	if keys := slices.Sorted(maps.Keys(item.Properties)); !slices.Equal(keys, []string{"blocked_by", "body", "contract", "flag", "id", "parent", "repository", "title", "type"}) {
		t.Errorf("item properties = %v, the parser knows blocked_by, body, contract, flag, id, parent, repository, title, type", keys)
	}
	edge := s.Properties.Edges
	if edge.MaxItems != domain.MaxSplitEdges || !slices.Equal(edge.Items.Required, []string{"from", "to", "mode"}) ||
		!slices.Equal(edge.Items.Properties["mode"].Enum, []string{"together", "released"}) {
		t.Errorf("edges = %+v, the parser takes at most %d, each from, to and a mode of together or released", edge, domain.MaxSplitEdges)
	}
	if s.Properties.Items.MaxItems != domain.MaxPlanItems || item.Properties["title"].MaxLength != domain.MaxPlanItemTitle ||
		item.Properties["body"].MaxLength != domain.MaxPlanItemBody || s.Properties.Summary.MaxLength != domain.MaxPlanSummary {
		t.Errorf("the schema's limits are not the parser's: %+v", s.Properties)
	}
	if !slices.Equal(item.Properties["type"].Enum, []string{"story", "task", "bug"}) {
		t.Errorf("types = %v", item.Properties["type"].Enum)
	}
	// The id and flag patterns accept what the parser accepts.
	idRE, flagRE := regexp.MustCompile(item.Properties["id"].Pattern), regexp.MustCompile(item.Properties["flag"].Pattern)
	for _, id := range []string{"t1", "s-1", "a_b", "A", "1a", "-a", strings.Repeat("a", 25)} {
		_, err := domain.ParseIssueBreakdown([]byte(`{"items":[{"id":"` + id + `","type":"task","title":"T","body":""}]}`))
		if got := idRE.MatchString(id); got != (err == nil) {
			t.Errorf("id %q: the schema says %v, the parser says %v", id, got, err)
		}
	}
	for _, key := range []string{"new-ui", "a", "New UI", "1a", strings.Repeat("a", 64)} {
		if got, want := flagRE.MatchString(key), domain.ValidFlagKey(key); got != want {
			t.Errorf("flag %q: the schema says %v, the parser %v", key, got, want)
		}
	}
}

// M6 (D96): the investigator only reads and returns findings; the reproducer
// writes code; the bug reviewer returns a verdict.
func TestBugRoles(t *testing.T) {
	inv, err := Get("bug-investigator")
	if err != nil {
		t.Fatal(err)
	}
	if inv.OutputContract != config.ContractBugFindings || slices.ContainsFunc(inv.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("investigator = %+v", inv)
	}
	schema, _ := ContractSchema(config.ContractBugFindings)
	if !strings.HasSuffix(inv.SystemPrompt, string(schema)) {
		t.Error("the findings schema is not appended to the investigator's prompt")
	}
	rep, _ := Get("bug-reproducer")
	if rep.OutputContract != "" || len(rep.AllowedTools) != 0 || !strings.Contains(rep.SystemPrompt, "Do not change the code under test") {
		t.Errorf("reproducer = %+v", rep)
	}
	rev, _ := Get("bug-reviewer")
	if rev.OutputContract != config.ContractReviewVerdict || !strings.Contains(rev.SystemPrompt, "root cause") {
		t.Errorf("reviewer = %+v", rev)
	}
}

// The findings schema shown to investigators and the parser must agree.
func TestBugFindingsSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractBugFindings)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Confidence struct{ Enum []string } `json:"confidence"`
			Evidence   struct {
				MaxItems int `json:"maxItems"`
			} `json:"evidence"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Required, []string{"root_cause", "evidence", "reproduce", "testable", "confidence"}) {
		t.Errorf("required = %v", s.Required)
	}
	want := []string{string(domain.ConfidenceHigh), string(domain.ConfidenceMedium), string(domain.ConfidenceLow)}
	if !slices.Equal(s.Properties.Confidence.Enum, want) {
		t.Errorf("confidence enum = %v", s.Properties.Confidence.Enum)
	}
	ev := `{"file":"a.go","note":"x"},`
	tooMany := `{"root_cause":"x","evidence":[` + strings.Repeat(ev, s.Properties.Evidence.MaxItems) + `{"file":"a.go","note":"x"}],"reproduce":"x","testable":true,"test_plan":"x","confidence":"high"}`
	if _, err := domain.ParseBugFindings([]byte(tooMany)); err == nil {
		t.Errorf("the parser accepts more evidence than the schema's maxItems (%d)", s.Properties.Evidence.MaxItems)
	}
}

// M7 (D129): the release agent reads and never writes; each of its sessions
// gets the contract of its step appended, and the schemas agree with the
// parsers.
func TestReleaseAgent(t *testing.T) {
	r, err := Get("release-agent")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != "" || slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("release agent = %+v", r)
	}
	// M17, D211: it reads the factory and proposes rollout steps; its prompt
	// names the tools, and no other built-in role has the server.
	if !r.FactoryDriver {
		t.Error("the release agent is not offered the factory-driver server")
	}
	for _, tool := range []string{"release_status", "stage_status", "flag_rollout_status", "propose_rollout_step"} {
		if !strings.Contains(r.SystemPrompt, tool) {
			t.Errorf("the release agent's prompt does not mention %s", tool)
		}
	}
	for _, name := range Names() {
		if other, err := Get(name); err == nil && name != "release-agent" && other.FactoryDriver {
			t.Errorf("role %s is offered the factory-driver server", name)
		}
	}
	for contract, valid := range map[string]string{
		config.ContractReleaseNotes:    `{"bump":"minor","reason":"r","notes":"- gc-1: x","breaking":[]}`,
		config.ContractReleaseAnalysis: `{"suspects":[{"issue":"gc-1","likelihood":"high","why":"w"}],"summary":"s"}`,
	} {
		schema, err := ContractSchema(contract)
		if err != nil {
			t.Fatal(err)
		}
		p, err := WithContract(r.SystemPrompt, contract)
		if err != nil || !strings.HasPrefix(p, strings.TrimRight(r.SystemPrompt, "\n")) || !strings.HasSuffix(p, string(schema)) {
			t.Errorf("%s: prompt does not end with the schema (%v)", contract, err)
		}
		var s struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(schema, &s); err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		_ = json.Unmarshal([]byte(valid), &obj)
		for _, k := range s.Required {
			if _, ok := obj[k]; !ok {
				t.Errorf("%s: the schema requires %q, which a valid answer lacks", contract, k)
			}
		}
	}
	if _, err := domain.ParseReleaseNotes([]byte(`{"bump":"minor","reason":"r","notes":"- gc-1: x","breaking":[]}`)); err != nil {
		t.Errorf("parser rejects the example: %v", err)
	}
	if _, err := WithContract("p", "release-poem"); err == nil {
		t.Error("an unknown contract was accepted")
	}
}

// M13 (D159): the coder wraps the issue's flag with OpenFeature, the reviewer
// checks the wrap, the refiner may name the flag, and the schema's flag pattern
// is the parser's.
func TestFlagRoles(t *testing.T) {
	for role, wants := range map[string][]string{
		"coder":         {"Feature flag", "OpenFeature", "default of `false`"},
		"code-reviewer": {"feature flag", "OpenFeature", "defaults to off"},
		"refiner":       {"`flag`", "flags: {enabled: true}", "Flag: <key>"},
		// D162: tests for both states, read from the environment of the stage's two runs.
		// D257: a flag's state is asserted only when the release ships it.
		"e2e-test-writer": {"Feature flag", "E2E_FLAG_STATE", "E2E_FLAGS", "without `E2E_FLAG_STATE`", "the flag off", "the new behavior is absent", "only when `E2E_FLAGS` names your flag"},
	} {
		r, err := Get(role)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(r.SystemPrompt, want) {
				t.Errorf("%s prompt lacks %q", role, want)
			}
		}
	}

	raw, err := ContractSchema(config.ContractRefinedSpec)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct {
			Pattern string `json:"pattern"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(s.Properties["flag"].Pattern)
	for _, key := range []string{"new-ui", "a", "x1-2", "New UI", "1a", "-a", strings.Repeat("a", 64)} {
		if got, want := pattern.MatchString(key), domain.ValidFlagKey(key); got != want {
			t.Errorf("flag %q: the schema says %v, the parser %v", key, got, want)
		}
	}
}

// M13 (D163): the flag-cleanup role removes a flag at full, keeping the "on" tests.
func TestFlagCleanupRole(t *testing.T) {
	r, err := Get("flag-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != "" {
		t.Errorf("flag-cleanup writes code like the coder, with no contract: %+v", r)
	}
	for _, want := range []string{"OpenFeature", `"off" code path`, `tests of the "on" state`, "registry", "do not push"} {
		if !strings.Contains(strings.ToLower(r.SystemPrompt), strings.ToLower(want)) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

// M14 (D169): a built-in role's files, for a project's own copy of it.
func TestRaw(t *testing.T) {
	src, err := Raw("coder")
	if err != nil {
		t.Fatal(err)
	}
	if src.PromptPath != "prompts/coder.md" || len(src.Prompt) == 0 || !strings.Contains(string(src.YAML), "name: coder") {
		t.Errorf("Raw(coder) = path %q, %d bytes of prompt, yaml %q", src.PromptPath, len(src.Prompt), src.YAML)
	}
	// The copy parses on its own, from the files Raw returned.
	r, err := Parse(src.YAML, func(p string) ([]byte, error) {
		if p != src.PromptPath {
			return nil, errors.New("unexpected " + p)
		}
		return src.Prompt, nil
	})
	if err != nil || r.Name != "coder" {
		t.Errorf("parsing the copy: %+v, %v", r, err)
	}
	if _, err := Raw("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Raw(nope) = %v", err)
	}
}

// M17, D212: the advice on a rollout step has no JSON result: its contract
// appends no schema and says the final message is not read, and the release
// agent's prompt describes the advice task.
func TestReleaseAgentAdviceContract(t *testing.T) {
	r, err := Get("release-agent")
	if err != nil {
		t.Fatal(err)
	}
	p, err := WithContract(r.SystemPrompt, config.ContractRolloutAdvice)
	if err != nil || !strings.HasPrefix(p, strings.TrimRight(r.SystemPrompt, "\n")) || strings.Contains(p, "JSON Schema") ||
		!strings.Contains(p, "Your final message is not read") {
		t.Errorf("prompt = %q, %v", p, err)
	}
	if _, err := ContractSchema(config.ContractRolloutAdvice); err == nil {
		t.Error("the advice contract has a schema")
	}
	for _, want := range []string{"advice on a rollout step", "exactly once", "`advance`", "`hold`"} {
		if !strings.Contains(r.SystemPrompt, want) {
			t.Errorf("the release agent's prompt lacks %q", want)
		}
	}
}

// M20, D246: the verifier drives a deployed stage and reports findings; it
// changes nothing in the repository, is offered the verify server, and no
// other built-in role is.
func TestVerifierRole(t *testing.T) {
	r, err := Get("verifier")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractVerifyReport || !r.Verify || r.DefaultHarness != "claude-code" || r.DefaultBudgetUSD != config.DefaultVerifyBudgetUSD {
		t.Errorf("verifier = %+v", r)
	}
	if r.DefaultModel != "" {
		t.Errorf("a built-in role names no model, the deployment's default applies: %q", r.DefaultModel)
	}
	if slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" }) || !slices.Contains(r.AllowedTools, "bash") {
		t.Errorf("tools = %v: the verifier needs a shell for curl and the browser, and never edits files", r.AllowedTools)
	}
	for _, want := range []string{".factory/verify/README.md", "features/*.md", "record_evidence", "open_findings", "environment variables", "uncovered", "fingerprint",
		// D258: a feature of the map that is gone is a finding.
		"no longer has is a finding",
		// D259: the map is the only reference, and budget is a reason only when spent.
		"Judge the application against the map only", "spent most of it"} {
		if !strings.Contains(r.SystemPrompt, want) {
			t.Errorf("the verifier's prompt lacks %q", want)
		}
	}
	// frk-15: a credential is typed into a form by its name, never read out.
	if !strings.Contains(r.SystemPrompt, "by its name") || !strings.Contains(r.SystemPrompt, "browser_type") {
		t.Error("the verifier's prompt does not say how to type a credential into a form")
	}
	schema, _ := ContractSchema(config.ContractVerifyReport)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) || !strings.Contains(r.SystemPrompt, "final message must be only") {
		t.Error("the verify-report schema is not appended to the verifier's prompt")
	}
	for _, name := range Names() {
		if other, err := Get(name); err == nil && name != "verifier" && other.Verify {
			t.Errorf("role %s is offered the verify server", name)
		}
	}
}

// The verify-report schema shown to the verifier and the parser must agree.
func TestVerifyReportSchemaMatchesParser(t *testing.T) { // M20, D246
	raw, err := ContractSchema(config.ContractVerifyReport)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Journeys struct {
				MaxItems int `json:"maxItems"`
				Items    struct {
					Properties struct {
						Status struct{ Enum []string } `json:"status"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"journeys"`
			Findings struct {
				Items struct {
					Required   []string `json:"required"`
					Properties struct {
						Fingerprint struct{ Pattern string } `json:"fingerprint"`
						Severity    struct{ Enum []string }  `json:"severity"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"findings"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Required, []string{"journeys", "findings", "uncovered", "summary"}) {
		t.Errorf("required = %v", s.Required)
	}
	if want := []string{"passed", "failed", "inconclusive"}; !slices.Equal(s.Properties.Journeys.Items.Properties.Status.Enum, want) {
		t.Errorf("journey status enum = %v", s.Properties.Journeys.Items.Properties.Status.Enum)
	}
	if want := []string{"low", "medium", "high"}; !slices.Equal(s.Properties.Findings.Items.Properties.Severity.Enum, want) {
		t.Errorf("severity enum = %v", s.Properties.Findings.Items.Properties.Severity.Enum)
	}
	if want := []string{"fingerprint", "title", "feature", "journey", "steps", "expected", "actual", "severity"}; !slices.Equal(s.Properties.Findings.Items.Required, want) {
		t.Errorf("finding required = %v", s.Properties.Findings.Items.Required)
	}
	if re, err := regexp.Compile(s.Properties.Findings.Items.Properties.Fingerprint.Pattern); err != nil || !re.MatchString("book-page-cover-overlaps-title") || re.MatchString("Bad Fingerprint") {
		t.Errorf("fingerprint pattern %q: %v", s.Properties.Findings.Items.Properties.Fingerprint.Pattern, err)
	}
	valid := `{"journeys":[{"feature":"search","journey":"find a book","status":"passed"}],"findings":[{"fingerprint":"cover-overlaps-title","title":"t","feature":"f","journey":"j","steps":["a"],"expected":"e","actual":"a","severity":"low"}],"uncovered":[],"summary":"s"}`
	if _, err := domain.ParseVerifyReport([]byte(valid)); err != nil {
		t.Errorf("parser rejects the example: %v", err)
	}
	many := strings.Repeat(`{"feature":"f","journey":"j","status":"passed"},`, s.Properties.Journeys.MaxItems) + `{"feature":"f","journey":"j","status":"passed"}`
	if _, err := domain.ParseVerifyReport([]byte(`{"journeys":[` + many + `],"findings":[],"uncovered":[],"summary":"s"}`)); err == nil {
		t.Errorf("the parser accepts more journeys than the schema's maxItems (%d)", s.Properties.Journeys.MaxItems)
	}
}

// The verifier belongs to Verify runs: a workflow step cannot use it.
func TestVerifierCannotBeAWorkflowRole(t *testing.T) { // M20, D246
	w, err := config.ParseWorkflow([]byte("name: w\nversion: 1\nsteps:\n  - id: v\n    agent: {role: verifier}\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.ResolveRoles(w, Get)
	if err == nil || !strings.Contains(err.Error(), "only a Verify run") {
		t.Errorf("ResolveRoles = %v, want an error saying only a Verify run runs the verifier", err)
	}
}

// M20 (D251): the verify-mapper writes the feature map from the code and never
// drives the application; the coder and the reviewer keep the map true.
func TestVerifyMapperRole(t *testing.T) {
	r, err := Get("verify-mapper")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != "" || r.Verify {
		t.Errorf("verify-mapper writes files like the coder, with no contract and no browser: %+v", r)
	}
	for _, want := range []string{".factory/verify/README.md", "features/<feature>.md", "environment variables", "never write a secret", "proof run sent your work back", "do not push", "proven changes", "keep only journeys"} {
		if !strings.Contains(strings.ToLower(r.SystemPrompt), strings.ToLower(want)) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	for _, name := range []string{"coder", "code-reviewer"} {
		r, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{".factory/verify/", "written only by", domain.LabelVerifyMap, domain.LabelVerifyMaintain} {
			if !strings.Contains(r.SystemPrompt, want) {
				t.Errorf("%s prompt lacks %q", name, want)
			}
		}
	}
	coder, err := Get("coder")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(coder.SystemPrompt, "Do not edit `.factory/verify/`") {
		t.Error("the coder prompt does not tell the agent not to edit the map")
	}
}

// M21 (D270): the triage role is read-only, speaks the Gemini API through the
// Antigravity harness by default, returns a triage pick and is told the format.
func TestTriageReturnsATriagePick(t *testing.T) {
	r, err := Get("triage")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractTriagePick || r.DefaultHarness != "antigravity" || r.DefaultModel != "gemini/gemini-4-neon" || r.DefaultBudgetUSD != 0.5 {
		t.Errorf("triage = %+v", r)
	}
	if slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("triage must not change the workspace: tools = %v", r.AllowedTools)
	}
	schema, _ := ContractSchema(config.ContractTriagePick)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) {
		t.Error("the platform's contract instructions are not appended")
	}
}

// M21 (D270): the JSON Schema shown to triage and the Go parser must agree.
func TestTriagePickSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractTriagePick)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Reason struct {
				MaxLength int `json:"maxLength"`
			} `json:"reason"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Required, []string{"workflow", "reason"}) || s.Properties.Reason.MaxLength != domain.MaxTriageReason {
		t.Errorf("schema = %+v, parser max reason %d", s, domain.MaxTriageReason)
	}
	if _, err := domain.ParseTriagePick([]byte(`{"workflow":"feature","reason":"` + strings.Repeat("x", s.Properties.Reason.MaxLength+1) + `"}`)); err == nil {
		t.Error("the parser accepts a reason longer than the schema's maxLength")
	}
}

// M21 (D271): the investigator only reads and returns an investigation report.
func TestInvestigatorRole(t *testing.T) {
	r, err := Get("investigator")
	if err != nil {
		t.Fatal(err)
	}
	if r.OutputContract != config.ContractInvestigationReport || slices.ContainsFunc(r.AllowedTools, func(t string) bool { return t == "edit" || t == "write" || t == "bash" }) {
		t.Errorf("investigator = %+v", r)
	}
	schema, _ := ContractSchema(config.ContractInvestigationReport)
	if !strings.HasSuffix(r.SystemPrompt, string(schema)) || !strings.Contains(r.SystemPrompt, "do not change code") {
		t.Errorf("the report schema is not appended to the investigator's prompt, or the prompt allows changes:\n%s", r.SystemPrompt)
	}
}

// The report schema shown to the investigator and the parser the run uses agree.
func TestInvestigationReportSchemaMatchesParser(t *testing.T) {
	raw, err := ContractSchema(config.ContractInvestigationReport)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if want := []string{"summary", "findings", "recommendation"}; !slices.Equal(s.Required, want) {
		t.Errorf("required = %v, want %v", s.Required, want)
	}
	doc := func(field string, n int) []byte {
		m := map[string]string{"summary": "s", "findings": "f", "recommendation": "r"}
		m[field] = strings.Repeat("a", n)
		b, _ := json.Marshal(m)
		return b
	}
	for field, p := range s.Properties {
		if _, err := domain.ParseInvestigationReport(doc(field, p.MaxLength)); err != nil {
			t.Errorf("%s at the schema's limit of %d: %v", field, p.MaxLength, err)
		}
		if _, err := domain.ParseInvestigationReport(doc(field, p.MaxLength+1)); err == nil {
			t.Errorf("%s over the schema's limit of %d parsed", field, p.MaxLength+1)
		}
	}
}
