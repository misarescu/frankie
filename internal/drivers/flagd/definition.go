package flagd

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
)

// Rollout step names, the values of drivers.RolloutStep.Name (D160). They are
// the states a flag moves through, in order, with off before the first.
const (
	StepInternal   = "internal"
	StepTestPool   = "test-pool"
	StepPercentage = "percentage"
	StepFull       = "full"

	stateOff = "off"
)

// metadataKey is the flag metadata that names the revision flagd serves.
const metadataKey = "frankieRevision"

// level is how far a flag is rolled out: a state, and for percentage the
// share of users who get the flag on.
type level struct {
	state string
	pct   int
}

var off = level{state: stateOff}

// levelOf is the level a rollout step moves a flag to.
func levelOf(step drivers.RolloutStep) (level, error) {
	switch step.Name {
	case StepInternal, StepTestPool, StepFull:
		return level{state: step.Name}, nil
	case StepPercentage:
		if step.Percentage < 1 || step.Percentage > 99 {
			return level{}, fmt.Errorf("a percentage step is from 1 to 99, not %d", step.Percentage)
		}
		return level{state: StepPercentage, pct: step.Percentage}, nil
	}
	return level{}, fmt.Errorf("%q is not a rollout step (internal, test-pool, percentage or full)", step.Name)
}

// revision names what flagd serves for a flag at l after deployment dep.
func revision(dep uuid.UUID, l level) string {
	if l.state == StepPercentage {
		return fmt.Sprintf("%s/%s-%d", dep, l.state, l.pct)
	}
	return fmt.Sprintf("%s/%s", dep, l.state)
}

// definition is the flagd flag definition for l: the variants on and off, a
// default, and targeting rules that open the flag to the audiences the level
// names. The audience is the internal rule, then the test pool's, as far as
// the level reaches and the config has them. A percentage serves the flag on
// to that share of everyone else, bucketed by the flag's key and the user's
// targeting key, so a user stays in or out as the share grows.
func (c Config) definition(l level, rev string) (map[string]any, error) {
	def := map[string]any{
		"state":          "ENABLED",
		"variants":       map[string]any{"on": true, "off": false},
		"defaultVariant": "off",
		"metadata":       map[string]any{metadataKey: rev},
	}
	var rules []json.RawMessage
	switch l.state {
	case StepInternal:
		rules = []json.RawMessage{c.Rules.Internal}
	case StepTestPool, StepPercentage:
		rules = []json.RawMessage{c.Rules.Internal, c.Rules.TestPool}
	}
	var audience []any
	for _, raw := range rules {
		if raw == nil {
			continue
		}
		rule, err := decodeAny(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: flagd rule: %w", drivers.ErrInvalidConfig, err)
		}
		audience = append(audience, rule)
	}
	var in any // who gets the flag on
	switch len(audience) {
	case 0:
	case 1:
		in = audience[0]
	default:
		in = map[string]any{"or": audience}
	}
	switch l.state {
	case stateOff:
	case StepFull:
		def["defaultVariant"] = "on"
	case StepInternal, StepTestPool:
		if in == nil {
			return nil, fmt.Errorf("%w: flagd: step %s has no rule to open the flag to", drivers.ErrInvalidConfig, l.state)
		}
		def["targeting"] = map[string]any{"if": []any{in, "on", "off"}}
	case StepPercentage:
		fractional := map[string]any{"fractional": []any{
			map[string]any{"cat": []any{map[string]any{"var": "$flagd.flagKey"}, map[string]any{"var": "targetingKey"}}},
			[]any{"on", l.pct},
			[]any{"off", 100 - l.pct},
		}}
		if in == nil {
			def["targeting"] = fractional
		} else {
			def["targeting"] = map[string]any{"if": []any{in, "on", fractional}}
		}
	}
	return def, nil
}

// decodeAny decodes JSON keeping numbers as written.
func decodeAny(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// revisionOf is the revision a flag definition carries, empty when it has
// none.
func revisionOf(def map[string]any) string {
	md, _ := def["metadata"].(map[string]any)
	rev, _ := md[metadataKey].(string)
	return rev
}
