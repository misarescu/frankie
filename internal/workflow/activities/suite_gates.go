package activities

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// Why a suite a gate selected did not run.
const (
	// SkipNoMatchingPaths: the change touched none of the suite's paths.
	SkipNoMatchingPaths = "no matching paths"
	// SkipUnchangedRepos: the repositories the suite runs in have no change
	// this gate checks.
	SkipUnchangedRepos = "no change in its repositories"
)

// SuiteRun is one suite a command gate runs in one repository (M20, D243), as
// the interpreter resolved it from the snapshot's suites and the activity
// filtered it by the change's paths. Its JSON form is part of workflow
// histories.
type SuiteRun struct {
	Name string
	// Repo is the repository the suite runs in. A suite that runs in several
	// has one SuiteRun for each.
	Repo     string
	Commands []string
	// Timeout is the suite's own bound; 0 has the gate's.
	Timeout time.Duration `json:",omitempty"`
	// Services are the names of the project's services the suite's pod runs;
	// nil is all of them, empty none.
	Services []string
	// Skip is why the gate does not run the suite; empty when it does. A
	// skipped suite is still recorded and gets its commit status.
	Skip string `json:",omitempty"`
}

// SuiteFilterRequest asks which of the selected suites a change calls for.
type SuiteFilterRequest struct {
	Repos []SuiteFilterRepo
}

// SuiteFilterRepo is the change to one repository and the suites selected to
// run in it.
type SuiteFilterRepo struct {
	Repo string
	// BaseSHA is where the run started in the repository (a ref the provider
	// can compare); HeadSHA the commit the gate checks.
	BaseSHA string
	HeadSHA string
	Suites  []config.Suite
}

// FilterSuites turns the suites selected for each repository into runs,
// skipping those whose paths the change from base to head did not touch
// (D215). It fails open: a diff the provider could not list in full, or could
// not list at all, runs every suite, which is only slower, never wrong.
func (a *Activities) FilterSuites(ctx context.Context, req SuiteFilterRequest) ([]SuiteRun, error) {
	var out []SuiteRun
	for _, r := range req.Repos {
		var changed []string
		known := false // the change's paths are complete in changed
		if slices.ContainsFunc(r.Suites, func(s config.Suite) bool { return len(s.Paths) > 0 }) {
			_, paths, incomplete, err := a.changedFiles(ctx, r.Repo, r.BaseSHA, r.HeadSHA)
			switch {
			case err != nil:
				a.Log.Warn("listing the change for the suites' paths failed; running every suite", "repo", r.Repo, "error", err)
			case incomplete != "":
				a.Log.Info("the change is too large to list; running every suite", "repo", r.Repo)
			default:
				changed, known = paths, true
			}
		}
		for _, s := range r.Suites {
			run := SuiteRun{Name: s.Name, Repo: r.Repo, Commands: s.Run, Timeout: time.Duration(s.Timeout), Services: s.Services}
			if known && !config.MatchPaths(s, changed) {
				run.Skip = SkipNoMatchingPaths
			}
			out = append(out, run)
		}
	}
	return out, nil
}

// suitesIn are the suites to run in repo: those not skipped, in order.
func suitesIn(suites []SuiteRun, repo string) []SuiteRun {
	var out []SuiteRun
	for _, s := range suites {
		if s.Repo == repo && s.Skip == "" {
			out = append(out, s)
		}
	}
	return out
}

// suiteCommands are the commands of suites in order, and the suite each belongs to.
func suiteCommands(suites []SuiteRun) (commands, owners []string) {
	for _, s := range suites {
		for _, c := range s.Commands {
			commands, owners = append(commands, c), append(owners, s.Name)
		}
	}
	return commands, owners
}

// SuiteDeadline is the time a pod running suites gets: their timeouts summed
// when every one sets its own, else 0, which leaves the gate's.
func SuiteDeadline(suites []SuiteRun) time.Duration {
	var sum time.Duration
	for _, s := range suites {
		if s.Skip != "" {
			continue
		}
		if s.Timeout <= 0 {
			return 0
		}
		sum += s.Timeout
	}
	return sum
}

// suiteServices are the names of the services a pod running suites needs: all
// when a suite wants all (nil), else the union of what they name. all is true
// when no restriction applies.
func suiteServices(suites []SuiteRun) (names []string, all bool) {
	for _, s := range suites {
		if s.Services == nil {
			return nil, true
		}
		for _, n := range s.Services {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	return names, false
}

// suiteResults are the verdicts of a gate's suites, one for each name over every
// repository the suite ran in: failed over not-run over passed over skipped.
func suiteResults(suites []SuiteRun, d domain.CommandGateDetails) []domain.SuiteResult {
	var out []domain.SuiteResult
	at := map[string]int{}
	for _, s := range suites {
		r := suiteVerdict(s, d)
		i, seen := at[s.Name]
		if !seen {
			at[s.Name] = len(out)
			out = append(out, r)
		} else if rank(r.Verdict) > rank(out[i].Verdict) {
			out[i] = r
		}
	}
	return out
}

func rank(v domain.SuiteVerdict) int {
	switch v {
	case domain.SuiteFailed:
		return 3
	case domain.SuiteNotRun:
		return 2
	case domain.SuitePassed:
		return 1
	}
	return 0
}

// suiteVerdict is how one suite fared in one repository, from the commands the
// gate recorded for it. The exit codes decide, as for any command gate.
func suiteVerdict(s SuiteRun, d domain.CommandGateDetails) domain.SuiteResult {
	if s.Skip != "" {
		return domain.SuiteResult{Name: s.Name, Verdict: domain.SuiteSkipped, Reason: s.Skip}
	}
	var notRun *domain.CommandResult
	ran := 0
	for _, c := range d.Commands {
		if c.Suite != s.Name || (c.Repo != "" && c.Repo != s.Repo) {
			continue
		}
		ran++
		switch {
		case c.ExitCode != nil && *c.ExitCode != 0:
			return domain.SuiteResult{Name: s.Name, Verdict: domain.SuiteFailed, Reason: inRepo(c.Repo, fmt.Sprintf("%s exited %d", c.Command, *c.ExitCode))}
		case c.ExitCode == nil && notRun == nil:
			notRun = &c
		}
	}
	switch {
	case ran == 0:
		return domain.SuiteResult{Name: s.Name, Verdict: domain.SuiteNotRun, Reason: whyNotRun(s.Repo, d.Error)}
	case notRun != nil:
		return domain.SuiteResult{Name: s.Name, Verdict: domain.SuiteNotRun, Reason: inRepo(notRun.Repo, notRun.Command+" did not run")}
	}
	return domain.SuiteResult{Name: s.Name, Verdict: domain.SuitePassed}
}

// whyNotRun is the line of a gate's error that explains why repo's suites did
// not run.
func whyNotRun(repo, gateError string) string {
	if gateError == "" {
		return "the gate did not run it"
	}
	lines := strings.Split(gateError, "\n")
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, repo+": "); ok {
			return rest
		}
	}
	return lines[0]
}
