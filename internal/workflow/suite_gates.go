package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// suiteRuns resolves a command gate that selects named suites (M20, D243): the
// snapshot's suites it selects, in the repositories each runs in, with those
// the change's paths do not call for marked skipped. repos are the repositories
// the gate checks, nil for a run in one repository.
//
// It returns nil, "" for a gate that lists commands, and for a snapshot taken
// before suites existed, which runs the commands every gate ran then. A
// non-empty reason fails the run: the gate selects what the snapshot lacks.
func (it *interpreter) suiteRuns(ctx workflow.Context, g *config.Gate, repos []activities.GateRepo) ([]activities.SuiteRun, string) {
	snap := it.in.Snapshot
	if g.Suites == nil || snap.Suites == nil || workflow.GetVersion(ctx, "suite-gates", workflow.DefaultVersion, 1) < 1 {
		return nil, ""
	}
	selected, missing := config.SelectSuites(snap.Suites, *g.Suites)
	switch {
	case len(missing) > 0:
		return nil, fmt.Sprintf("the gate selects suites the project does not have: %s", strings.Join(missing, ", "))
	case len(selected) == 0:
		return nil, "the gate selects no suite: the project has none that match"
	}

	// What each repository the gate checks has changed, and the suites that run in it.
	var scopes []activities.SuiteFilterRepo
	if repos == nil {
		scopes = []activities.SuiteFilterRepo{{Repo: it.in.Issue.Repo, BaseSHA: cmp.Or(snap.BaseSHA, it.in.Issue.BaseBranch), HeadSHA: it.session.CommitSHA}}
	}
	for _, gr := range repos {
		scope := activities.SuiteFilterRepo{Repo: gr.Repo, HeadSHA: gr.CommitSHA, BaseSHA: gr.BaseBranch}
		for _, r := range it.repos {
			if r.ref.FullName == gr.Repo {
				scope.BaseSHA = cmp.Or(r.baseSHA, r.ref.BaseBranch)
			}
		}
		scopes = append(scopes, scope)
	}
	for _, s := range selected {
		for i := range scopes {
			if suiteRunsIn(s, scopes[i].Repo, it.in.Issue.Repo) {
				scopes[i].Suites = append(scopes[i].Suites, s)
			}
		}
	}

	var resolved []activities.SuiteRun
	if slices.ContainsFunc(scopes, func(sc activities.SuiteFilterRepo) bool { return len(sc.Suites) > 0 }) {
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.FilterSuites,
			activities.SuiteFilterRequest{Repos: scopes}).Get(ctx, &resolved); err != nil {
			return nil, "choosing the suites to run failed: " + err.Error()
		}
	}

	// In the order the gate selected them; a suite no checked repository runs is skipped.
	var out []activities.SuiteRun
	for _, s := range selected {
		before := len(out)
		for _, r := range resolved {
			if r.Name == s.Name {
				out = append(out, r)
			}
		}
		if len(out) == before {
			repo := it.in.Issue.Repo
			if len(s.Repos) > 0 {
				repo = s.Repos[0]
			}
			out = append(out, activities.SuiteRun{Name: s.Name, Repo: repo, Commands: s.Run, Skip: activities.SkipUnchangedRepos})
		}
	}
	return out, ""
}

// suiteRunsIn reports whether suite s runs in repo: one of the repositories it
// names, or the run's own (the primary, for a run across several) when it
// names none.
func suiteRunsIn(s config.Suite, repo, primary string) bool {
	if len(s.Repos) == 0 {
		return repo == primary
	}
	return slices.Contains(s.Repos, repo)
}
