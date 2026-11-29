package activities

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

var testRolloutSteps = []config.RolloutStep{
	{Name: "internal"}, {Name: "test-pool", Gate: "none"}, {Name: "percentage", Percentage: 10}, {Name: "percentage", Percentage: 50}, {Name: "full"},
}

// M13, D161: a rollout resumes at the first step that puts the flag somewhere
// more exposed than it stands.
func TestNextFlagStep(t *testing.T) {
	tests := []struct {
		name  string
		state domain.RolloutState
		pct   int
		want  int
	}{
		{"off", domain.RolloutOff, 0, 0},
		{"internal", domain.RolloutInternal, 0, 1},
		{"test pool", domain.RolloutTestPool, 0, 2},
		{"10 percent", domain.RolloutPercentage, 10, 3},
		{"between two steps", domain.RolloutPercentage, 30, 3},
		{"50 percent", domain.RolloutPercentage, 50, 4},
		{"full", domain.RolloutFull, 0, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NextFlagStep(testRolloutSteps, tt.state, tt.pct); got != tt.want {
				t.Errorf("NextFlagStep(%s, %d) = %d, want %d", tt.state, tt.pct, got, tt.want)
			}
		})
	}
	// A rollout without an internal step starts a flag off at the test pool.
	if got := NextFlagStep(testRolloutSteps[1:], domain.RolloutInternal, 0); got != 0 {
		t.Errorf("a flag at internal on steps that start at the test pool = %d, want 0", got)
	}
	if got := NextFlagStep(nil, domain.RolloutOff, 0); got != 0 {
		t.Errorf("no steps = %d, want 0", got)
	}
}

func TestFlagStepStateAndID(t *testing.T) {
	tests := []struct {
		step  config.RolloutStep
		state domain.RolloutState
		pct   int
		id    string
	}{
		{config.RolloutStep{Name: "internal"}, domain.RolloutInternal, 0, "internal"},
		{config.RolloutStep{Name: "test-pool"}, domain.RolloutTestPool, 0, "test-pool"},
		{config.RolloutStep{Name: "percentage", Percentage: 25}, domain.RolloutPercentage, 25, "percentage-25"},
		{config.RolloutStep{Name: "full"}, domain.RolloutFull, 0, "full"},
	}
	for _, tt := range tests {
		state, pct := FlagStepState(tt.step)
		if state != tt.state || pct != tt.pct || flagStepID(tt.step) != tt.id {
			t.Errorf("%+v = %s, %d, %q; want %s, %d, %q", tt.step, state, pct, flagStepID(tt.step), tt.state, tt.pct, tt.id)
		}
	}
	if got := FlagRolloutWorkflowID("gc", "new-ui"); got != "flag/gc/new-ui" {
		t.Errorf("workflow ID = %q", got)
	}
}

// The stage JSON a flag keeps decodes to what the release snapshotted.
func TestFlagStage(t *testing.T) {
	raw, err := json.Marshal(ReleaseStage{Name: "rollout", Driver: "flagd", Progressive: true, Steps: testRolloutSteps})
	if err != nil {
		t.Fatal(err)
	}
	st, found, err := FlagStage(domain.Flag{Key: "x", Stage: raw})
	if err != nil || !found || st.Name != "rollout" || !st.Progressive || len(st.Steps) != 5 {
		t.Errorf("FlagStage = %+v, %v, %v", st, found, err)
	}
	if _, found, err := FlagStage(domain.Flag{Key: "x"}); found || err != nil {
		t.Errorf("FlagStage of a flag without a stage = %v, %v", found, err)
	}
	if _, _, err := FlagStage(domain.Flag{Key: "x", Stage: json.RawMessage(`[1]`)}); err == nil || !strings.Contains(err.Error(), "flag x") {
		t.Errorf("a stage that is not a stage decoded: %v", err)
	}
}

func TestDescribeFlagStep(t *testing.T) {
	for step, want := range map[config.RolloutStep]string{
		{Name: "internal"}:                   "the project's internal users",
		{Name: "test-pool"}:                  "the internal users and the test pool",
		{Name: "percentage", Percentage: 25}: "25% of all users, besides the internal users and the test pool",
		{Name: "full"}:                       "everyone",
	} {
		if got := describeFlagStep(step); got != want {
			t.Errorf("describeFlagStep(%+v) = %q, want %q", step, got, want)
		}
	}
}
