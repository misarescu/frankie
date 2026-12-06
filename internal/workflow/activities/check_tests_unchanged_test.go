package activities

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/domain"
)

// M21 (D271): a refactoring keeps the tests the base had. The control plane
// reads the provider's diff of the run: a deleted, renamed or rewritten test
// file fails the gate and goes back to the coder with the paths; new test files
// and tests appended to an existing file pass.
func TestCheckTestsUnchanged(t *testing.T) {
	tests := []struct {
		name   string
		files  []github.ChangedFile
		passed bool
		in     []string // what the feedback names
	}{
		{"source only", []github.ChangedFile{{Filename: "internal/search/rank.go", Status: "modified", Patch: "-a\n+b"}}, true, nil},
		{"a new test file", []github.ChangedFile{{Filename: "internal/search/rank_test.go", Status: "added", Patch: "+func TestRank(t *testing.T) {"}}, true, nil},
		{"a test appended", []github.ChangedFile{{Filename: "internal/search/rank_test.go", Status: "modified", Patch: "@@ -9,0 +10,2 @@\n+func TestMore(t *testing.T) {\n+}"}}, true, nil},
		{"a test rewritten", []github.ChangedFile{{Filename: "internal/search/rank_test.go", Status: "modified", Patch: "@@ -3 +3 @@\n-\twant := 1\n+\twant := 2"}},
			false, []string{"internal/search/rank_test.go (modified)", "git checkout base1 -- <file>"}},
		{"a test deleted", []github.ChangedFile{{Filename: "internal/search/rank_test.go", Status: "removed", Patch: "-x"}}, false, []string{"internal/search/rank_test.go (removed)"}},
		{"a test moved", []github.ChangedFile{{Filename: "internal/search/order_test.go", PreviousFilename: "internal/search/rank_test.go", Status: "renamed"}},
			false, []string{"internal/search/rank_test.go (renamed)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueActivityFixture(t)
			f.a.GitHub = provider(t, map[string][]github.ChangedFile{"base1...head1": tt.files}, nil)
			id := f.step(t, "tests-unchanged", domain.StepGate)
			req := TestsUnchangedRequest{RunID: f.run.RunID, StepRunID: id, BaseSHA: "base1", HeadSHA: "head1"}
			v, err := activityEnv(f.a).ExecuteActivity(f.a.CheckTestsUnchanged, f.in, req)
			if err != nil {
				t.Fatal(err)
			}
			var out GateOutcome
			_ = v.Get(&out)
			if out.Passed != tt.passed || out.Inconclusive {
				t.Fatalf("outcome = %+v", out)
			}
			for _, s := range tt.in {
				if !strings.Contains(out.Feedback, s) {
					t.Errorf("feedback lacks %q: %s", s, out.Feedback)
				}
			}
			results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
			if len(results) != 1 || results[0].Type != domain.GateTestsUnchanged {
				t.Fatalf("results = %+v", results)
			}
			var d domain.TestsUnchangedDetails
			_ = json.Unmarshal(results[0].Details, &d)
			if d.Passed() != tt.passed {
				t.Errorf("details = %+v", d)
			}
			// A retry of the finished step reports what was recorded.
			v, err = activityEnv(f.a).ExecuteActivity(f.a.CheckTestsUnchanged, f.in, req)
			if err != nil {
				t.Fatal(err)
			}
			var again GateOutcome
			_ = v.Get(&again)
			if again.Passed != out.Passed || again.Summary != out.Summary {
				t.Errorf("retry = %+v, first = %+v", again, out)
			}
		})
	}
}
