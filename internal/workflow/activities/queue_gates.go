package activities

import (
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// CheckedSuites records where a run's command gates passed each suite (M20,
// D244): the head of the repository the suite passed at, by gate step, suite
// and repository. A suite a gate skipped, or that did not pass, has no entry.
type CheckedSuites map[string]string

// Key is the entry of one suite of one gate in one repository.
func (c CheckedSuites) Key(step, suite, repo string) string {
	return step + "\x00" + suite + "\x00" + repo
}

// SuiteSelection is what QueueGatesOf needs to hand the queue suites instead of
// commands (M20, D244).
type SuiteSelection struct {
	// Suites are the run's suites, from its snapshot.
	Suites []config.Suite
	// Repo is the repository a suite that names none runs in: the project's
	// primary.
	Repo string
	// Checked is where the run's gates passed them; nil for a revert, which
	// nothing of Frankie's has checked.
	Checked CheckedSuites
}

// QueueGatesOf are a definition's blocking command gates, which the merge
// queue re-runs on a commit its update changed (FR-MQ-2), and on a revert's
// (D228). A gate that must fail checked the bug before its fix; the queue
// checks the fixed change. primary, when set, is the repository whose queue
// alone runs a gate that belongs to the project (D184): the run's, when it
// spans several repositories.
//
// A gate that selects suites (M20, D243) hands the queue the suites in the
// queue phase instead of commands (D244): all of them when the gate selects by
// phase, else those it names or tags that are in the queue phase. sel is nil
// for a snapshot taken before suites, whose gate then re-runs what a gate that
// lists no commands has always run.
func QueueGatesOf(w config.Workflow, primary string, sel *SuiteSelection) []QueueGate {
	var gates []QueueGate
	given := map[string]bool{} // a suite is checked once, by the first gate that selects it
	for _, s := range w.Steps {
		g := s.Gate
		if g == nil || g.Type != domain.GateCommand || g.Policy == domain.GateAdvisory || g.Expect == config.ExpectFail {
			continue
		}
		qg := QueueGate{StepID: s.ID, Commands: g.Run, Timeout: time.Duration(g.Timeout)}
		if g.Suites != nil && len(g.Run) == 0 {
			if sel == nil {
				qg.Commands = DefaultGateCommands
			} else if qg.Suites = queueSuites(s.ID, *g.Suites, sel, given); len(qg.Suites) == 0 {
				continue // none of what the gate selects is for the queue
			}
		}
		if g.Repos == config.GateReposPrimary {
			qg.Repo = primary
		}
		gates = append(gates, qg)
	}
	return gates
}

// queueSuites are the queue-phase suites a gate selecting by sel hands the
// queue, one for each repository the suite runs in.
func queueSuites(step string, sel config.SuiteSelector, from *SuiteSelection, given map[string]bool) []QueueSuite {
	if sel.Phase != "" {
		sel = config.SuiteSelector{Phase: config.PhaseQueue} // the queue's phase, whichever the run's gate is for
	}
	selected, _ := config.SelectSuites(from.Suites, sel)
	var out []QueueSuite
	for _, s := range selected {
		if !s.InPhase(config.PhaseQueue) {
			continue
		}
		repos := s.Repos
		if len(repos) == 0 {
			repos = []string{from.Repo}
		}
		for _, repo := range repos {
			key := s.Name + "\x00" + repo
			if given[key] {
				continue
			}
			given[key] = true
			out = append(out, QueueSuite{
				SuiteRun:   SuiteRun{Name: s.Name, Repo: repo, Commands: s.Run, Timeout: time.Duration(s.Timeout), Services: s.Services},
				CheckedSHA: from.Checked[from.Checked.Key(step, s.Name, repo)],
			})
		}
	}
	return out
}
