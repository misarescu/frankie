package antigravity

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

// feed runs lines through a translator and returns the events and turn results.
func feed(t *testing.T, lines ...string) ([]runnertest.Event, []*turnResult) {
	t.Helper()
	rec := &runnertest.Recorder{}
	tr := newTranslator(rec.Emit)
	var results []*turnResult
	for _, l := range lines {
		if r := tr.handle([]byte(l + "\n")); r != nil {
			results = append(results, r)
		}
	}
	return rec.All(), results
}

// The lines are those of the headless docs and of agy 1.5.20 runs.
const (
	toolActive = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"echo hi"}}}}`
	toolDone   = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"echo hi"},"output":"hi\r\n"}}}`
	// What agy 1.5.20 sometimes reports for a refused command instead of
	// toolDenied (7 of 50 runs on linux, none on macOS): the step is DONE
	// but has no output and no error. A command that ran always has an
	// output, "Command exited with code 0." at least.
	toolDeniedAsDone = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":0.003040417,"tool_info":{"name":"run_command","parameters":{"CommandLine":"echo hello \u003e hello.txt"}}}}`
	toolDenied       = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"rm x"},"error":{"type":"TOOL_ERROR","message":"user denied permission"}}}}`
)

func TestTranslateToolSteps(t *testing.T) {
	events, _ := feed(t, toolActive, toolDone)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	call, ok := events[0].Payload.(runner.ToolCall)
	if events[0].Type != domain.EventToolCall || !ok || call.ID != "step-2" || call.Name != "run_command" {
		t.Errorf("tool call = %+v", events[0])
	}
	if in, _ := json.Marshal(call.Input); string(in) != `{"CommandLine":"echo hi"}` {
		t.Errorf("tool call input = %s", in)
	}
	out, ok := events[1].Payload.(runner.CommandOutput)
	if events[1].Type != domain.EventCommandOutput || !ok || out.ToolCallID != "step-2" || out.Output != "hi\r\n" || out.IsError {
		t.Errorf("command output = %+v", events[1])
	}
}

func TestTranslateToolWithoutAnActiveEvent(t *testing.T) {
	// A step that reports only its end is still announced first.
	events, _ := feed(t, strings.ReplaceAll(toolDone, "run_command", "read_file"))
	if len(events) != 2 || events[0].Type != domain.EventToolCall {
		t.Fatalf("events = %+v", events)
	}
	res, ok := events[1].Payload.(runner.ToolResult)
	if events[1].Type != domain.EventToolResult || !ok || res.Name != "read_file" || res.ToolCallID != "step-2" {
		t.Errorf("tool result = %+v", events[1])
	}
}

func TestTranslateToolError(t *testing.T) {
	events, _ := feed(t, toolDenied)
	out, ok := events[len(events)-1].Payload.(runner.CommandOutput)
	if !ok || !out.IsError || !strings.Contains(out.Output, "user denied permission") {
		t.Errorf("events = %+v", events)
	}
}

func TestTranslateCommandThatDidNotRun(t *testing.T) {
	events, _ := feed(t, toolActive, toolDeniedAsDone)
	out, ok := events[len(events)-1].Payload.(runner.CommandOutput)
	if !ok || !out.IsError || out.Output == "" {
		t.Errorf("a command step done without an output was reported as run: %+v", events)
	}
	// Other tools may legitimately finish with no content.
	events, _ = feed(t, strings.ReplaceAll(toolDeniedAsDone, "run_command", "list_dir"))
	if res, ok := events[len(events)-1].Payload.(runner.ToolResult); !ok || res.IsError {
		t.Errorf("a tool result with no content = %+v", events)
	}
}

func TestTranslateAgentResponseJoinsFragments(t *testing.T) {
	events, results := feed(t,
		`{"event":"init","conversation_id":"c1","init":{"cwd":"/w","tools":[],"permission_mode":"request-review"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"app"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"le"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"\n"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":3,"state":"DONE","step_type":"checkpoint"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":4,"state":"DONE","step_type":"unknown"}}`,
		`{"event":"future_thing","future_thing":{}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"apple\n","num_turns":1}}`)
	if len(results) != 1 || results[0].text != "apple" || results[0].failure() != "" {
		t.Errorf("results = %+v", results)
	}
	var texts []string
	for _, e := range events {
		if m, ok := e.Payload.(runner.AssistantMessage); ok {
			texts = append(texts, m.Text)
		}
	}
	if len(texts) != 1 || texts[0] != "apple" {
		t.Errorf("messages = %q (events %+v)", texts, events)
	}
}

// The response field joins every message of the turn; the result is the last one.
func TestTranslateResultIsTheLastMessage(t *testing.T) {
	_, results := feed(t,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"Writing the file.\n"}}`,
		toolActive, toolDone,
		`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"Done.\n"}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"Writing the file.\nDone.\n","num_turns":1}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"Nothing said in turn two.\n","num_turns":2}}`)
	if len(results) != 2 || results[0].text != "Done." || results[1].text != "Nothing said in turn two." {
		t.Errorf("results = %+v", results)
	}
}

