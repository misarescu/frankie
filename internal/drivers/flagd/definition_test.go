package flagd

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
)

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// M13, D160: a flag's definition per rollout state.
func TestDefinition(t *testing.T) {
	cfg, err := parseConfig(json.RawMessage(goodConfig))
	if err != nil {
		t.Fatal(err)
	}
	const (
		internal = `{"in":[{"var":"email"},["a@example.com"]]}`
		pool     = `{"==":[{"var":"pool"},"beta"]}`
	)
	fractional := func(p, rest string) string {
		return `{"fractional":[{"cat":[{"var":"$flagd.flagKey"},{"var":"targetingKey"}]},["on",` + p + `],["off",` + rest + `]]}`
	}
	tests := []struct {
		name string
		l    level
		want string
	}{
		{"off", off, `{"defaultVariant":"off","metadata":{"frankieRevision":"r1"},"state":"ENABLED","variants":{"off":false,"on":true}}`},
		{"internal", level{state: StepInternal},
			`{"defaultVariant":"off","metadata":{"frankieRevision":"r1"},"state":"ENABLED","targeting":{"if":[` + internal + `,"on","off"]},"variants":{"off":false,"on":true}}`},
		{"test pool", level{state: StepTestPool},
			`{"defaultVariant":"off","metadata":{"frankieRevision":"r1"},"state":"ENABLED","targeting":{"if":[{"or":[` + internal + `,` + pool + `]},"on","off"]},"variants":{"off":false,"on":true}}`},
		{"percentage", level{state: StepPercentage, pct: 25},
			`{"defaultVariant":"off","metadata":{"frankieRevision":"r1"},"state":"ENABLED","targeting":{"if":[{"or":[` + internal + `,` + pool + `]},"on",` + fractional("25", "75") + `]},"variants":{"off":false,"on":true}}`},
		{"full", level{state: StepFull}, `{"defaultVariant":"on","metadata":{"frankieRevision":"r1"},"state":"ENABLED","variants":{"off":false,"on":true}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def, err := cfg.definition(tt.l, "r1")
			if err != nil {
				t.Fatal(err)
			}
			if got := marshal(t, def); got != tt.want {
				t.Errorf("definition =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}

	// Without rules a percentage buckets everyone, and a step with no rule has
	// nobody to open the flag to.
	bare, err := parseConfig(json.RawMessage(`{"repo":"o/r","path":"f.json","evaluateURL":"http://x"}`))
	if err != nil {
		t.Fatal(err)
	}
	def, err := bare.definition(level{state: StepPercentage, pct: 1}, "r1")
	if err != nil || marshal(t, def["targeting"]) != fractional("1", "99") {
		t.Errorf("percentage without rules = %s, %v", marshal(t, def["targeting"]), err)
	}
	if _, err := bare.definition(level{state: StepInternal}, "r1"); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("internal without the rule = %v, want ErrInvalidConfig", err)
	}
	// The internal step does not use the pool's rule in its place.
	poolOnly, err := parseConfig(json.RawMessage(`{"repo":"o/r","path":"f.json","evaluateURL":"http://x","rules":{"test-pool":` + pool + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := poolOnly.definition(level{state: StepInternal}, "r1"); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("internal with only the pool's rule = %v, want ErrInvalidConfig", err)
	}
}

func TestLevelOf(t *testing.T) {
	tests := []struct {
		step drivers.RolloutStep
		want level
		ok   bool
	}{
		{drivers.RolloutStep{Name: "internal"}, level{state: StepInternal}, true},
		{drivers.RolloutStep{Name: "test-pool"}, level{state: StepTestPool}, true},
		{drivers.RolloutStep{Name: "percentage", Percentage: 25}, level{state: StepPercentage, pct: 25}, true},
		{drivers.RolloutStep{Name: "full", Percentage: 100}, level{state: StepFull}, true},
		{drivers.RolloutStep{Name: "percentage"}, level{}, false},
		{drivers.RolloutStep{Name: "percentage", Percentage: 100}, level{}, false},
		{drivers.RolloutStep{Name: "half", Percentage: 50}, level{}, false},
		{drivers.RolloutStep{Name: "off"}, level{}, false},
	}
	for _, tt := range tests {
		got, err := levelOf(tt.step)
		if got != tt.want || (err == nil) != tt.ok {
			t.Errorf("levelOf(%+v) = %+v, %v; want %+v, ok %v", tt.step, got, err, tt.want, tt.ok)
		}
	}
}

func TestRevision(t *testing.T) {
	id := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	for l, want := range map[level]string{
		off:                              "11111111-2222-3333-4444-555555555555/off",
		{state: StepTestPool}:            "11111111-2222-3333-4444-555555555555/test-pool",
		{state: StepPercentage, pct: 25}: "11111111-2222-3333-4444-555555555555/percentage-25",
		{state: StepFull}:                "11111111-2222-3333-4444-555555555555/full",
		{state: StepInternal}:            "11111111-2222-3333-4444-555555555555/internal",
	} {
		if got := revision(id, l); got != want {
			t.Errorf("revision(%+v) = %q, want %q", l, got, want)
		}
	}
}
