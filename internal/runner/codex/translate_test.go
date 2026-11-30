package codex

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

// replay feeds a codex --json transcript to a translator.
func replay(t *testing.T, path string, n int, totals *runner.TokenUsage) (*translator, *runnertest.Recorder) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rec := &runnertest.Recorder{}
	tr := newTranslator(rec.Emit, n, totals)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		tr.handle(r)
	}
	return tr, rec
}

// testdata/session.jsonl is the shape of `codex exec --json` 0.172.0 output:
// a task with shell commands (one failing), an MCP tool call, a transient
// error, and usage that counts the cached input in the input.
func TestTranslateRecordedSession(t *testing.T) {
	var totals runner.TokenUsage
	tr, rec := replay(t, "testdata/session.jsonl", 1, &totals)
	var got []domain.EventType
	for _, e := range rec.All() {
		got = append(got, e.Type)
	}
	want := []domain.EventType{
		domain.EventAssistantMessage,
		domain.EventToolCall, domain.EventCommandOutput,
		domain.EventToolCall, domain.EventCommandOutput,
		domain.EventToolCall, domain.EventToolResult,
		domain.EventError,
		domain.EventAssistantMessage, domain.EventTokenUsage,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	ev := rec.All()
	if c := ev[1].Payload.(runner.ToolCall); c.ID != "item_2" || c.Name != shellTool || shellInput(c.Input) != "echo hello > hello.txt" {
		t.Errorf("shell call = %+v: the wrapping shell is not what the model asked for", c)
	}
	if o := ev[2].Payload.(runner.CommandOutput); o.ToolCallID != "item_2" || o.IsError {
		t.Errorf("successful command output = %+v", o)
	}
	if o := ev[4].Payload.(runner.CommandOutput); o.ToolCallID != "item_3" || !o.IsError || o.Output != "cat: missing.txt: No such file or directory\n" {
		t.Errorf("failed command output = %+v", o)
	}
	if c := ev[5].Payload.(runner.ToolCall); c.Name != "mcp__frankie__ask_human" {
		t.Errorf("MCP call = %+v", c)
	}
	if r := ev[6].Payload.(runner.ToolResult); r.ToolCallID != "item_4" || r.Content != "Port 8080" || r.IsError {
		t.Errorf("MCP result = %+v", r)
	}
	if e := ev[7].Payload.(runner.Error); e.Detail != "Reconnecting... 1/5 (stream closed)" {
		t.Errorf("error = %+v", e)
	}
	// The input counts what the cache served and wrote, which Anthropic-style
	// totals keep apart.
	wantUsage := runner.TokenUsage{InputTokens: 180, OutputTokens: 40, CacheReadInputTokens: 100, CacheCreationInputTokens: 20, Turns: 1}
	if u := ev[9].Payload.(runner.TokenUsage); u != wantUsage {
		t.Errorf("usage = %+v, want %+v", u, wantUsage)
	}
	if tr.threadID != "01a22ea9-85cc-72a1-83fc-039e7f6fdabf" || tr.lastText != "All done." || !tr.turnDone || tr.failure != "" {
		t.Errorf("translator = %+v", tr)
	}
	if tr.inflight != 0 {
		t.Errorf("%d tool calls still running after the turn", tr.inflight)
	}
}

func shellInput(input any) string {
	m, _ := input.(map[string]string)
	return m["command"]
}

// A resumed process numbers its items from zero again, and reports the
// thread's totals so far: IDs stay unique and the totals replace the old ones.
func TestResumedProcessKeepsIDsUniqueAndTotals(t *testing.T) {
	totals := runner.TokenUsage{InputTokens: 1, Turns: 1}
	_, rec := replay(t, "testdata/session.jsonl", 2, &totals)
	var ids []string
	for _, e := range rec.All() {
		if c, ok := e.Payload.(runner.ToolCall); ok {
			ids = append(ids, c.ID)
		}
	}
	if want := []string{"item_2.2", "item_3.2", "item_4.2"}; !slices.Equal(ids, want) {
		t.Errorf("call IDs = %v, want %v", ids, want)
	}
	if totals.InputTokens != 180 || totals.Turns != 2 {
		t.Errorf("totals = %+v", totals)
	}
}

func TestTranslateFailedTurn(t *testing.T) {
	var totals runner.TokenUsage
	rec := &runnertest.Recorder{}
	tr := newTranslator(rec.Emit, 1, &totals)
	ended := 0
	tr.onTurnEnd = func() { ended++ }
	for _, line := range []string{
		`{"type":"thread.started","thread_id":"t1"}`,
		`{"type":"turn.started"}`,
		`{"type":"error","message":"Budget has been exceeded"}`,
		`{"type":"turn.failed","error":{"message":"Budget has been exceeded"}}`,
	} {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		tr.handle(r)
	}
	if !tr.turnDone || tr.failure != "Budget has been exceeded" || ended != 1 {
		t.Errorf("translator = %+v, ended %d", tr, ended)
	}
	if ev := rec.All(); len(ev) != 1 || ev[0].Type != domain.EventError {
		t.Errorf("events = %+v: the failure should be reported once", ev)
	}
}

func TestUnwrapShell(t *testing.T) {
	tests := []struct{ command, want string }{
		{`/bin/zsh -c 'echo hello > hello.txt'`, "echo hello > hello.txt"},
		{`/bin/bash -lc "cd /repo && make test"`, "cd /repo && make test"},
		{`/bin/bash -c 'echo '"'"'quoted'"'"''`, "echo 'quoted'"},
		{`bash -c "echo \"hi\" \$HOME"`, `echo "hi" $HOME`},
		{`git status`, "git status"},
		{`/bin/bash -c 'unterminated`, `/bin/bash -c 'unterminated`},
		{`/bin/bash -c a b`, `/bin/bash -c a b`},
	}
	for _, tt := range tests {
		if got := unwrapShell(tt.command); got != tt.want {
			t.Errorf("unwrapShell(%q) = %q, want %q", tt.command, got, tt.want)
		}
	}
}

func TestMCPResultFailure(t *testing.T) {
	var it item
	if err := json.Unmarshal([]byte(`{"id":"i","type":"mcp_tool_call","server":"s","tool":"t","status":"failed","error":{"message":"boom"}}`), &it); err != nil {
		t.Fatal(err)
	}
	if out, failed := mcpResult(&it); out != "boom" || !failed {
		t.Errorf("mcpResult = %q, %v", out, failed)
	}
}
