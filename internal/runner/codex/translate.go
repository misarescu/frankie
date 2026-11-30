package codex

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
)

// maxOutputBytes caps tool output kept in a single event, as for the other harnesses.
const maxOutputBytes = 256 << 10

// shellTool is the Codex tool whose calls are reported as command_execution
// items and whose results become command_output events.
const shellTool = "exec_command"

// record is a line of `codex exec --json`: thread and turn lifecycle events,
// items, and errors.
type record struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     *item  `json:"item"`
	Usage    *struct {
		InputTokens      int64 `json:"input_tokens"`
		CachedInput      int64 `json:"cached_input_tokens"`
		CacheWriteInput  int64 `json:"cache_write_input_tokens"`
		OutputTokens     int64 `json:"output_tokens"`
		ReasoningOutputs int64 `json:"reasoning_output_tokens"`
	} `json:"usage"`
	// Error is the failure of turn.failed; Message that of an error event.
	Error   *struct{ Message string } `json:"error"`
	Message string                    `json:"message"`
}

// item is what a turn did: a message, a command, an MCP tool call, or an error.
type item struct {
	ID   string `json:"id"`
	Type string `json:"type"`

	// agent_message, error
	Text    string `json:"text"`
	Message string `json:"message"`

	// command_execution
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
	Status           string `json:"status"`

	// mcp_tool_call
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    *struct {
		Content json.RawMessage `json:"content"`
	} `json:"result"`
	Error *struct{ Message string } `json:"error"`
}

// hookTrustNotice is what Codex reports, as an error item, for the flag that
// lets the session's own read-only hook run; it says nothing about the session.
const hookTrustNotice = "`--dangerously-bypass-hook-trust` is enabled"

// translator maps one codex process's events to normalized events: the
// first process of a session, or one that resumed it after a steer. Not safe
// for concurrent use; one reader goroutine feeds it.
type translator struct {
	emit runner.Emit
	// suffix keeps item IDs unique across a session's processes, which each
	// number their items from zero.
	suffix   string
	announce map[string]bool // item IDs whose tool call was emitted
	inflight int             // tool calls started and not yet completed

	// Set by the events below, read once the process ended.
	threadID  string
	lastText  string
	turnDone  bool   // turn.completed or turn.failed was seen
	failure   string // the message of turn.failed
	totals    *runner.TokenUsage
	onThread  func(id string)
	onTool    func()
	onTurnEnd func()
}

func newTranslator(emit runner.Emit, n int, totals *runner.TokenUsage) *translator {
	t := &translator{emit: emit, announce: map[string]bool{}, totals: totals,
		onThread: func(string) {}, onTool: func() {}, onTurnEnd: func() {}}
	if n > 1 {
		t.suffix = fmt.Sprintf(".%d", n)
	}
	return t
}

func (t *translator) handle(r record) {
	switch r.Type {
	case "thread.started":
		t.threadID = r.ThreadID
		t.onThread(r.ThreadID)
	case "item.started":
		if r.Item != nil {
			t.started(r.Item)
		}
	case "item.completed":
		if r.Item != nil {
			t.completed(r.Item)
		}
	case "turn.completed":
		t.turnDone = true
		if u := r.Usage; u != nil {
			// Codex reports the thread's totals, with the cached input
			// counted in the input; normalize as Anthropic's API does.
			t.totals.InputTokens = max(u.InputTokens-u.CachedInput-u.CacheWriteInput, 0)
			t.totals.CacheReadInputTokens = u.CachedInput
			t.totals.CacheCreationInputTokens = u.CacheWriteInput
			t.totals.OutputTokens = u.OutputTokens
		}
		t.totals.Turns++
		t.emit(domain.EventTokenUsage, *t.totals)
		t.onTurnEnd()
	case "turn.failed":
		t.turnDone = true
		if r.Error != nil {
			t.failure = r.Error.Message
		}
		t.onTurnEnd()
	case "error":
		// A failed turn repeats its last error in turn.failed.
		t.emit(domain.EventError, runner.Error{Message: "harness error", Detail: r.Message})
	}
	// turn.started and thread-level bookkeeping carry nothing more.
}

func (t *translator) started(it *item) {
	switch it.Type {
	case "command_execution":
		t.call(it, shellTool, map[string]string{"command": unwrapShell(it.Command)})
	case "mcp_tool_call":
		t.call(it, mcpName(it), rawOrNull(it.Arguments))
	}
}

// call announces an item as a tool call, once.
func (t *translator) call(it *item, name string, input any) {
	if t.announce[it.ID] {
		return
	}
	t.announce[it.ID] = true
	t.inflight++
	t.emit(domain.EventToolCall, runner.ToolCall{ID: it.ID + t.suffix, Name: name, Input: input})
	t.onTool()
}

func (t *translator) completed(it *item) {
	switch it.Type {
	case "agent_message":
		if it.Text != "" {
			t.lastText = it.Text
			t.emit(domain.EventAssistantMessage, runner.AssistantMessage{Text: it.Text})
		}
	case "command_execution":
		t.started(it)
		failed := it.Status == "failed" || it.Status == "declined" || (it.ExitCode != nil && *it.ExitCode != 0)
		t.end(it)
		t.emit(domain.EventCommandOutput, runner.CommandOutput{
			ToolCallID: it.ID + t.suffix, Output: truncate(it.AggregatedOutput, maxOutputBytes), IsError: failed})
	case "mcp_tool_call":
		t.started(it)
		out, failed := mcpResult(it)
		t.end(it)
		t.emit(domain.EventToolResult, runner.ToolResult{
			ToolCallID: it.ID + t.suffix, Name: mcpName(it), Content: truncate(out, maxOutputBytes), IsError: failed})
	case "error":
		if !strings.HasPrefix(it.Message, hookTrustNotice) {
			t.emit(domain.EventError, runner.Error{Message: "harness error", Detail: it.Message})
		}
	}
	// reasoning, todo lists and the rest are the model's working, not results.
}

// end marks an announced tool call as done and tells the session.
func (t *translator) end(it *item) {
	if t.announce[it.ID] && t.inflight > 0 {
		t.inflight--
	}
	t.onTool()
}

// mcpName is the tool as the model names it: mcp__<server>__<tool>.
func mcpName(it *item) string { return "mcp__" + it.Server + "__" + it.Tool }

// mcpResult is the text of an MCP tool call's result, or its error.
func mcpResult(it *item) (text string, failed bool) {
	if it.Error != nil && it.Error.Message != "" {
		return it.Error.Message, true
	}
	if it.Result == nil {
		return "", it.Status == "failed"
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(it.Result.Content, &blocks) != nil {
		return string(it.Result.Content), it.Status == "failed"
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		} else {
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return strings.Join(parts, "\n"), it.Status == "failed"
}

// unwrapShell returns the script of a command Codex reports as the shell
// that ran it (`/bin/bash -lc 'make test'`), which is what the model asked
// for; any other command is returned as it is.
func unwrapShell(command string) string {
	words, ok := shellWords(command)
	if ok && len(words) == 3 && (words[1] == "-c" || words[1] == "-lc") {
		return words[2]
	}
	return command
}

// shellWords splits a command line the way a POSIX shell does for plain
// words: single quotes, double quotes and backslashes, no expansions.
func shellWords(s string) (words []string, ok bool) {
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			cur.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case c == '"':
			inWord = true
			for i++; ; i++ {
				if i >= len(s) {
					return nil, false
				}
				if s[i] == '"' {
					break
				}
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case c == ' ' || c == '\t' || c == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, true
}

func rawOrNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + fmt.Sprintf("\n[truncated %d bytes]", len(s)-limit)
}
