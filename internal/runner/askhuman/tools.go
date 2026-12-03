package askhuman

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// Tool is a tool served by a function, for the servers that offer several
// short calls (the factory-driver server, M17, D211) instead of ask_human's
// long wait. Its call returns text for the agent, or the reason it failed.
type Tool struct {
	Name        string
	Description string
	// Schema is the tool's inputSchema, a JSON Schema object.
	Schema map[string]any
	// Validate refuses arguments the runner can judge without the control
	// plane; nil accepts any. Its error is returned to the agent as the
	// tool's, and the call goes no further.
	Validate func(arguments json.RawMessage) error
	// Call serves the tool.
	Call func(ctx context.Context, arguments json.RawMessage) (string, error)
}

func (t Tool) schema() map[string]any {
	return map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema}
}

// tool returns the served tool of that name.
func (h *Handler) tool(name string) (Tool, bool) {
	for _, t := range h.Tools {
		if t.Name == name && t.Call != nil {
			return t, true
		}
	}
	return Tool{}, false
}

// callTool answers a tools/call of a Tool.
func (h *Handler) callTool(w http.ResponseWriter, r *http.Request, req request, t Tool, arguments json.RawMessage) {
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = json.RawMessage("{}")
	}
	if t.Validate != nil {
		if err := t.Validate(arguments); err != nil {
			writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult(err.Error(), true)})
			return
		}
	}
	text, err := t.Call(r.Context(), arguments)
	switch {
	case errors.Is(err, context.Canceled):
		// The client gave up; nobody reads the result.
	case err != nil:
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult(err.Error(), true)})
	default:
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult(text, false)})
	}
}
