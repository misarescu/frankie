package activities

import (
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// QueueGatesOf are a definition's blocking command gates, which the merge
// queue re-runs on a commit its update changed (FR-MQ-2), and on a revert's
// (D228). A gate that must fail checked the bug before its fix; the queue
// checks the fixed change. primary, when set, is the repository whose queue
// alone runs a gate that belongs to the project (D184): the run's, when it
// spans several repositories.
func QueueGatesOf(w config.Workflow, primary string) []QueueGate {
	var gates []QueueGate
	for _, s := range w.Steps {
		g := s.Gate
		if g == nil || g.Type != domain.GateCommand || g.Policy == domain.GateAdvisory || g.Expect == config.ExpectFail {
			continue
		}
		qg := QueueGate{StepID: s.ID, Commands: g.Run, Timeout: time.Duration(g.Timeout)}
		if g.Suites != nil && len(g.Run) == 0 {
			// The queue does not run suites yet (M20): it re-runs what a gate
			// that lists no commands has always run.
			qg.Commands = DefaultGateCommands
		}
		if g.Repos == config.GateReposPrimary {
			qg.Repo = primary
		}
		gates = append(gates, qg)
	}
	return gates
}
