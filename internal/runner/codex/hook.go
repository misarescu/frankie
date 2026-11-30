package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
)

// hookScript is the PreToolUse hook of a read-only session. Codex runs it
// before every tool call with the call as JSON on stdin; it asks the runner's
// checker (the URL is %s) and prints the answer. A hook that fails is only a
// warning to Codex and the call would run, so a checker that does not answer
// ends in exit status 2, which refuses the call.
const hookScript = `#!/bin/sh
curl -sS -f --max-time 30 --noproxy '*' -X POST --data-binary @- '%s' \
  || { echo "frankie: the read-only check did not answer" >&2; exit 2; }
`

// hookCall is the part of Codex's PreToolUse input the checker reads.
type hookCall struct {
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// checker answers a read-only session's PreToolUse hooks. Codex does not
// report a call its hook refused, so the checker emits the call and its
// refusal itself, as the shell call and failed command output the other
// harnesses report.
type checker struct {
	commands []string
	emit     runner.Emit
	srv      *http.Server
}

// newChecker serves the checker on a loopback port and returns its URL.
func newChecker(commands []string, emit runner.Emit) (*checker, string, error) {
	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("codex: read-only checker: %w", err)
	}
	c := &checker{commands: commands, emit: emit}
	c.srv = &http.Server{Handler: http.HandlerFunc(c.serve), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = c.srv.Serve(lis) }()
	return c, "http://" + lis.Addr().String() + "/pretooluse", nil
}

func (c *checker) close() { _ = c.srv.Close() }

func (c *checker) serve(w http.ResponseWriter, r *http.Request) {
	var call hookCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&call); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	reason := c.check(call)
	if reason == "" {
		_, _ = w.Write([]byte("{}"))
		return
	}
	c.refused(call, reason)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}})
}

// check returns why a call is refused, or "" to let it run: the session's own
// MCP tools, the shell with a read-only command, and nothing else.
func (c *checker) check(call hookCall) string {
	switch {
	case strings.HasPrefix(call.ToolName, "mcp__"):
		return ""
	case call.ToolName == "Bash":
		if permitted(call.ToolInput.Command, c.commands) {
			return ""
		}
		return refusal(c.commands)
	}
	return "This session is read-only: " + call.ToolName + " is not available."
}

// refused reports a refused call in the event stream.
func (c *checker) refused(call hookCall, reason string) {
	if call.ToolName != "Bash" {
		c.emit(domain.EventToolCall, runner.ToolCall{ID: call.ToolUseID, Name: call.ToolName, Input: nil})
		c.emit(domain.EventToolResult, runner.ToolResult{ToolCallID: call.ToolUseID, Name: call.ToolName, Content: reason, IsError: true})
		return
	}
	c.emit(domain.EventToolCall, runner.ToolCall{ID: call.ToolUseID, Name: shellTool, Input: map[string]string{"command": call.ToolInput.Command}})
	c.emit(domain.EventCommandOutput, runner.CommandOutput{ToolCallID: call.ToolUseID, Output: reason, IsError: true})
}
