package antigravity

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
)

// maxOutputBytes caps tool output kept in a single event. Full transcripts move
// to object storage later (docs/spec/02-domain-model.md, Postgres conventions).
const maxOutputBytes = 256 << 10

// shellTool is the Antigravity tool whose results are reported as command_output.
const shellTool = "run_command"

// Step states that mean a tool step is still running; any other state ends it.
const (
	stateActive  = "ACTIVE"
	statePending = "PENDING"
	stateWaiting = "WAITING"
)

// statusSuccess is the result status of a turn that produced a response.
const statusSuccess = "SUCCESS"

// streamLine is a line of `agy --output-format stream-json` output: an event
// name and the payload under the key of the same name (headless docs).
type streamLine struct {
	Event      string       `json:"event"`
	StepUpdate *stepUpdate  `json:"step_update"`
	Result     *resultEvent `json:"result"`
}

type stepUpdate struct {
	ConversationID string    `json:"conversation_id"`
	StepIndex      int       `json:"step_index"`
	State          string    `json:"state"`
	StepType       string    `json:"step_type"`
	ToolName       string    `json:"tool_name"`
	TextDelta      string    `json:"text_delta"`
	ToolInfo       *toolInfo `json:"tool_info"`
}

type toolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Error      *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// resultEvent ends a turn. Its counters are cumulative over the session; its
// response is the turn's own.
type resultEvent struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Response       string `json:"response"`
	Error          string `json:"error"`
	NumTurns       int    `json:"num_turns"`
	Usage          *struct {
		InputTokens     int64 `json:"input_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
		CacheReadTokens int64 `json:"cache_read_tokens"`
	} `json:"usage"`
	// DeniedActions lists what headless mode refused because nothing approved
	// it. The turn then ends with status SUCCESS and the process exits 0.
	DeniedActions []struct {
		Action      string `json:"action"`
		DisplayName string `json:"display_name"`
	} `json:"denied_actions"`
}

// turnResult is the outcome of a finished turn.
type turnResult struct {
	status string
	text   string
	err    string
	denied []string // refused actions, e.g. "command (Bash)"
	// refused is set when a tool step of this turn was refused; the result's
	// denied_actions alone cannot tell, it keeps listing an earlier turn's
	// refusal (conformance test, agy 1.5.20).
	refused bool
	// refusedCommands are the shell commands of the turn that were refused.
	refusedCommands []string
}

// failure is why the turn counts as failed, or "" when it succeeded. A
// refused action is a failure although the status says SUCCESS: the turn ended
// at the refusal and the work it stood for was not done.
func (r turnResult) failure() string {
	switch {
	case len(r.denied) > 0:
		return "the harness refused an action nothing approved: " + strings.Join(r.denied, ", ")
	case r.status != statusSuccess:
		reason := "the harness ended a turn with status " + r.status
		if r.err != "" {
			reason += ": " + truncate(r.err, 1024)
		}
		return reason
	}
	return ""
}

// translator maps stream-json lines to normalized events. Not safe for concurrent use.
type translator struct {
	emit      runner.Emit
	announced map[int]bool             // tool steps whose call was emitted
	text      map[int]*strings.Builder // response text per agent_response step
	sessionID string
	answer    string   // the last message of the running turn
	refused   bool     // a tool step of the running turn was refused
	failedCmd []string // shell commands of the running turn that were refused
	last      *turnResult
	totals    runner.TokenUsage
}

func newTranslator(emit runner.Emit) *translator {
	return &translator{emit: emit, announced: map[int]bool{}, text: map[int]*strings.Builder{}}
}

// handle processes one output line and returns the turn result when the line
// ended a turn.
func (t *translator) handle(raw []byte) *turnResult {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var l streamLine
	if err := json.Unmarshal(raw, &l); err != nil {
		t.emit(domain.EventError, runner.Error{Message: "unparseable harness output", Detail: truncate(string(raw), 512)})
		return nil
	}
	switch {
	case l.StepUpdate != nil:
		t.step(l.StepUpdate)
	case l.Result != nil:
		return t.result(l.Result)
	}
	// init and unknown events carry nothing for the normalized stream.
	return nil
}

func (t *translator) step(s *stepUpdate) {
	if s.ConversationID != "" {
		t.sessionID = s.ConversationID
	}
	switch s.StepType {
	case "agent_response":
		// Partial fragments arrive as ACTIVE events and the rest with DONE;
		// the message is emitted whole, once the step is done.
		b := t.text[s.StepIndex]
		if b == nil {
			b = &strings.Builder{}
			t.text[s.StepIndex] = b
		}
		b.WriteString(s.TextDelta)
		if s.State == stateActive {
			return
		}
		delete(t.text, s.StepIndex)
		if text := strings.TrimSpace(b.String()); text != "" {
			t.answer = text
			t.emit(domain.EventAssistantMessage, runner.AssistantMessage{Text: text})
		}
	case "tool":
		t.tool(s)
	}
}

// tool announces a tool call at its first event and reports its output when
// the step ends. The stream names no call IDs; the step index is unique in a
// session.
func (t *translator) tool(s *stepUpdate) {
	id := "step-" + strconv.Itoa(s.StepIndex)
	name, input := s.ToolName, json.RawMessage("null")
	if s.ToolInfo != nil {
		if name == "" {
			name = s.ToolInfo.Name
		}
		if len(s.ToolInfo.Parameters) > 0 {
			input = s.ToolInfo.Parameters
		}
	}
	if !t.announced[s.StepIndex] {
		t.announced[s.StepIndex] = true
		t.emit(domain.EventToolCall, runner.ToolCall{ID: id, Name: name, Input: input})
	}
	if s.State == stateActive || s.State == statePending || s.State == stateWaiting {
		return
	}
	var output string
	isError := s.State != "DONE"
	refused := false
	if s.ToolInfo != nil {
		output = s.ToolInfo.Output
		if e := s.ToolInfo.Error; e != nil {
			isError = true
			refused = strings.Contains(e.Message, "permission check failed")
			output = strings.TrimSpace(e.Message + "\n" + output)
		}
	}
	if name == shellTool && s.State == "DONE" && output == "" {
		// A command that ran always reports an output ("Command exited with
		// code 0." at least). agy sometimes reports a refused one as DONE with
		// neither output nor error (7 of 50 runs on linux-arm64, none on
		// macOS); the refusal is then only in the result's denied_actions.
		isError, refused = true, true
		output = "the harness ended the step without running the command"
	}
	output = truncate(output, maxOutputBytes)
	if refused {
		t.refused = true
		if c := shellCommandOf(input); name == shellTool && c != "" {
			t.failedCmd = append(t.failedCmd, c)
		}
	}
	if name == shellTool {
		t.emit(domain.EventCommandOutput, runner.CommandOutput{ToolCallID: id, Output: output, IsError: isError})
	} else {
		t.emit(domain.EventToolResult, runner.ToolResult{ToolCallID: id, Name: name, Content: output, IsError: isError})
	}
}

func (t *translator) result(r *resultEvent) *turnResult {
	if r.ConversationID != "" {
		t.sessionID = r.ConversationID
	}
	if u := r.Usage; u != nil {
		// The counters are session totals and, like the normalized ones, count
		// the input read from the cache apart (the docs' two-turn example:
		// 30384 input and no cache read, then 278 more input and 30214 read).
		// A result without them (a failed start) lowers nothing.
		t.totals = runner.TokenUsage{
			InputTokens:          max(t.totals.InputTokens, u.InputTokens),
			OutputTokens:         max(t.totals.OutputTokens, u.OutputTokens),
			CacheReadInputTokens: max(t.totals.CacheReadInputTokens, u.CacheReadTokens),
			Turns:                max(t.totals.Turns, r.NumTurns),
		}
	}
	t.emit(domain.EventTokenUsage, t.totals)
	// The turn's result is its last message: the response field joins every
	// message of the turn, those before a tool call included.
	res := &turnResult{status: r.Status, text: cmp.Or(t.answer, strings.TrimSpace(r.Response)), err: r.Error}
	t.answer = ""
	res.refused, res.refusedCommands, t.refused, t.failedCmd = t.refused, t.failedCmd, false, nil
	for _, d := range r.DeniedActions {
		res.denied = append(res.denied, fmt.Sprintf("%s (%s)", d.Action, d.DisplayName))
	}
	t.last = res
	return res
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + fmt.Sprintf("\n[truncated %d bytes]", len(s)-limit)
}

// shellCommandOf is the command line in the arguments of a shell tool call.
func shellCommandOf(input json.RawMessage) string {
	var in struct {
		CommandLine string `json:"CommandLine"`
	}
	_ = json.Unmarshal(input, &in)
	return in.CommandLine
}
