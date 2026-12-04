package activities

import (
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
	got := QueueGatesOf(w, "")
	if len(got) != 2 || got[0].StepID != "checks" || got[0].Timeout != time.Minute || got[0].Commands[0] != "mise run test" || got[1].StepID != "e2e" || got[1].Repo != "" {
		t.Fatalf("one repository: %+v", got)
	}
	if got := QueueGatesOf(w, "acme/web"); got[0].Repo != "" || got[1].Repo != "acme/web" {
		t.Fatalf("several repositories: %+v", got)
	}
}
