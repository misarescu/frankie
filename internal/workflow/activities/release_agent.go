package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/roles"
)

// The release agent's steps (D129): notes while the release deploys, the
// analysis of a failed verification, and the advice on a rollout step (D212).
const (
	ReleaseStepNotes    = "notes"
	ReleaseStepAnalysis = "analysis"
	ReleaseStepAdvice   = "advice"
)

// releaseAgentRole is the role the release agent's sessions run.
const releaseAgentRole = "release-agent"

// releaseSessionTimeout bounds one release agent session.
const releaseSessionTimeout = 20 * time.Minute

// ReleaseAgentRequest asks for one session of a release's agent (D129).
type ReleaseAgentRequest struct {
	ReleaseID  string
	Repo       string
	SHA        string
	BaseBranch string
	Step       string // ReleaseStepNotes, ReleaseStepAnalysis or ReleaseStepAdvice
	// Failure is the failed verification an analysis reads.
	Failure *ReleaseFailureReport `json:",omitempty"`
	// Advice is the rollout step an advice session is about (D212).
	Advice *RolloutAdviceTarget `json:",omitempty"`
}

// ReleaseSession is a release agent session ready to run with the agent step
// Activities (EnsureStepImage, LaunchAgentPod, RunAgentSession,
// DeleteAgentPod): the release dressed as the issue-shaped input they take,
// and the step of the release's run.
type ReleaseSession struct {
	Issue IssueRunInput
	Run   StartRunResult
}

