package activities

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// M20 (D243): each verdict is the commit status branch protection can require.
func TestSuiteState(t *testing.T) {
	for _, tt := range []struct {
		in    domain.SuiteResult
		state domain.CheckState
		desc  string
	}{
		{domain.SuiteResult{Name: "a"}, domain.CheckPending, "running"},
		{domain.SuiteResult{Name: "a", Verdict: domain.SuitePassed}, domain.CheckSuccess, "passed"},
		{domain.SuiteResult{Name: "a", Verdict: domain.SuiteSkipped, Reason: SkipNoMatchingPaths}, domain.CheckSuccess, "skipped: no matching paths"},
		{domain.SuiteResult{Name: "a", Verdict: domain.SuiteFailed, Reason: "go test exited 1"}, domain.CheckFailure, "failed: go test exited 1"},
		{domain.SuiteResult{Name: "a", Verdict: domain.SuiteNotRun, Reason: "checkout failed"}, domain.CheckFailure, "not run: checkout failed"},
	} {
		if state, desc := suiteState(tt.in); state != tt.state || desc != tt.desc {
			t.Errorf("%+v: %s %q, want %s %q", tt.in, state, desc, tt.state, tt.desc)
		}
	}
	_, desc := suiteState(domain.SuiteResult{Name: "a", Verdict: domain.SuiteFailed, Reason: strings.Repeat("é", 200)})
	if len(desc) > maxStatusDescription || !strings.HasSuffix(desc, "...") {
		t.Errorf("a long reason is cut to what the host accepts: %d bytes %q", len(desc), desc)
	}
}

func TestSetSuiteStatuses(t *testing.T) {
	suites := []domain.SuiteResult{{Name: "lint", Verdict: domain.SuiteFailed, Reason: "x"}, {Name: "web:e2e", Verdict: domain.SuitePassed}}

	t.Run("one status per suite on the commit, linking to the run", func(t *testing.T) {
		spy := &spyProvider{}
		a := &Activities{GitHub: spy, Log: quietLog(), PublicURL: "https://frankie.example/"}
		a.setSuiteStatuses(t.Context(), "o/r", "abc", "run-1", suites)
		want := []statusCall{
			{"o/r", "abc", "frankie/lint", domain.CheckFailure, "failed: x", "https://frankie.example/runs/run-1"},
			{"o/r", "abc", "frankie/web:e2e", domain.CheckSuccess, "passed", "https://frankie.example/runs/run-1"},
		}
		if !slices.Equal(spy.statuses, want) {
			t.Errorf("statuses = %+v", spy.statuses)
		}
	})

	t.Run("a provider without statuses is not asked again", func(t *testing.T) {
		spy := &spyProvider{statusErr: domain.ErrProviderUnsupported}
		a := &Activities{GitHub: spy, Log: quietLog()}
		a.setSuiteStatuses(t.Context(), "o/r", "abc", "run-1", suites)
		if len(spy.statuses) != 1 {
			t.Errorf("statuses = %+v, want the one that told it so", spy.statuses)
		}
	})

	t.Run("an error is logged and the others still go out", func(t *testing.T) {
		spy := &spyProvider{statusErr: errors.New("502")}
		a := &Activities{GitHub: spy, Log: quietLog()}
		a.setSuiteStatuses(t.Context(), "o/r", "abc", "run-1", suites)
		if len(spy.statuses) != 2 {
			t.Errorf("statuses = %+v", spy.statuses)
		}
	})
}
