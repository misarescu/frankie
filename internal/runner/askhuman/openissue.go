package askhuman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/misarescu/frankie/internal/domain"
)

// OpenIssueToolName is the tool an agent opens a follow-up issue with (D177).
const OpenIssueToolName = "open_issue"

// Opened is an issue the control plane wrote for the agent.
type Opened struct {
	Key string
	URL string
}

// OpenIssue asks the control plane to write an issue and returns it, or the
// reason it could not be written. The runner holds no credential for the
// issue's host, so the request leaves it as an event.
type OpenIssue func(ctx context.Context, req domain.AgentIssueRequest) (Opened, error)

const openIssueDescription = "Open a follow-up issue for work you found that is outside this task: " +
	"a bug you noticed, a refactoring the change needs, a missing test elsewhere. " +
	"The issue is written to the project's issue tracker at once as a draft, labelled as proposed by an agent; " +
	"a person decides whether it ever starts. Do not use it for work this task asks for, " +
	"and do not open an issue for what you can fix in this change. A step opens only a few issues."

func openIssueSchema() map[string]any {
	return map[string]any{
		"name":        OpenIssueToolName,
		"description": openIssueDescription,
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{"type": "string", "description": "A short title that names the work."},
				"body":  map[string]any{"type": "string", "description": "What is wrong or missing, where you saw it (files, commands), and what done looks like. Markdown."},
				"type":  map[string]any{"type": "string", "enum": []string{"task", "bug", "story", "issue"}, "description": "task (default), bug for a defect, story for work too large for one change, issue for a plain issue with no level."},
			},
			"required": []string{"title", "body"},
		},
	}
}

// callOpenIssue answers a tools/call of open_issue. A request the runner can
// refuse on its own (empty title, unknown type) never leaves the sandbox.
func (h *Handler) callOpenIssue(w http.ResponseWriter, r *http.Request, req request) {
	var p struct {
		Arguments domain.AgentIssueRequest `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{-32602, "bad arguments"}})
		return
	}
	in := p.Arguments
	in.Normalize()
	if err := in.Validate(); err != nil {
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult("The issue was not opened: "+err.Error()+".", true)})
		return
	}
	opened, err := h.OpenIssue(r.Context(), in)
	switch {
	case errors.Is(err, context.Canceled):
		// The client gave up; nobody reads the result.
	case err != nil:
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult("The issue was not opened: "+err.Error(), true)})
	default:
		text := fmt.Sprintf("Opened %s: %s\nIt is a draft on the board, labelled as agent-proposed; it does not start by itself. Carry on with your task.", opened.Key, opened.URL)
		writeJSON(w, response{JSONRPC: "2.0", ID: req.ID, Result: toolResult(text, false)})
	}
}
