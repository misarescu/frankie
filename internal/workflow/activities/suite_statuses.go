package activities

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// maxStatusDescription is what the git hosts accept of a commit status's
// description (GitHub: 140 characters).
const maxStatusDescription = 140

// suiteStatusTimeout bounds one status write: a gate never waits on the host.
const suiteStatusTimeout = 20 * time.Second

// setSuiteStatuses sets a `frankie/<suite>` commit status on sha for each of
// suites (M20, D243), so branch protection can require a suite and the change
// request shows each one. Best effort: a provider that cannot, or an error, is
// logged and never fails the gate. The status links to the run's page when the
// web UI's address is known.
func (a *Activities) setSuiteStatuses(ctx context.Context, repo, sha, runID string, suites []domain.SuiteResult) {
	target := ""
	if base := strings.TrimRight(a.PublicURL, "/"); base != "" && runID != "" {
		target = base + "/runs/" + runID
	}
	for _, s := range suites {
		state, desc := suiteState(s)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), suiteStatusTimeout)
		err := a.GitHub.SetCommitStatus(ctx, repo, sha, domain.SuiteStatusContext(s.Name), state, desc, target)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, domain.ErrProviderUnsupported):
			a.Log.Debug("the git provider has no commit statuses", "repo", repo)
			return
		default:
			a.Log.Warn("setting a suite's commit status failed", "repo", repo, "suite", s.Name, "error", err)
		}
	}
}

// pendingSuites are suites as they stand when the gate's pod starts.
func pendingSuites(suites []SuiteRun) []domain.SuiteResult {
	out := make([]domain.SuiteResult, 0, len(suites))
	for _, s := range suites {
		out = append(out, domain.SuiteResult{Name: s.Name, Verdict: ""})
	}
	return out
}

// suiteState is the commit status a suite's verdict stands for. A suite with no
// verdict yet is pending; one that did not run is a failure, since nothing
// vouches for the commit.
func suiteState(s domain.SuiteResult) (domain.CheckState, string) {
	var state domain.CheckState
	var desc string
	switch s.Verdict {
	case domain.SuitePassed:
		state, desc = domain.CheckSuccess, "passed"
	case domain.SuiteSkipped:
		state, desc = domain.CheckSuccess, "skipped: "+s.Reason
	case domain.SuiteFailed:
		state, desc = domain.CheckFailure, "failed: "+s.Reason
	case domain.SuiteNotRun:
		state, desc = domain.CheckFailure, "not run: "+s.Reason
	default:
		state, desc = domain.CheckPending, "running"
	}
	if len(desc) > maxStatusDescription {
		desc = strings.ToValidUTF8(desc[:maxStatusDescription-3], "") + "..."
	}
	return state, desc
}