// PrepareReleaseSession records the session's step on the release's run,
// creating the run on its first session, and returns what the session runs:
// the release-agent role as the repo has it at the release commit (its
// .factory/roles/, else the built-in), with the step's output contract, and
// the task naming the release, the version it builds on and its issues.
func (a *Activities) PrepareReleaseSession(ctx context.Context, req ReleaseAgentRequest) (ReleaseSession, error) {
	relID, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return ReleaseSession{}, temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	contract := map[string]string{ReleaseStepNotes: config.ContractReleaseNotes, ReleaseStepAnalysis: config.ContractReleaseAnalysis,
		ReleaseStepAdvice: config.ContractRolloutAdvice}[req.Step]
	if contract == "" || (req.Step == ReleaseStepAnalysis && req.Failure == nil) || (req.Step == ReleaseStepAdvice && req.Advice == nil) {
		return ReleaseSession{}, temporal.NewNonRetryableApplicationError("unknown release agent step "+req.Step, "input", nil)
	}
	rel, err := a.Store.GetRelease(ctx, relID)
	if err != nil {
		return ReleaseSession{}, err
	}
	role, err := snapshot.RoleAt(ctx, a.GitHub, req.Repo, req.SHA, releaseAgentRole)
	if errors.Is(err, snapshot.ErrInvalid) {
		return ReleaseSession{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	if err != nil {
		return ReleaseSession{}, err
	}
	system, err := roles.WithContract(role.SystemPrompt, contract)
	if err != nil {
		return ReleaseSession{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	// The session's image build is shared with the verification's (D78), so
	// it needs the project's egress hosts too (D80, D140).
	project, err := a.projectConfig(ctx, req.Repo, req.SHA)
	if errors.Is(err, errInvalidProjectConfig) {
		return ReleaseSession{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	if err != nil {
		return ReleaseSession{}, err
	}
	issues, err := a.releaseIssues(ctx, rel)
	if err != nil {
		return ReleaseSession{}, err
	}
	var task string
	switch req.Step {
	case ReleaseStepNotes:
		prev, err := a.previousVersion(ctx, rel, req.Repo)
		if err != nil {
			return ReleaseSession{}, err
		}
		task = notesTask(rel, req.Repo, req.SHA, prev, issuesIn(rel, issues, req.Repo))
	case ReleaseStepAnalysis:
		task = analysisTask(rel, req.Repo, req.SHA, *req.Failure, issues)
	default:
		task = adviceTask(rel, req.Repo, req.SHA, *req.Advice, issues)
	}

	run, err := a.releaseRun(ctx, rel)
	if err != nil {
		return ReleaseSession{}, err
	}
	stepID := releaseStepID(rel, req.Step, req.Repo)
	attempt := 1
	if req.Step == ReleaseStepAdvice {
		// A rollout step has an advice session each time it opens a gate,
		// which a resumed rollout does again.
		stepID = AdviceStepID(*req.Advice)
		if attempt, err = a.adviceAttempt(ctx, run.ID, stepID); err != nil {
			return ReleaseSession{}, err
		}
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: stepID, Attempt: attempt, Kind: domain.StepAgent})
	if err != nil {
		return ReleaseSession{}, err
	}
	key := "release-" + short(req.SHA)
	return ReleaseSession{
		Issue: IssueRunInput{IssueKey: key, Title: "Release " + short(rel.SHA), Spec: task, Repo: req.Repo, BaseBranch: req.BaseBranch,
			EgressAllow: project.Egress.Allow},
		Run: StartRunResult{RunID: run.ID.String(), StepRunID: step.ID.String(), Branch: "agent/" + key + "/" + stepID, ReleaseID: rel.ID.String(),
			Step: &AgentStep{StepID: stepID, Role: role.Name, RoleVersion: role.Version, SystemPrompt: system,
				Model: config.GatewayModel(role.DefaultModel), BudgetUSD: a.Release.agentBudget(), Timeout: releaseSessionTimeout,
				Inputs: []string{"spec"}, AllowedTools: role.AllowedTools, Contract: contract, FactoryDriver: role.FactoryDriver}},
	}, nil
}

// releaseStepID names a release agent session's step in the release's run: the
// step itself for the release's primary repository, and the step with the
// repository for another, since a release has a session for each repository it
// versions (D186).
func releaseStepID(rel domain.Release, step, repo string) string {
	if repo == "" || repo == rel.Repo {
		return step
	}
	return step + "-" + strings.ReplaceAll(repo, "/", "-")
}

// releaseRun is the release's run, created with its first session (D129). It
// belongs to the release's workflow, the primary's.
func (a *Activities) releaseRun(ctx context.Context, rel domain.Release) (domain.Run, error) {
	run, err := a.Store.ReleaseRun(ctx, store.NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`),
		WorkflowVersion: releaseAgentRole, TemporalWorkflowID: ReleaseWorkflowID(rel.Repo)})
	if err != nil {
		return domain.Run{}, err
	}
	if run.Status == domain.ExecPending {
		if run, err = a.Store.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
			return domain.Run{}, err
		}
	}
	return run, nil
}

// FinishReleaseRun ends the release's run, if it has one: succeeded when
// every session succeeded.
func (a *Activities) FinishReleaseRun(ctx context.Context, releaseID string) error {
	relID, err := uuid.Parse(releaseID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	runs, err := a.Store.ListReleaseRuns(ctx, relID)
	if err != nil || len(runs) == 0 || runs[0].Status != domain.ExecRunning {
		return err
	}
	steps, err := a.Store.ListStepRuns(ctx, runs[0].ID)
	if err != nil {
		return err
	}
	status := domain.ExecSucceeded
	for _, s := range steps {
		// A rollout step's advice session outlives the release, or ends with its
		// gate, and is no part of what the release prepared (D212).
		if s.Status != domain.ExecSucceeded && !strings.HasPrefix(s.StepID, ReleaseStepAdvice+"-") {
			status = domain.ExecFailed
		}
	}
	_, err = a.Store.TransitionRun(ctx, runs[0].ID, domain.ExecRunning, status)
	return err
}

// releaseIssue is an issue of a release as the agent reads it.
type releaseIssue struct {
	issue domain.Issue
	// changes are its merged change requests in the release's repositories, one
	// per repository, in the project's order (D180).
	changes []domain.ChangeRequest
}

func (a *Activities) releaseIssues(ctx context.Context, rel domain.Release) ([]releaseIssue, error) {
	out := make([]releaseIssue, 0, len(rel.IssueIDs))
	for _, id := range rel.IssueIDs {
		is, err := a.Store.GetIssue(ctx, id)
		if err != nil {
			return nil, err
		}
		crs, err := a.Store.ListChangeRequestsForIssue(ctx, id)
		if err != nil {
			return nil, err
		}
		ri := releaseIssue{issue: is}
		for _, c := range rel.Commits {
			// The last merged change request of the repository, as before D180.
			var last *domain.ChangeRequest
			for i := range crs {
				if crs[i].Repo == c.Repo && crs[i].Status == "merged" {
					last = &crs[i]
				}
			}
			if last != nil {
				ri.changes = append(ri.changes, *last)
			}
		}
		out = append(out, ri)
	}
	return out, nil
}

// previousVersion is the newest version a release of the repo got: its version
// and the commit it names. Nil means none.
type previousVersion struct {
	version domain.Version
	sha     string
}

func (a *Activities) previousVersion(ctx context.Context, rel domain.Release, repo string) (*previousVersion, error) {
	v, sha, ok, err := a.Store.LatestRepoVersion(ctx, rel.ProjectID, cmp.Or(repo, rel.Repo), rel.ID)
	if err != nil || !ok {
		return nil, err
	}
	return &previousVersion{version: v, sha: sha}, nil
}

// issuesIn are the issues of a release that changed repo, each with its change
// request there (D186). A release of one repository has them all.
func issuesIn(rel domain.Release, issues []releaseIssue, repo string) []releaseIssue {
	if len(rel.Commits) < 2 {
		return issues
	}
	var out []releaseIssue
	for _, ri := range issues {
		var in []domain.ChangeRequest
		for _, ch := range ri.changes {
			if ch.Repo == repo {
				in = append(in, ch)
			}
		}
		if len(in) > 0 {
			out = append(out, releaseIssue{issue: ri.issue, changes: in})
		}
	}
	return out
}

// maxTaskSpec bounds each issue's spec in a release agent's task.
const maxTaskSpec = 1500

func writeReleaseIssues(b *strings.Builder, issues []releaseIssue) {
	if len(issues) == 0 {
		b.WriteString("\nThe release contains no issue Frankie merged; describe what changed from the commits.\n")
		return
	}
	b.WriteString("\nThe release contains these issues, in the order they merged:\n")
	for _, ri := range issues {
		is := ri.issue
		fmt.Fprintf(b, "\n### %s (%s): %s\n", is.Key, is.Type, strings.TrimSpace(is.Title))
		for _, ch := range ri.changes {
			if ch.ProviderRef == "" {
				continue
			}
			fmt.Fprintf(b, "Change request: %s", ch.ProviderRef)
			if ch.MergeSHA != "" {
				fmt.Fprintf(b, ", merged as %s (`git show %s`)", ch.MergeSHA, ch.MergeSHA)
			}
			b.WriteString("\n")
		}
		if spec := strings.TrimSpace(is.Spec); spec != "" {
			if len(spec) > maxTaskSpec {
				spec = clipText(spec, maxTaskSpec) + " [...]"
			}
			fmt.Fprintf(b, "\n%s\n", spec)
		}
	}
}

// writeReleaseCommits names the commit of each repository a release of several
// records (D180). The session works in repo, whose commit it is about; the
// others are the context of issues that changed more than one.
func writeReleaseCommits(b *strings.Builder, rel domain.Release, repo string) {
	if len(rel.Commits) < 2 {
		return
	}
	b.WriteString("The release records one commit per repository of the project:\n")
	for _, c := range rel.Commits {
		fmt.Fprintf(b, "- %s at %s\n", c.Repo, c.SHA)
	}
	fmt.Fprintf(b, "You work in %s, which has its own version: the notes cover what changed there.\n", repo)
}

func notesTask(rel domain.Release, repo, sha string, prev *previousVersion, issues []releaseIssue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Write the release notes for commit %s of %s.\n", sha, repo)
	writeReleaseCommits(&b, rel, repo)
	if prev != nil {
		fmt.Fprintf(&b, "The previous version is %s, at commit %s: this release is everything in `%s..%s`.\n", prev.version, prev.sha, prev.sha, sha)
	} else {
		fmt.Fprintf(&b, "This is the repository's first versioned release; it will be %s whatever the bump. Describe the issues below, not the whole history.\n", domain.FirstVersion)
	}
	writeReleaseIssues(&b, issues)
	return b.String()
}

func analysisTask(rel domain.Release, repo, sha string, f ReleaseFailureReport, issues []releaseIssue) string {
	var b strings.Builder
	outcome := "was not rolled back"
	if f.RolledBack {
		outcome = "was rolled back"
	}
	fmt.Fprintf(&b, "Commit %s of %s failed verification on the %s stage and %s. Find which of its issues most likely broke it.\n", sha, repo, f.Stage, outcome)
	if len(rel.Commits) > 1 {
		b.WriteString("The release records one commit per repository of the project:\n")
		for _, c := range rel.Commits {
			fmt.Fprintf(&b, "- %s at %s\n", c.Repo, c.SHA)
		}
		b.WriteString("The issues below may have changed any of them.\n")
	}
	if s := strings.TrimSpace(f.Verification.Summary); s != "" {
		fmt.Fprintf(&b, "\nVerification: %s\n", s)
	}
	if len(f.Verification.Failures) > 0 {
		b.WriteString("\nFailing tests (the issue keys are the tests' tags):\n")
		for i, t := range f.Verification.Failures {
			if i == maxPreviewFailures {
				fmt.Fprintf(&b, "- and %d more\n", len(f.Verification.Failures)-i)
				break
			}
			fmt.Fprintf(&b, "- %s", t.Test)
			if len(t.IssueKeys) > 0 {
				fmt.Fprintf(&b, " [%s]", strings.Join(t.IssueKeys, ", "))
			}
			if t.Message != "" {
				fmt.Fprintf(&b, ": %s", clipText(t.Message, 500))
			}
			b.WriteString("\n")
		}
	}
	writeReleaseIssues(&b, issues)
	return b.String()
}

// clipText shortens s to at most n bytes at a rune boundary.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// releasePrompt is the task of a release agent session: what
// PrepareReleaseSession wrote, then the contract reminder.
func releasePrompt(in IssueRunInput, contract string) string {
	if contract == config.ContractRolloutAdvice {
		return strings.TrimRight(in.Spec, "\n") + "\n\nRecord your proposal with propose_rollout_step; your final message is not read."
	}
	return strings.TrimRight(in.Spec, "\n") + "\n\nYour final message must be only the JSON result your instructions describe."
}

// ReleaseNotesRequest records what the notes session returned.
type ReleaseNotesRequest struct {
	ReleaseID string
	// Repo is the repository the notes are of; empty means the release's
	// primary (D186).
	Repo string `json:",omitempty"`
	// Result is the session's final message; Failed says why the session
	// failed, if it did.
	Result string `json:",omitempty"`
	Failed string `json:",omitempty"`
}

// RecordReleaseNotes records the bump and notes of a repository of the release
// (D129, D186): the agent's, when its answer meets the release-notes contract,
// otherwise the fallback (a patch when every issue is a bug, else a minor bump,
// and notes listing the issues that changed the repository). It returns who
// wrote them.
func (a *Activities) RecordReleaseNotes(ctx context.Context, req ReleaseNotesRequest) (domain.NotesSource, error) {
	relID, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	if req.Failed == "" {
		n, err := domain.ParseReleaseNotes([]byte(strings.TrimSpace(req.Result)))
		if err == nil {
			notes := n.Notes
			if len(n.Breaking) > 0 {
				notes = strings.TrimRight(notes, "\n") + "\n\n### Breaking changes\n\n- " + strings.Join(n.Breaking, "\n- ") + "\n"
			}
			_, err = a.Store.SetReleaseNotes(ctx, relID, req.Repo, n.Bump, notes, domain.NotesByAgent)
			return domain.NotesByAgent, err
		}
		req.Failed = err.Error()
	}
	a.Log.Warn("release notes: the agent's answer is not usable, falling back", "release", req.ReleaseID, "repo", req.Repo, "reason", req.Failed)
	rel, err := a.Store.GetRelease(ctx, relID)
	if err != nil {
		return "", err
	}
	repo := cmp.Or(req.Repo, rel.Repo)
	all, err := a.releaseIssues(ctx, rel)
	if err != nil {
		return "", err
	}
	issues := issuesIn(rel, all, repo)
	types := make([]domain.IssueType, 0, len(issues))
	var b strings.Builder
	for _, ri := range issues {
		types = append(types, ri.issue.Type)
		fmt.Fprintf(&b, "- %s: %s", ri.issue.Key, strings.TrimSpace(ri.issue.Title))
		for _, ch := range ri.changes {
			if ch.ProviderRef != "" {
				fmt.Fprintf(&b, " (%s)", ch.ProviderRef)
			}
		}
		b.WriteString("\n")
	}
	if len(issues) == 0 {
		sha, _ := rel.CommitOf(repo)
		fmt.Fprintf(&b, "Commit %s.\n", cmp.Or(sha, rel.SHA))
	}
	_, err = a.Store.SetReleaseNotes(ctx, relID, req.Repo, domain.FallbackBump(types), b.String(), domain.NotesByFallback)
	return domain.NotesByFallback, err
}

// PublishedVersion is the version a release got and where it was published;
// Error says why publishing failed, which leaves the release succeeded.
type PublishedVersion struct {
	Version string `json:",omitempty"`
	URL     string `json:",omitempty"`
	Error   string `json:",omitempty"`
}

// PublishVersion gives a succeeded release's primary repository its version
// and publishes it: PublishRepoVersion of the release's own repository.
func (a *Activities) PublishVersion(ctx context.Context, releaseID string) (PublishedVersion, error) {
	return a.PublishRepoVersion(ctx, PublishRepoVersionRequest{ReleaseID: releaseID})
}

// PublishRepoVersionRequest asks to publish a repository's version of a
// release; an empty Repo is the release's primary.
type PublishRepoVersionRequest struct {
	ReleaseID string
	Repo      string `json:",omitempty"`
}

// PublishRepoVersion gives a repository of a succeeded release its version and
// publishes it as a provider release with its notes (D129, D186): the newest
// version of the repository bumped as its notes propose, or v0.1.0 first. A
// repository whose notes were never prepared gets the fallback first. A tag
// that names another commit, or another provider error that is not worth
// retrying, is recorded on the repository's version instead. Idempotent: a
// repository that has a version keeps it. A repository whose own stage
// published the release already (the `github-releases` driver, D196) is not
// published twice: the provider returns the release that exists for the tag
// and this records its page.
func (a *Activities) PublishRepoVersion(ctx context.Context, req PublishRepoVersionRequest) (PublishedVersion, error) {
	relID, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return PublishedVersion{}, temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	rel, err := a.Store.GetRelease(ctx, relID)
	if err != nil {
		return PublishedVersion{}, err
	}
	repo := cmp.Or(req.Repo, rel.Repo)
	sha, ok := rel.CommitOf(repo)
	if !ok {
		return PublishedVersion{}, temporal.NewNonRetryableApplicationError(fmt.Sprintf("release %s does not record %s", rel.ID, repo), "input", nil)
	}
	if rel.Status != domain.ReleaseSucceeded {
		return PublishedVersion{}, temporal.NewNonRetryableApplicationError(fmt.Sprintf("release %s is %s, not succeeded", rel.ID, rel.Status), "input", nil)
	}
	rv, _ := rel.VersionOf(repo)
	if rv.Version != "" && (rv.ProviderReleaseURL != "" || rv.PublishError != "") {
		return PublishedVersion{Version: rv.Version, URL: rv.ProviderReleaseURL, Error: rv.PublishError}, nil
	}
	version, notes, err := a.repoVersion(ctx, relID, repo)
	if err != nil {
		return PublishedVersion{}, err
	}
	url, err := a.GitHub.CreateRelease(ctx, repo, domain.NewProviderRelease{Tag: version, SHA: sha, Name: version, Body: notes})
	var se connectors.HTTPStatusError
	publishErr := ""
	switch {
	case errors.Is(err, domain.ErrTagTaken):
		publishErr = err.Error()
	case errors.As(err, &se) && se.StatusCode()/100 == 4:
		publishErr = err.Error()
	case err != nil:
		return PublishedVersion{}, err
	}
	v, _ := domain.ParseVersion(version)
	if _, err := a.Store.SetReleaseVersion(ctx, relID, repo, v, url, publishErr); err != nil {
		return PublishedVersion{}, err
	}
	return PublishedVersion{Version: version, URL: url, Error: publishErr}, nil
}

// repoVersion gives a repository of a release its version, recorded before
// anything publishes it so every attempt, the release's stage (D196) and its
// publishing after the last stage (D186), uses the same one, and returns it
// with the repository's notes. A repository whose notes were never prepared
// gets the fallback first. Idempotent: a repository that has a version keeps it.
func (a *Activities) repoVersion(ctx context.Context, relID uuid.UUID, repo string) (version, notes string, err error) {
	rel, err := a.Store.GetRelease(ctx, relID)
	if err != nil {
		return "", "", err
	}
	rv, _ := rel.VersionOf(repo)
	if rv.Bump == "" {
		if _, err := a.RecordReleaseNotes(ctx, ReleaseNotesRequest{ReleaseID: relID.String(), Repo: repo, Failed: "no notes were prepared"}); err != nil {
			return "", "", err
		}
		if rel, err = a.Store.GetRelease(ctx, relID); err != nil {
			return "", "", err
		}
		rv, _ = rel.VersionOf(repo)
	}
	if rv.Version != "" {
		return rv.Version, rv.Notes, nil
	}
	prev, err := a.previousVersion(ctx, rel, repo)
	if err != nil {
		return "", "", err
	}
	next := domain.FirstVersion
	if prev != nil {
		next = prev.version.Next(rv.Bump)
	}
	if _, err := a.Store.SetReleaseVersion(ctx, relID, repo, next, "", ""); err != nil {
		return "", "", err
	}
	return next.String(), rv.Notes, nil
}

func (c ReleaseConfig) agentBudget() float64 { return cmp.Or(c.AgentBudgetUSD, 1) }
