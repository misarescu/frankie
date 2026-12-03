package askhuman

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The factory-driver server and its tools (M17, D211). The server lets the
// release agent read where a release stands and propose a rollout step. The
// runner holds no credential for the factory: it relays each call to the
// control plane (internal/factorydriver), which answers from what it knows of
// the session's project.
const (
	FactoryDriverServerName = "factory-driver"

	ToolReleaseStatus     = "release_status"
	ToolStageStatus       = "stage_status"
	ToolFlagRolloutStatus = "flag_rollout_status"
	ToolProposeStep       = "propose_rollout_step"
)

// FactoryDriverToolNames are the tools of the factory-driver server, in the
// order it lists them.
var FactoryDriverToolNames = []string{ToolReleaseStatus, ToolStageStatus, ToolFlagRolloutStatus, ToolProposeStep}

// FactoryCall asks the control plane to run one tool of the factory-driver
// server for the session and returns its result, or the reason it failed.
type FactoryCall func(ctx context.Context, tool string, arguments json.RawMessage) (string, error)

const factoryDriverInstructions = "These tools read the factory's state for this session's project and release, and record a proposal for a human gate. " +
	"They change nothing else, and a person decides every gate."

// FactoryDriverHandler is the handler of the factory-driver server: every call
// goes to call.
func FactoryDriverHandler(call FactoryCall) *Handler {
	relay := func(tool string) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, args json.RawMessage) (string, error) { return call(ctx, tool, args) }
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	object := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": append([]string{}, required...)}
	}
	return &Handler{Name: FactoryDriverServerName, Instructions: factoryDriverInstructions, Tools: []Tool{
		{
			Name: ToolReleaseStatus,
			Description: "Where this session's release stands: its version for each repository, and for each stage its deployment " +
				"(phase, message, times) and how its verification ended.",
			Schema: object(map[string]any{}),
			Call:   relay(ToolReleaseStatus),
		},
		{
			Name: ToolStageStatus,
			Description: "The latest deployment of a stage: its phase, message and times, and how its verification ended, flag states included. " +
				"It reads this session's release, or the project's latest release that reached the stage.",
			Schema:   object(map[string]any{"stage": str("The stage's name, e.g. staging.")}, "stage"),
			Validate: requireStrings("stage"),
			Call:     relay(ToolStageStatus),
		},
		{
			Name: ToolFlagRolloutStatus,
			Description: "A feature flag's rollout in this project: its state, the rollout's steps with the current one, " +
				"the gate waiting for a person (if any) and what happened at the steps before.",
			Schema:   object(map[string]any{"flag": str("The flag's key.")}, "flag"),
			Validate: requireStrings("flag"),
			Call:     relay(ToolFlagRolloutStatus),
		},
		{
			Name: ToolProposeStep,
			Description: "Propose what a person should decide at a rollout step's gate: advance the flag to the step, or hold it where it is. " +
				"The proposal is shown on the gate, under its reason; it does not decide the gate, and a later proposal replaces it. " +
				"It fails when no gate waits for that step. Base it on the stage's verification and the rollout so far, and say why.",
			Schema: object(map[string]any{
				"flag":     str("The flag's key."),
				"step":     str("The rollout step the gate waits at, as flag_rollout_status names it, e.g. internal, test-pool, percentage-25 or full."),
				"decision": map[string]any{"type": "string", "enum": []string{"advance", "hold"}, "description": "advance: the person should approve; hold: they should reject and keep the flag where it is."},
				"reason":   str("Why, in a few sentences, from what you read."),
			}, "flag", "step", "decision", "reason"),
			Validate: func(args json.RawMessage) error {
				if err := requireStrings("flag", "step", "decision", "reason")(args); err != nil {
					return err
				}
				var a struct{ Decision string }
				_ = json.Unmarshal(args, &a)
				if a.Decision != "advance" && a.Decision != "hold" {
					return fmt.Errorf("decision must be advance or hold, not %q", a.Decision)
				}
				return nil
			},
			Call: relay(ToolProposeStep),
		},
	}}
}

// requireStrings refuses arguments that lack a non-empty string for any of the
// named fields, naming them.
func requireStrings(fields ...string) func(json.RawMessage) error {
	return func(args json.RawMessage) error {
		var m map[string]any
		if err := json.Unmarshal(args, &m); err != nil {
			return fmt.Errorf("the arguments are not a JSON object: %w", err)
		}
		var missing []string
		for _, f := range fields {
			if s, _ := m[f].(string); strings.TrimSpace(s) == "" {
				missing = append(missing, f)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("missing %s; call the tool again with it", strings.Join(missing, ", "))
		}
		return nil
	}
}
