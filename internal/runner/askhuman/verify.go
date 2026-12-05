package askhuman

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The verify server and its tools (M20, D249). A Verify session's agent saves
// evidence and reads the findings already open for its target through it. The
// runner holds no credential for the object store, the database or the issue
// tracker: it relays each call to the control plane (the same relay as the
// factory-driver server's), which answers from what it knows of the session's
// Verify run.
const (
	VerifyServerName = "verify"

	ToolRecordEvidence = "record_evidence"
	ToolOpenFindings   = "open_findings"
)

// VerifyToolNames are the tools of the verify server, in the order it lists them.
var VerifyToolNames = []string{ToolRecordEvidence, ToolOpenFindings}

// EvidenceKinds are the kinds record_evidence accepts, as domain.EvidenceKind
// names them.
var EvidenceKinds = []string{"screenshot", "response", "log", "other"}

// maxCaption bounds the caption of a piece of evidence.
const maxCaption = 500

const verifyInstructions = "These tools keep what you find and tell you what is already known. record_evidence stores a file you saved, " +
	"and open_findings lists the open problems already filed for this target. They change nothing else."

// VerifyHandler is the handler of the verify server: every call goes to call.
func VerifyHandler(call FactoryCall) *Handler {
	relay := func(tool string) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, args json.RawMessage) (string, error) { return call(ctx, tool, args) }
	}
	return &Handler{Name: VerifyServerName, Instructions: verifyInstructions, Tools: []Tool{
		{
			Name: ToolRecordEvidence,
			Description: "Keep a file you saved as evidence of what you saw, and get its evidence id back. " +
				"Screenshots the browser tool saved are in the evidence directory: give the path as the tool reported it, or just the file name. " +
				"A response body or a log you wrote with a command must be a file too: write it under the evidence directory first. " +
				"A file may be at most 10 MiB. Put the id in the `evidence` of the finding it supports. Never record a file that shows a credential.",
			Schema: map[string]any{"type": "object", "required": []string{"path", "caption"}, "properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "The file: a name under the evidence directory, or a path inside it or the workspace."},
				"kind":    map[string]any{"type": "string", "enum": EvidenceKinds, "description": "What the file is; other when unset."},
				"caption": map[string]any{"type": "string", "description": "What the file shows, in one sentence."},
			}},
			Validate: func(args json.RawMessage) error {
				if err := requireStrings("path", "caption")(args); err != nil {
					return err
				}
				var a struct{ Kind, Caption string }
				_ = json.Unmarshal(args, &a)
				if a.Kind != "" && !slices.Contains(EvidenceKinds, a.Kind) {
					return fmt.Errorf("kind must be one of %s, not %q", strings.Join(EvidenceKinds, ", "), a.Kind)
				}
				if len(a.Caption) > maxCaption {
					return fmt.Errorf("the caption is %d bytes, at most %d", len(a.Caption), maxCaption)
				}
				return nil
			},
			Call: relay(ToolRecordEvidence),
		},
		{
			Name: ToolOpenFindings,
			Description: "The open problems already filed for this target by earlier Verify runs: each with its fingerprint, title and issue. " +
				"Call it before your report. If a problem you found is one of them, report it with that fingerprint so the run comments on the issue instead of opening a second.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{}},
			Call:   relay(ToolOpenFindings),
		},
	}}
}
