package domain

import (
	"strings"
	"testing"
)

// M21 (D270): a triage result is one JSON object with a workflow and a reason.
func TestParseTriagePick(t *testing.T) {
	good, err := ParseTriagePick([]byte(`{"workflow":" refactor ","reason":" it restructures without changing behavior "}`))
	if err != nil || good.Workflow != "refactor" || good.Reason != "it restructures without changing behavior" {
		t.Fatalf("pick = %+v, %v", good, err)
	}
	for name, raw := range map[string]string{
		"not json":      "refactor",
		"no workflow":   `{"reason":"x"}`,
		"blank":         `{"workflow":" ","reason":"x"}`,
		"no reason":     `{"workflow":"feature"}`,
		"unknown field": `{"workflow":"feature","reason":"x","extra":1}`,
		"trailing data": `{"workflow":"feature","reason":"x"} {}`,
		"long reason":   `{"workflow":"feature","reason":"` + strings.Repeat("x", MaxTriageReason+1) + `"}`,
	} {
		if _, err := ParseTriagePick([]byte(raw)); err == nil {
			t.Errorf("%s: accepted %q", name, raw)
		}
	}
}

func TestTriageDecisionStates(t *testing.T) {
	for st, want := range map[TriageState]bool{
		TriageRunning: false, TriageAwaiting: false, TriagePicked: true, TriageConfirmed: true, TriageOverridden: true, TriageFailed: true, "": false,
	} {
		if got := st.Decided(); got != want {
			t.Errorf("%q.Decided() = %v, want %v", st, got, want)
		}
	}
	d := TriageDecision{Candidates: []TriageCandidate{{Name: "feature"}, {Name: "refactor"}}}
	if !d.IsCandidate("refactor") || d.IsCandidate("perf") || d.IsCandidate("") {
		t.Errorf("IsCandidate over %+v", d.Candidates)
	}
}
