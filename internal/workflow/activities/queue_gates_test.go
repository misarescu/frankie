package activities

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// FR-MQ-2, D184, D228: the queue re-runs a definition's blocking command
// gates, not the advisory ones, those that must fail or other kinds; a gate of
// the project runs in the primary's queue alone.
func TestQueueGatesOf(t *testing.T) {
	w := config.Workflow{Steps: []config.Step{
		{ID: "code", Agent: &config.Agent{}},
		{ID: "checks", Gate: &config.Gate{Type: domain.GateCommand, Run: []string{"mise run test"}, Timeout: config.Duration(time.Minute)}},
		{ID: "lint", Gate: &config.Gate{Type: domain.GateCommand, Policy: domain.GateAdvisory, Run: []string{"mise run lint"}}},
		{ID: "repro", Gate: &config.Gate{Type: domain.GateCommand, Expect: config.ExpectFail, Run: []string{"mise run test"}}},
		{ID: "review", Gate: &config.Gate{Type: domain.GateAgentVerdict}},
		{ID: "e2e", Gate: &config.Gate{Type: domain.GateCommand, Repos: config.GateReposPrimary, Run: []string{"mise run e2e"}}},
	}}
	got := QueueGatesOf(w, "", nil)
	if len(got) != 2 || got[0].StepID != "checks" || got[0].Timeout != time.Minute || got[0].Commands[0] != "mise run test" || got[1].StepID != "e2e" || got[1].Repo != "" {
		t.Fatalf("one repository: %+v", got)
	}
	if got := QueueGatesOf(w, "acme/web", nil); got[0].Repo != "" || got[1].Repo != "acme/web" {
		t.Fatalf("several repositories: %+v", got)
	}
}

// M20 (D244): a gate that selects suites hands the queue the queue-phase suites
// with where the run passed them: all by phase, those named or tagged that are
// in the phase otherwise, one for each repository, each once.
func TestQueueGatesOfSuites(t *testing.T) {
	suites := []config.Suite{
		{Name: "api", Run: []string{"go test"}, Tags: []string{"test"}, Timeout: config.Duration(5 * time.Minute), Services: []string{"postgres"}},
		{Name: "both", Run: []string{"t"}, Repos: []string{"acme/app", "acme/web"}},
		{Name: "e2e", Run: []string{"bru"}, Phases: []string{}},
		{Name: "only-run", Run: []string{"slow"}, Phases: []string{config.PhaseRun}},
		{Name: "queue-only", Run: []string{"q"}, Phases: []string{config.PhaseQueue}, Tags: []string{"test"}},
	}
	checked := CheckedSuites{}
	checked[checked.Key("checks", "api", "acme/app")] = "sha1"
	checked[checked.Key("checks", "both", "acme/web")] = "sha2"
	sel := &SuiteSelection{Suites: suites, Repo: "acme/app", Checked: checked}
	summary := func(g QueueGate) string {
		var out []string
		for _, s := range g.Suites {
			out = append(out, s.Name+"@"+s.Repo+"="+s.CheckedSHA)
		}
		return strings.Join(out, " ")
	}

	w := config.Workflow{Steps: []config.Step{
		{ID: "checks", Gate: &config.Gate{Type: domain.GateCommand, Suites: &config.SuiteSelector{Phase: config.PhaseRun}}},
		{ID: "again", Gate: &config.Gate{Type: domain.GateCommand, Suites: &config.SuiteSelector{Phase: config.PhaseRun}}},
		{ID: "slow", Gate: &config.Gate{Type: domain.GateCommand, Suites: &config.SuiteSelector{Names: []string{"only-run", "e2e"}}}},
		{ID: "repro", Gate: &config.Gate{Type: domain.GateCommand, Expect: config.ExpectFail, Suites: &config.SuiteSelector{Tags: []string{"test"}}}},
	}}
	got := QueueGatesOf(w, "", sel)
	if len(got) != 1 || got[0].StepID != "checks" || len(got[0].Commands) != 0 {
		t.Fatalf("gates = %+v: want the one gate that selects queue suites, none for those that repeat it, run only ones or must fail", got)
	}
	want := "api@acme/app=sha1 both@acme/app= both@acme/web=sha2 queue-only@acme/app="
	if summary(got[0]) != want {
		t.Errorf("suites = %s\nwant    %s", summary(got[0]), want)
	}
	if s := got[0].Suites[0]; s.Timeout != 5*time.Minute || !slices.Equal(s.Services, []string{"postgres"}) || !slices.Equal(s.Commands, []string{"go test"}) {
		t.Errorf("api = %+v", s)
	}

	byTag := config.Workflow{Steps: []config.Step{
		{ID: "checks", Gate: &config.Gate{Type: domain.GateCommand, Suites: &config.SuiteSelector{Tags: []string{"test"}}}},
	}}
	if got := QueueGatesOf(byTag, "", sel); len(got) != 1 || summary(got[0]) != "api@acme/app=sha1 queue-only@acme/app=" {
		t.Errorf("by tag = %+v", got)
	}
	// A revert has checked nothing.
	if got := QueueGatesOf(byTag, "", &SuiteSelection{Suites: suites, Repo: "acme/app"}); got[0].Suites[0].CheckedSHA != "" {
		t.Errorf("revert = %+v", got)
	}
	// A snapshot from before suites re-runs what such a gate has always run.
	if got := QueueGatesOf(byTag, "", nil); len(got) != 1 || len(got[0].Suites) != 0 || !slices.Equal(got[0].Commands, DefaultGateCommands) {
		t.Errorf("no suites = %+v", got)
	}
}
