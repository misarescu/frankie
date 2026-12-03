package askhuman

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveTools(t *testing.T, h *Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// M17, D211: a handler serves the tools it is given under its own name, and
// none of frankie's unless their functions are set.
func TestToolsServedUnderTheHandlersName(t *testing.T) {
	var got json.RawMessage
	url := serveTools(t, &Handler{Name: "other", Instructions: "Use me.", Tools: []Tool{{
		Name: "echo", Description: "Echo.", Schema: map[string]any{"type": "object"},
		Call: func(_ context.Context, args json.RawMessage) (string, error) { got = args; return "echoed", nil },
	}}})
	_, init := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if !strings.Contains(init, `"name":"other"`) || !strings.Contains(init, "Use me.") {
		t.Errorf("initialize = %s", init)
	}
	_, list := post(t, url, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if !strings.Contains(list, `"name":"echo"`) || strings.Contains(list, ToolName) || strings.Contains(list, OpenIssueToolName) {
		t.Errorf("tools/list = %s", list)
	}
	_, call := post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"a":1}}}`)
	if !strings.Contains(call, "echoed") || !strings.Contains(call, `"isError":false`) || string(got) != `{"a":1}` {
		t.Errorf("call = %s with %s", call, got)
	}
	_, none := post(t, url, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo"}}`)
	if !strings.Contains(none, `"isError":false`) || string(got) != `{}` {
		t.Errorf("a call without arguments = %s with %s", none, got)
	}
	_, other := post(t, url, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ask_human","arguments":{"question":"x"}}}`)
	if !strings.Contains(other, `"code":-32602`) {
		t.Errorf("a tool of another server = %s", other)
	}
}

func TestToolValidationAndFailure(t *testing.T) {
	called := false
	url := serveTools(t, &Handler{Tools: []Tool{
		{Name: "strict", Schema: map[string]any{"type": "object"},
			Validate: func(json.RawMessage) error { return errors.New("missing the thing") },
			Call:     func(context.Context, json.RawMessage) (string, error) { called = true; return "", nil }},
		{Name: "fails", Schema: map[string]any{"type": "object"},
			Call: func(context.Context, json.RawMessage) (string, error) {
				return "", errors.New("the control plane said no")
			}},
		{Name: "gone", Schema: map[string]any{"type": "object"},
			Call: func(context.Context, json.RawMessage) (string, error) { return "", context.Canceled }},
	}})
	_, strict := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"strict","arguments":{}}}`)
	if !strings.Contains(strict, "missing the thing") || !strings.Contains(strict, `"isError":true`) || called {
		t.Errorf("an invalid call = %s (call made: %v)", strict, called)
	}
	_, fails := post(t, url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fails","arguments":{}}}`)
	if !strings.Contains(fails, "the control plane said no") || !strings.Contains(fails, `"isError":true`) {
		t.Errorf("a failed call = %s", fails)
	}
	if _, gone := post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gone","arguments":{}}}`); strings.Contains(gone, "isError") {
		t.Errorf("a canceled call is answered: %s", gone)
	}
}
