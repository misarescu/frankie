package api

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
)

// stepIn adds a step execution to the test run in the given status.
func stepIn(t *testing.T, st *store.Store, run domain.Run, stepID string, kind domain.StepKind, status domain.ExecStatus) domain.StepRun {
	t.Helper()
	step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: stepID, Attempt: 1, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	from := domain.ExecPending
	for _, to := range []domain.ExecStatus{domain.ExecRunning, status} {
		if to == from {
			continue
		}
		if step, err = st.TransitionStepRun(t.Context(), step.ID, from, to); err != nil {
			t.Fatal(err)
		}
		from = to
	}
	return step
}

func postJSON(t *testing.T, url, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func getJSON(t *testing.T, url string, out any) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func TestListSteps(t *testing.T) {
	st, srv, run, _ := testServer(t)
	impl := stepIn(t, st, run, "implement", domain.StepAgent, domain.ExecSucceeded)
	if _, err := st.AddStepRunUsage(t.Context(), impl.ID, domain.Usage{CostUSD: 0.42, InputTokens: 1200, OutputTokens: 80}); err != nil {
		t.Fatal(err)
	}
	gate := stepIn(t, st, run, "checks", domain.StepGate, domain.ExecRunning)
	// M5.1: a gate waiting for a person says so.
	if _, err := st.OpenApproval(t.Context(), store.NewApproval{StepRunID: gate.ID, Reason: "protected paths changed", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var got []stepJSON
	getJSON(t, srv.URL+"/api/runs/"+run.ID.String()+"/steps", &got)
	if len(got) != 2 || got[0].StepID != "implement" || got[0].Status != "succeeded" || got[1].Kind != "gate" || got[1].Status != "running" ||
		got[0].CostUSD != 0.42 || got[0].InputTokens != 1200 || got[0].OutputTokens != 80 || got[0].WaitsFor != "" || got[1].WaitsFor != "approval" {
		t.Errorf("steps = %+v", got)
	}
	if code := getJSON(t, srv.URL+"/api/runs/0198f2a4-0000-7000-8000-000000000000/steps", nil); code != http.StatusNotFound {
		t.Errorf("unknown run: %d", code)
	}
}

// M21 (D275): the steps API carries what an agent step's pod used and how it
// came up; a step with neither (a gate) has no such objects.
func TestListStepsShowsUsageAndStartup_M21(t *testing.T) {
	st, srv, run, _ := testServer(t)
	impl := stepIn(t, st, run, "implement", domain.StepAgent, domain.ExecSucceeded)
	created := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	scheduled, ready, first := created.Add(2*time.Second), created.Add(41*time.Second), created.Add(52*time.Second)
	if _, err := st.SetStepRunStartup(t.Context(), impl.ID, store.StepStartupRecord{Role: "coder", PodCreatedAt: &created, PodScheduledAt: &scheduled, PodReadyAt: &ready}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetStepRunFirstOutput(t.Context(), impl.ID, first); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetStepRunResources(t.Context(), impl.ID, domain.StepResources{PeakMemoryBytes: 1 << 30, CPUSeconds: 93.5, PeakCPUMillicores: 1750}); err != nil {
		t.Fatal(err)
	}
	stepIn(t, st, run, "checks", domain.StepGate, domain.ExecSucceeded)

	var raw []map[string]any
	getJSON(t, srv.URL+"/api/runs/"+run.ID.String()+"/steps", &raw)
	if len(raw) != 2 {
		t.Fatalf("steps = %v", raw)
	}
	if raw[0]["role"] != "coder" {
		t.Errorf("role = %v, want the one the step recorded", raw[0]["role"])
	}
	wantRes := map[string]any{"peak_memory_bytes": float64(1 << 30), "cpu_seconds": 93.5, "peak_cpu_millicores": float64(1750)}
	if !maps.Equal(raw[0]["resources"].(map[string]any), wantRes) {
		t.Errorf("resources = %v, want %v", raw[0]["resources"], wantRes)
	}
	// The database returns its own zone; the instants are what count.
	for key, want := range map[string]time.Time{"pod_created_at": created, "pod_scheduled_at": scheduled, "pod_ready_at": ready, "first_output_at": first} {
		text, _ := raw[0]["startup"].(map[string]any)[key].(string)
		if got, err := time.Parse(time.RFC3339, text); err != nil || !got.Equal(want) {
			t.Errorf("startup.%s = %q, want %s", key, text, want)
		}
	}
	if _, ok := raw[1]["resources"]; ok {
		t.Errorf("a gate has resources: %v", raw[1])
	}
	if _, ok := raw[1]["startup"]; ok {
		t.Errorf("a gate has startup: %v", raw[1])
	}
}

// M5.1: the steps API says what is behind each step, from the run's snapshot.
func TestStepDetails(t *testing.T) {
	w, err := config.ParseWorkflow([]byte(`
name: mixed
version: 1
steps:
  - id: implement
    agent: { role: coder }
  - id: document
    agent: { role: coder, harness: opencode, model: openrouter/openai/gpt-5.6-luna }
  - id: checks
    gate: { type: command }
    when: { step: implement, field: testable, equals: true }
  - id: review
    parallel:
      - agent: { role: code-reviewer, harness: pi, model: openrouter/openai/gpt-5.6-terra }
    gate: { type: agent-verdict }
  - id: open-change-request
    action: change-request.open
`))
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]config.Role{"coder": {Name: "coder", DefaultModel: "anthropic/claude-sonnet-5-5"}, "code-reviewer": {Name: "code-reviewer"}}
	// A run's snapshot holds the harness its role or the platform chose (D169).
	raw, err := json.Marshal(snapshot.Snapshot{Workflow: config.ApplyRoleDefaults(w, roles), Roles: roles})
	if err != nil {
		t.Fatal(err)
	}
	got := stepDetails(raw)
	want := map[string]stepDetail{
		"implement":     {Role: "coder", Harness: "claude-code", Model: "anthropic/claude-sonnet-5-5"}, // the role's default model
		"document":      {Role: "coder", Harness: "opencode", Model: "openrouter/openai/gpt-5.6-luna"},
		"checks":        {Gate: "command"},
		"review":        {Gate: "agent-verdict"},
		"code-reviewer": {Role: "code-reviewer", Harness: "pi", Model: "openrouter/openai/gpt-5.6-terra"}, // a parallel branch
	}
	if !maps.Equal(got, want) {
		t.Errorf("stepDetails = %+v\nwant %+v", got, want)
	}
	for _, raw := range []string{`{}`, `not json`, `{"error":"invalid workflow"}`} {
		if got := stepDetails(json.RawMessage(raw)); len(got) != 0 {
			t.Errorf("stepDetails(%s) = %+v, want none", raw, got)
		}
	}
}

// M5.1: the plan lists a run's steps in the order they run, under the IDs
// their executions get, so a timeline can grey out the ones not reached yet.
func TestRunPlan(t *testing.T) {
	w, err := config.ParseWorkflow([]byte(`
name: mixed
version: 1
steps:
  - id: implement
    agent: { role: coder }
  - id: checks
    gate: { type: command }
    when: { step: implement, field: testable, equals: true }
  - id: review
    parallel:
      - agent: { role: code-reviewer, harness: pi, model: openrouter/openai/gpt-5.6-terra }
    gate: { type: agent-verdict }
  - id: open-change-request
    action: change-request.open
`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(snapshot.Snapshot{Workflow: w, Roles: map[string]config.Role{"coder": {Name: "coder"}, "code-reviewer": {Name: "code-reviewer"}}})
	var got []string
	for _, p := range runPlan(raw) {
		got = append(got, p.StepID+":"+p.Kind+":"+p.Role+p.Gate)
	}
	want := []string{"implement:agent:coder", "checks:gate:command", "code-reviewer:agent:code-reviewer", "review:gate:agent-verdict", "open-change-request:action:"}
	if !slices.Equal(got, want) {
		t.Errorf("plan = %v\nwant %v", got, want)
	}
	// D98: a step's condition comes with it, so a skipped step can say why.
	if when := runPlan(raw)[1].When; when == nil || *when != (config.When{Step: "implement", Field: "testable", Equals: true}) {
		t.Errorf("checks.when = %+v", when)
	}
	if p := runPlan(json.RawMessage(`not json`)); p == nil || len(p) != 0 {
		t.Errorf("unreadable snapshot: plan = %#v, want empty", p)
	}

	_, srv, run, _ := testServer(t)
	var plan []planStepJSON
	if code := getJSON(t, srv.URL+"/api/runs/"+run.ID.String()+"/plan", &plan); code != http.StatusOK || plan == nil {
		t.Errorf("GET plan = %d, %#v; want 200 and a list", code, plan)
	}
	if code := getJSON(t, srv.URL+"/api/runs/0198f2a4-0000-7000-8000-000000000000/plan", nil); code != http.StatusNotFound {
		t.Errorf("unknown run: %d", code)
	}
}

// docs/spec/04, "Human intervention": a steer or abort of a running agent
// step becomes a signal to the run's workflow, naming the step.
func TestSteerAndAbortSignalTheWorkflow(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	step := stepIn(t, st, run, "implement", domain.StepAgent, domain.ExecRunning)
	base := srv.URL + "/api/steps/" + step.ID.String()

	if code := postJSON(t, base+"/steer", `{"text":" use the helper ","by":"ana"}`); code != http.StatusAccepted {
		t.Fatalf("steer: %d", code)
	}
	if code := postJSON(t, base+"/abort", `{"reason":"wrong approach"}`); code != http.StatusAccepted {
		t.Fatalf("abort: %d", code)
	}
	want := []signal{
		{run.TemporalWorkflowID, run.TemporalRunID, workflow.SteerSignal, workflow.StepIntervention{StepRunID: step.ID.String(), By: testActorName, Text: "use the helper"}},
		{run.TemporalWorkflowID, run.TemporalRunID, workflow.AbortSignal, workflow.StepIntervention{StepRunID: step.ID.String(), By: testActorName, Text: "wrong approach"}},
	}
	if len(sig.sent) != len(want) {
		t.Fatalf("signals = %+v", sig.sent)
	}
	for i := range want {
		if sig.sent[i] != want[i] {
			t.Errorf("signal %d = %+v, want %+v", i, sig.sent[i], want[i])
		}
	}
}

func TestInterventionRejects(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	running := stepIn(t, st, run, "implement", domain.StepAgent, domain.ExecRunning)
	done := stepIn(t, st, run, "review", domain.StepAgent, domain.ExecSucceeded)
	gate := stepIn(t, st, run, "checks", domain.StepGate, domain.ExecRunning)
	url := func(id, action string) string { return srv.URL + "/api/steps/" + id + "/" + action }
	tests := []struct {
		name, url, body string
		want            int
	}{
		{"no text", url(running.ID.String(), "steer"), `{"text":"  "}`, http.StatusBadRequest},
		{"abort without reason", url(running.ID.String(), "abort"), `{"text":"x"}`, http.StatusBadRequest},
		{"unknown field", url(running.ID.String(), "steer"), `{"text":"x","force":true}`, http.StatusBadRequest},
		{"too long", url(running.ID.String(), "steer"), `{"text":"` + strings.Repeat("x", maxInterventionText+1) + `"}`, http.StatusBadRequest},
		{"bad id", url("nope", "steer"), `{"text":"x"}`, http.StatusBadRequest},
		{"unknown step", url("0198f2a4-0000-7000-8000-000000000000", "steer"), `{"text":"x"}`, http.StatusNotFound},
		{"finished step", url(done.ID.String(), "steer"), `{"text":"x"}`, http.StatusConflict},
		{"gate step", url(gate.ID.String(), "abort"), `{"reason":"x"}`, http.StatusConflict},
	}
	for _, tt := range tests {
		if code := postJSON(t, tt.url, tt.body); code != tt.want {
			t.Errorf("%s: status %d, want %d", tt.name, code, tt.want)
		}
	}
	if len(sig.sent) != 0 {
		t.Errorf("rejected requests signalled: %+v", sig.sent)
	}

	sig.err = errors.New("temporal down")
	if code := postJSON(t, url(running.ID.String(), "steer"), `{"text":"x"}`); code != http.StatusBadGateway {
		t.Errorf("unreachable workflow: %d", code)
	}
	_, noTemporal, _, _ := testServer(t)
	if code := postJSON(t, noTemporal.URL+"/api/steps/"+running.ID.String()+"/steer", `{"text":"x"}`); code != http.StatusServiceUnavailable {
		t.Errorf("without workflows: %d", code)
	}
}
