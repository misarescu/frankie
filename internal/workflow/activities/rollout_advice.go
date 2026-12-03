package activities

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// RolloutAdviceTarget is the rollout step a release agent's advice session is
// about (D212): the flag, the progressive stage that rolls it out, and the
// step whose human gate waits for a person.
type RolloutAdviceTarget struct {
	Flag  string
	Stage string
	Step  config.RolloutStep
}

// AdviceStepID names an advice session's step in the release's run: one per
// flag and rollout step.
func AdviceStepID(t RolloutAdviceTarget) string {
	return ReleaseStepAdvice + "-" + t.Flag + "-" + t.Step.ID()
}

// RolloutAdvicePlan says whether a rollout step is advised by the release
// agent (D212), and if so the session to run.
type RolloutAdvicePlan struct {
	Advise  bool
	Request ReleaseAgentRequest `json:",omitzero"`
}

// PlanRolloutAdvice decides whether the release agent advises the rollout
// step whose human gate just opened (D212): when the project has the release
// agent on at the commit of the release that introduced the flag (the setting
// its notes session ran under, D129). The session runs in the repository of
// that release, as its notes session did.
func (a *Activities) PlanRolloutAdvice(ctx context.Context, s FlagStep) (RolloutAdvicePlan, error) {
	flagID, err := uuid.Parse(s.FlagID)
	if err != nil {
		return RolloutAdvicePlan{}, temporal.NewNonRetryableApplicationError("bad flag id", "input", err)
	}
	flag, err := a.Store.GetFlagByID(ctx, flagID)
	if err != nil {
		return RolloutAdvicePlan{}, err
	}
	if flag.ReleaseID == nil || !s.Step().Approval() {
		return RolloutAdvicePlan{}, nil
	}
	rel, err := a.Store.GetRelease(ctx, *flag.ReleaseID)
	if err != nil {
		return RolloutAdvicePlan{}, err
	}
	project, err := a.projectConfig(ctx, rel.Repo, rel.SHA)
	if err != nil {
		// A configuration that cannot be read is no reason to stop a rollout;
		// the release that ran at this commit read it.
		a.Log.Warn("rollout advice: reading the project's configuration failed", "release", rel.ID, "error", err)
		return RolloutAdvicePlan{}, nil
	}
	if !project.Release.Agent {
		return RolloutAdvicePlan{}, nil
	}
	repos, err := a.Store.ListProjectRepos(ctx, rel.ProjectID)
	if err != nil {
		return RolloutAdvicePlan{}, err
	}
	var branch string
	for _, r := range repos {
		if r.FullName == rel.Repo {
			branch = r.BaseBranch
		}
	}
	return RolloutAdvicePlan{Advise: true, Request: ReleaseAgentRequest{ReleaseID: rel.ID.String(), Repo: rel.Repo, SHA: rel.SHA, BaseBranch: branch,
		Step: ReleaseStepAdvice, Advice: &RolloutAdviceTarget{Flag: string(flag.Key), Stage: s.Stage.Name, Step: s.Step()}}}, nil
}

// adviceAttempt is the attempt number of an advice session's step: a step
// that was left open by an earlier try of the activity is the one to run
// again, else the next number, since a rollout that is resumed opens the same
// step's gate again.
func (a *Activities) adviceAttempt(ctx context.Context, runID uuid.UUID, stepID string) (int, error) {
	steps, err := a.Store.ListStepRuns(ctx, runID)
	if err != nil {
		return 0, err
	}
	attempt := 1
	for _, st := range steps {
		if st.StepID != stepID {
			continue
		}
		if !st.Status.Terminal() {
			return st.Attempt, nil
		}
		attempt = max(attempt, st.Attempt+1)
	}
	return attempt, nil
}

// adviceTask is the task of a rollout advice session: the step, and what to
// read and record (D212).
func adviceTask(rel domain.Release, repo, sha string, t RolloutAdviceTarget, issues []releaseIssue) string {
	var b strings.Builder
	state, pct := FlagStepState(t.Step)
	fmt.Fprintf(&b, "A person is about to decide whether flag `%s` goes to %s. Advise them: propose `advance` or `hold`.\n\n", t.Flag, flagStepWords(state, pct))
	fmt.Fprintf(&b, "- Flag: %s\n- Rollout stage: %s\n- Step: %s (the step the gate is at)\n- Who sees the flag after this step: %s\n",
		t.Flag, t.Stage, t.Step.ID(), describeFlagStep(t.Step))
	fmt.Fprintf(&b, "- Release: commit %s of %s\n\n", cmp.Or(sha, rel.SHA), cmp.Or(repo, rel.Repo))
	b.WriteString("Do this, in order:\n")
	b.WriteString("1. Call `flag_rollout_status` for the flag: where it stands and what happened at the earlier steps.\n")
	fmt.Fprintf(&b, "2. Call `stage_status` for the stage `%s`, and `release_status` for the release: the phase of each deployment, its message, and how its verifications ended (the failures, with their messages).\n", t.Stage)
	fmt.Fprintf(&b, "3. Call `propose_rollout_step` exactly once, with flag `%s`, step `%s`, decision `advance` or `hold`, and a short reason that cites what you read: the verification results, the stage's phase, any error or failing test. ", t.Flag, t.Step.ID())
	b.WriteString("Hold when a verification failed, the stage is not healthy or you could not read what you need; advance when what you read shows the flag is safe to show to these users. Do not guess: say what you could not read.\n\n")
	b.WriteString("The proposal is shown to the person on the gate; they decide, and may decide before you finish. You change nothing else.\n")
	if len(issues) > 0 {
		b.WriteString("\nThe release contains these issues, for context:\n")
		for _, ri := range issues {
			fmt.Fprintf(&b, "- %s (%s): %s\n", ri.issue.Key, ri.issue.Type, strings.TrimSpace(ri.issue.Title))
		}
	}
	return b.String()
}
