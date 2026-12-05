package domain

import "testing"

func TestCommandGateDetailsPassed(t *testing.T) {
	zero, one := 0, 1
	tests := []struct {
		name string
		d    CommandGateDetails
		want bool
	}{
		{"all exit 0", CommandGateDetails{Commands: []CommandResult{{ExitCode: &zero}, {ExitCode: &zero}}}, true},
		{"one fails", CommandGateDetails{Commands: []CommandResult{{ExitCode: &zero}, {ExitCode: &one}}}, false},
		{"one never ran", CommandGateDetails{Commands: []CommandResult{{ExitCode: &zero}, {}}}, false},
		{"no commands", CommandGateDetails{}, false},
		// M20 (D243): a gate whose every suite was skipped has nothing to fail.
		{"every suite skipped", CommandGateDetails{Suites: []SuiteResult{{Name: "a", Verdict: SuiteSkipped}, {Name: "b", Verdict: SuiteSkipped}}}, true},
		{"no commands, a suite that did not run", CommandGateDetails{Suites: []SuiteResult{{Name: "a", Verdict: SuiteSkipped}, {Name: "b", Verdict: SuiteNotRun}}}, false},
		{"every suite skipped but the gate could not run", CommandGateDetails{Error: "no image", Suites: []SuiteResult{{Name: "a", Verdict: SuiteSkipped}}}, false},
		{"every suite skipped, yet the gate expects failure", CommandGateDetails{ExpectFail: true, Suites: []SuiteResult{{Name: "a", Verdict: SuiteSkipped}}}, false},
		{"gate error", CommandGateDetails{Commands: []CommandResult{{ExitCode: &zero}}, Error: "clone failed"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.d.Passed(); got != tt.want {
				t.Errorf("Passed() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGateEnumsValid(t *testing.T) {
	if !GateCommand.Valid() || GateType("lint").Valid() {
		t.Error("GateType.Valid")
	}
	if !GateBlocking.Valid() || GatePolicy("maybe").Valid() {
		t.Error("GatePolicy.Valid")
	}
	if !GateFail.Valid() || GateVerdict("ok").Valid() {
		t.Error("GateVerdict.Valid")
	}
}

func TestAgentVerdictDetailsPassed(t *testing.T) {
	pass, fail := ReviewResult{Verdict: GatePass}, ReviewResult{Verdict: GateFail}
	broken := ReviewResult{Error: "no JSON in the final message"}
	tests := []struct {
		require      string
		reviews      []ReviewResult
		passed, inco bool
	}{
		{"all", []ReviewResult{pass, pass}, true, false},
		{"all", []ReviewResult{pass, fail}, false, false},
		{"any", []ReviewResult{fail, pass}, true, false},
		{"any", []ReviewResult{fail, fail}, false, false},
		{"majority", []ReviewResult{pass, pass, fail}, true, false},
		{"majority", []ReviewResult{pass, fail}, false, false},
		{"any", []ReviewResult{pass, broken}, false, true},
		{"all", nil, false, true},
	}
	for _, tt := range tests {
		d := AgentVerdictDetails{Require: tt.require, Reviews: tt.reviews}
		if d.Passed() != tt.passed || d.Inconclusive() != tt.inco {
			t.Errorf("%s %+v: passed %v inconclusive %v", tt.require, tt.reviews, d.Passed(), d.Inconclusive())
		}
	}
}

// M6 (D95): a gate that expects failure passes when a command ran and failed.
func TestCommandGateDetailsExpectFail(t *testing.T) {
	zero, one := 0, 1
	tests := []struct {
		name string
		d    CommandGateDetails
		want bool
	}{
		{"the test fails", CommandGateDetails{ExpectFail: true, Commands: []CommandResult{{Command: "mise run test", ExitCode: &one}}}, true},
		{"the test passes", CommandGateDetails{ExpectFail: true, Commands: []CommandResult{{Command: "mise run test", ExitCode: &zero}}}, false},
		{"the checkout failed", CommandGateDetails{ExpectFail: true, Error: "clone failed", Commands: []CommandResult{{Command: "mise run test"}}}, false},
		{"nothing ran", CommandGateDetails{ExpectFail: true, Commands: []CommandResult{{Command: "mise run test"}}}, false},
	}
	for _, tt := range tests {
		if got := tt.d.Passed(); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
	if !(PreserveDetails{Step: "reproduce", Files: []string{"a_test.go"}}).Passed() ||
		(PreserveDetails{Changed: []ChangedAgain{{File: "a_test.go", Status: "modified"}}}).Passed() || (PreserveDetails{Error: "x"}).Passed() {
		t.Error("preserve details")
	}
}