// Usage is cumulative, and its input excludes what was read from the cache,
// as the normalized total does.
func TestTranslateUsageIsASessionTotal(t *testing.T) {
	events, _ := feed(t,
		`{"event":"result","result":{"status":"SUCCESS","response":"a","num_turns":1,"usage":{"input_tokens":30384,"output_tokens":4,"cache_read_tokens":0,"total_tokens":30388}}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"b","num_turns":2,"usage":{"input_tokens":30662,"output_tokens":8,"cache_read_tokens":30214,"total_tokens":30670}}}`,
		// A result without usage repeats the totals; it never lowers them.
		`{"event":"result","result":{"status":"ERROR","error":"boom","num_turns":0}}`)
	var usage []runner.TokenUsage
	for _, e := range events {
		if u, ok := e.Payload.(runner.TokenUsage); ok {
			usage = append(usage, u)
		}
	}
	want := []runner.TokenUsage{
		{InputTokens: 30384, OutputTokens: 4, Turns: 1},
		{InputTokens: 30662, OutputTokens: 8, CacheReadInputTokens: 30214, Turns: 2},
		{InputTokens: 30662, OutputTokens: 8, CacheReadInputTokens: 30214, Turns: 2},
	}
	if len(usage) != len(want) {
		t.Fatalf("usage = %+v", usage)
	}
	for i := range want {
		if usage[i] != want[i] {
			t.Errorf("usage[%d] = %+v, want %+v", i, usage[i], want[i])
		}
	}
}

func TestTurnFailure(t *testing.T) {
	_, results := feed(t,
		`{"event":"result","result":{"status":"SUCCESS","response":"x","denied_actions":[{"action":"command","display_name":"Bash"},{"action":"write_file","display_name":"Write"}]}}`,
		`{"event":"result","result":{"status":"ERROR","error":"invalid model selection","response":""}}`,
		`{"event":"result","result":{"status":"WAITING","response":""}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"fine"}}`)
	want := []string{
		"the harness refused an action nothing approved: command (Bash), write_file (Write)",
		"the harness ended a turn with status ERROR: invalid model selection",
		"the harness ended a turn with status WAITING",
		"",
	}
	if len(results) != len(want) {
		t.Fatalf("results = %+v", results)
	}
	for i, w := range want {
		if got := results[i].failure(); got != w {
			t.Errorf("failure %d = %q, want %q", i, got, w)
		}
	}
}

func TestTranslateRejectsGarbage(t *testing.T) {
	events, results := feed(t, "not json", "   ", "")
	if len(results) != 0 || len(events) != 1 || events[0].Type != domain.EventError {
		t.Errorf("events = %+v, results = %+v", events, results)
	}
}

// A refused step marks its turn, with the command; a command that failed is not a refusal.
func TestRefusedStepsMarkTheTurn(t *testing.T) {
	step := func(i int, state, params, errMsg string) string {
		e := ""
		if errMsg != "" {
			e = `,"error":{"type":"TOOL_ERROR","message":"` + errMsg + `"}`
		}
		return fmt.Sprintf(`{"event":"step_update","step_update":{"step_index":%d,"state":%q,"step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":%s%s}}}`, i, state, params, e)
	}
	_, results := feed(t,
		step(1, "ERROR", `{"CommandLine":"false"}`, "exit status 1"),
		step(2, "ERROR", `{"CommandLine":"find ."}`, "permission check failed for command"),
		step(3, "DONE", `{"CommandLine":"rm x"}`, ""),
		`{"event":"result","result":{"status":"SUCCESS","denied_actions":[{"action":"command","display_name":"Bash"}]}}`,
		`{"event":"result","result":{"status":"SUCCESS"}}`)
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if !results[0].refused || !slices.Equal(results[0].refusedCommands, []string{"find .", "rm x"}) {
		t.Errorf("result = %+v", results[0])
	}
	if results[1].refused || len(results[1].refusedCommands) != 0 {
		t.Errorf("the next turn inherited the refusal: %+v", results[1])
	}
}

func TestTranslateTruncatesOutput(t *testing.T) {
	big := strings.Repeat("x", maxOutputBytes+10)
	events, _ := feed(t, `{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","output":"`+big+`"}}}`)
	out := events[len(events)-1].Payload.(runner.CommandOutput)
	if !strings.HasSuffix(out.Output, "[truncated 10 bytes]") {
		t.Errorf("output ends %q", out.Output[len(out.Output)-30:])
	}
}
