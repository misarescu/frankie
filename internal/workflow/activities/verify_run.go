package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/roles"
)

// A Verify run (M20, D217, D249) is one agent session that drives a target
// like a user. Its workflow is VerifyRun, whose activities this file starts:
// PrepareVerifySession resolves what the run needs and records its agent run
// like a release's (D129), EnsureVerifierImage makes the image, and the agent
// step Activities (LaunchAgentPod, RunAgentSession, DeleteAgentPod) run the
// session; FileVerifyFindings and FinishVerifyRun end it.

const (
	// verifierRoleName is the role a Verify run's session runs: the project's
	// own .factory/roles/verifier.yaml, else the built-in.
	verifierRoleName = "verifier"
	// verifyStepID is the step of a Verify run's agent run.
	verifyStepID = "verify"
	// verifySessionTimeout bounds one Verify session; the pod's own deadline
	// and the run's budget end it sooner when they must.
	verifySessionTimeout = 60 * time.Minute
)

// VerifyRunInput is what the VerifyRun workflow starts with (D249). It names
// the run and what to verify; everything else is resolved by the first
// activity, from the repository as it is when the run starts.
type VerifyRunInput struct {
	// VerifyRunID is the run's row, created by whoever started it.
	VerifyRunID string
	ProjectID   string
	// Target is the name of a target in the project's verify config.
	Target  string
	Trigger domain.VerifyTrigger
	// ReleaseID is the release that triggered the run, if any.
	ReleaseID string `json:",omitempty"`
	// Changes are the release's issues the session proves (D286), one entry per
	// issue, in the order they merged. Empty for a run another trigger started.
	Changes []VerifyChangeInput `json:",omitempty"`
	// Ref is the branch the feature map and the workspace are read from; empty
	// means the base branch of the project's primary repository. The proof run
	// that ends verify-map reads the map from the branch that holds it (D251).
	Ref string `json:",omitempty"`
	// MaxJourneys and BudgetCapUSD limit a proof run of a draft map (D251):
	// the session walks at most that many journeys, and the run's budget is
	// the lesser of the target's and the cap. Zero means no limit.
	MaxJourneys  int     `json:",omitempty"`
	BudgetCapUSD float64 `json:",omitempty"`
}

// VerifyRunWorkflowID is the workflow ID of a Verify run.
func VerifyRunWorkflowID(id uuid.UUID) string { return "verify/" + id.String() }

// VerifySession is a Verify session ready to run with the agent step
// Activities: the run dressed as the issue-shaped input they take, the step of
// the run's agent run, and how its image is made.
type VerifySession struct {
	Issue IssueRunInput
	Run   StartRunResult
	// SHA is the commit of the repository the map and workspace are read from.
	SHA   string
	Image VerifyImage
}

// VerifyImage says which image the session's pod runs: the platform's verifier
// image, that image with the layer a setup script of the repository makes
// (verify.image.setup), or an external image pinned by digest (verify.image.ref).
type VerifyImage struct {
	Ref   string `json:",omitempty"`
	Setup string `json:",omitempty"`
}

// verifyConfigError makes an error the project must fix, which a retry cannot.
func verifyConfigError(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	return temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
}

// PrepareVerifySession resolves a Verify run: it reads the project's verify
// config, the verifier role and the feature map at the run's ref, records the
// map's commit and the run's budget, starts the run, and records the agent run
// and its step. The target's address, the budget and the role are the ones at
// that commit: a later change does not touch a run in flight (invariant 4).
// Idempotent, so a retried activity returns the same session.
func (a *Activities) PrepareVerifySession(ctx context.Context, in VerifyRunInput) (VerifySession, error) {
	runID, err1 := uuid.Parse(in.VerifyRunID)
	projectID, err2 := uuid.Parse(in.ProjectID)
	if err := errors.Join(err1, err2); err != nil {
		return VerifySession{}, temporal.NewNonRetryableApplicationError("bad verify run input", "input", err)
	}
	vr, err := a.Store.GetVerifyRun(ctx, runID)
	if err != nil {
		return VerifySession{}, err
	}
	if vr.Status.Terminal() {
		return VerifySession{}, temporal.NewNonRetryableApplicationError("the verify run is already over: "+string(vr.Status), "state", nil)
	}
	primary, err := a.Store.GetPrimaryRepoForProject(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return VerifySession{}, verifyConfigError("the project has no primary repository")
	}
	if err != nil {
		return VerifySession{}, err
	}
	repo, ref := primary.FullName, cmp.Or(in.Ref, primary.BaseBranch)
	sha, err := a.GitHub.ResolveRef(ctx, repo, ref)
	if err != nil {
		return VerifySession{}, fmt.Errorf("resolve %s@%s: %w", repo, ref, err)
	}
	project, err := a.projectConfig(ctx, repo, sha)
	if errors.Is(err, errInvalidProjectConfig) {
		return VerifySession{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	if err != nil {
		return VerifySession{}, err
	}
	target, ok := project.Verify.Target(in.Target)
	if !ok {
		return VerifySession{}, verifyConfigError("target %q is not in verify.targets of %s at %s", in.Target, repo, ref)
	}
	url := target.BaseURL(project.Stages)
	if url == "" {
		return VerifySession{}, verifyConfigError("target %q has no address", in.Target)
	}

	role, err := snapshot.RoleAt(ctx, a.GitHub, repo, sha, verifierRoleName)
	if errors.Is(err, snapshot.ErrInvalid) {
		return VerifySession{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	if err != nil {
		return VerifySession{}, err
	}
	if !role.Verify {
		return VerifySession{}, verifyConfigError("role %s must set verify: true to be a Verify run's agent", verifierRoleName)
	}
	system, err := roles.WithContract(role.SystemPrompt, config.ContractVerifyReport)
	if err != nil {
		return VerifySession{}, verifyConfigError("%v", err)
	}
	budget := cmp.Or(target.BudgetUSD, role.DefaultBudgetUSD, config.DefaultVerifyBudgetUSD)
	if in.BudgetCapUSD > 0 {
		budget = min(budget, in.BudgetCapUSD)
	}
	harness := role.DefaultHarness

	mapFiles, err := a.verifyMapFiles(ctx, repo, sha)
	if err != nil {
		return VerifySession{}, err
	}
	creds, err := a.Store.ListVerifyCredentials(ctx, projectID, in.Target)
	if err != nil {
		return VerifySession{}, err
	}
	names := make([]string, len(creds))
	for i, c := range creds {
		names[i] = c.Name
	}
	model := config.GatewayModel(role.DefaultModel)
	if model == "" {
		model = a.Agent.Model
	}
	api, err := a.apiOfModel(ctx, model)
	if err != nil {
		return VerifySession{}, err
	}
	task := verifyTask(verifyTaskData{RunID: runID, Target: in.Target, URL: url, Repo: repo, SHA: sha, Trigger: in.Trigger, Harness: harness,
		BudgetUSD: budget, CredentialNames: names, MapFiles: mapFiles, BrowserImages: api == config.APIAnthropic, MaxJourneys: in.MaxJourneys, Changes: in.Changes})

	if _, err := a.Store.SetVerifyRunMapSHA(ctx, runID, sha); err != nil {
		return VerifySession{}, err
	}
	if _, err := a.Store.SetVerifyRunBudget(ctx, runID, budget); err != nil {
		return VerifySession{}, err
	}
	if _, err := a.Store.StartVerifyRun(ctx, runID); err != nil {
		return VerifySession{}, err
	}
	run, err := a.verifyAgentRun(ctx, runID)
	if err != nil {
		return VerifySession{}, err
	}
	step, err := a.stepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: verifyStepID, Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		return VerifySession{}, err
	}
	key := "verify-" + short(strings.ReplaceAll(runID.String(), "-", ""))
	return VerifySession{
		SHA:   sha,
		Image: VerifyImage{Ref: project.Verify.Image.Ref, Setup: project.Verify.Image.Setup},
		Issue: IssueRunInput{IssueKey: key, Title: "Verify " + in.Target, Spec: task, Repo: repo, BaseBranch: ref, EgressAllow: project.Egress.Allow},
		Run: StartRunResult{RunID: run.ID.String(), StepRunID: step.ID.String(), Branch: "agent/" + key + "/" + verifyStepID, VerifyRunID: runID.String(),
			Step: &AgentStep{StepID: verifyStepID, Role: role.Name, RoleVersion: role.Version, SystemPrompt: system, Model: model,
				Harness: harness, BudgetUSD: budget, Timeout: verifySessionTimeout, Inputs: []string{"spec"}, AllowedTools: role.AllowedTools,
				Contract: config.ContractVerifyReport, Verify: true}},
	}, nil
}

// verifyAgentRun is the Verify run's agent run, created with the first session
// and running from then on (D129's way for a run no issue owns).
func (a *Activities) verifyAgentRun(ctx context.Context, verifyRunID uuid.UUID) (domain.Run, error) {
	run, err := a.Store.VerifyRunRun(ctx, store.NewRun{VerifyRunID: verifyRunID, WorkflowSnapshot: json.RawMessage(`{}`),
		WorkflowVersion: verifierRoleName, TemporalWorkflowID: VerifyRunWorkflowID(verifyRunID)})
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

// verifyMapFiles lists the files of the repository's feature map at sha: the
// README and the feature files, sorted. A repository with none returns none.
func (a *Activities) verifyMapFiles(ctx context.Context, repo, sha string) ([]string, error) {
	paths, _, err := a.GitHub.ListFiles(ctx, repo, sha)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", config.VerifyMapDir, err)
	}
	var out []string
	for _, p := range paths {
		if strings.HasPrefix(p, config.VerifyMapDir+"/") && strings.HasSuffix(p, ".md") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

// maxMapFilesListed bounds how many feature files the task names; the agent
// can list the directory for the rest.
const maxMapFilesListed = 60

// verifyTaskData is what the task of a Verify session says.
type verifyTaskData struct {
	RunID           uuid.UUID
	Target, URL     string
	Repo, SHA       string
	Trigger         domain.VerifyTrigger
	Harness         string
	BudgetUSD       float64
	CredentialNames []string
	MapFiles        []string
	// BrowserImages says screenshots come back to the model as images.
	BrowserImages bool
	// MaxJourneys limits a proof run to that many journeys (D251); zero none.
	MaxJourneys int
	// Changes are the release's issues the session proves (D286); empty for a
	// run another trigger started.
	Changes []VerifyChangeInput
}

// verifyTask is the task of a Verify session: the target, the map, the tools
// as the session's harness names them, the credentials' names (never their
// values), the evidence directory and the budget. It names tools the way the
// harness shows them to the model, or the model calls neither well.
func verifyTask(d verifyTaskData) string {
	tool := func(server, name string) string { return "`" + runner.ModelToolName(d.Harness, server, name) + "`" }
	var b strings.Builder
	fmt.Fprintf(&b, "Verify the target `%s` at %s.\n\n", d.Target, d.URL)
	fmt.Fprintf(&b, "This is Frankie verify run %s of %s (started by: %s). Your workspace is %s at commit %s, read-only: it holds the feature map and the code, which you read for context but never change.\n\n",
		d.RunID, d.Repo, d.Trigger, d.Repo, short(d.SHA))

	if len(d.Changes) > 0 {
		b.WriteString("## Changes to prove\n\n")
		b.WriteString("This run proves the release's changes on the target, one entry per issue below. Exercise each issue's behavior on the target, save what you see with `record_evidence`, and report one `changes` entry per issue: `verified` when it works as described, `failed` when it does not, `inconclusive` when you could not decide, and `not-verifiable`, with the reason in `notes`, only when the change has no user-visible behavior to exercise. Frankie files a bug for a failed change itself, from the issue's key and this target, and names the release, the issue and the evidence, so do not also repeat it under `findings`. A `not-verifiable` change is expected and never fails the run.\n\n")
		b.WriteString("A feature: walk the journey the issue adds or changes, as a user would, and confirm it does what the issue says. A bug fix: follow the steps that used to fail and confirm they no longer fail. The flag state is whatever the target serves: do not switch a flag or wait for a state, and prove each change in the state the target is in.\n\n")
		b.WriteString("These changes are in addition to the map: after proving them, walk the map's journeys as usual and report them under `journeys` as before.\n\n")
		for _, c := range d.Changes {
			fmt.Fprintf(&b, "### %s - %s\n\n", c.Key, c.Title)
			fmt.Fprintf(&b, "- Type: %s\n", c.Type)
			if len(c.Labels) > 0 {
				fmt.Fprintf(&b, "- Labels: %s\n", strings.Join(c.Labels, ", "))
			}
			if c.Flag != "" {
				fmt.Fprintf(&b, "- Feature flag: `%s`; its state is whatever the target serves\n", c.Flag)
			}
			if spec := strings.TrimSpace(c.Spec); spec != "" {
				fmt.Fprintf(&b, "\nSpec:\n\n%s\n", spec)
			}
			if len(c.AcceptanceCriteria) > 0 {
				b.WriteString("\nAcceptance criteria:\n\n")
				for _, a := range c.AcceptanceCriteria {
					fmt.Fprintf(&b, "- %s\n", a)
				}
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("## The map\n\n")
	switch readme := slices.Contains(d.MapFiles, config.VerifyMapDir+"/README.md"); {
	case len(d.MapFiles) == 0:
		fmt.Fprintf(&b, "The repository has no feature map under `%s/`. Say so in `uncovered` and in the summary, then walk the application's main page and navigation as far as you can.\n\n", config.VerifyMapDir)
	default:
		if readme {
			fmt.Fprintf(&b, "Read `%s/README.md` first. ", config.VerifyMapDir)
		} else {
			fmt.Fprintf(&b, "The map has no `%s/README.md`; say so in the summary. ", config.VerifyMapDir)
		}
		b.WriteString("The map's files:\n")
		for i, p := range d.MapFiles {
			if i == maxMapFilesListed {
				fmt.Fprintf(&b, "- ... and %d more (list `%s`)\n", len(d.MapFiles)-i, config.VerifyMapDir)
				break
			}
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
		b.WriteString("\n")
	}

	if d.Trigger == domain.VerifyTriggerProve {
		fmt.Fprintf(&b, "## This is a proof run\n\nThe map is a draft that an agent has just written on this branch, and this run only proves that it can be followed. Walk at most %d journey(s): the simplest one that proves the application is reachable and that the map's sign-in steps work. Follow the map's steps as written. If a step cannot be followed (a label that is not on the page, a sign-in that does not work, a page that is not there), mark the journey `failed` and say in its notes which step and what you saw instead, so the map can be fixed; do not work around it. A journey you could complete is `passed`. Do not file or report findings for the application: leave `findings` empty, because a feature missing from a draft map is not a bug in the application.\n\n", max(d.MaxJourneys, 1))
	}

	b.WriteString("## Your tools\n\n")
	fmt.Fprintf(&b, "- The browser: %s, %s, %s, %s, %s, %s, %s, %s and the other `browser_*` tools of the %s server. A page is read as an accessibility snapshot.\n",
		tool(runner.BrowserServerName, "browser_navigate"), tool(runner.BrowserServerName, "browser_snapshot"), tool(runner.BrowserServerName, "browser_click"),
		tool(runner.BrowserServerName, "browser_type"), tool(runner.BrowserServerName, "browser_fill_form"), tool(runner.BrowserServerName, "browser_take_screenshot"),
		tool(runner.BrowserServerName, "browser_console_messages"), tool(runner.BrowserServerName, "browser_network_requests"), runner.BrowserServerName)
	fmt.Fprintf(&b, "- Screenshots and other files are saved under `%s`; a bare file name lands there.", runner.EvidenceDir)
	if d.BrowserImages {
		b.WriteString(" A screenshot is also returned to you as an image.\n")
	} else {
		b.WriteString(" A screenshot is not shown to you: judge the page from its snapshot, and save a screenshot only as evidence.\n")
	}
	fmt.Fprintf(&b, "- %s keeps a file you saved as evidence and returns its evidence id; put the ids in the finding's `evidence`.\n", tool(askhuman.VerifyServerName, askhuman.ToolRecordEvidence))
	fmt.Fprintf(&b, "- %s lists the open problems already filed for this target, with their fingerprints. Call it before your report.\n", tool(askhuman.VerifyServerName, askhuman.ToolOpenFindings))
	b.WriteString("- `bash` with `curl` for APIs and for checks a browser does not need.\n\n")

	b.WriteString("## Credentials\n\n")
	if len(d.CredentialNames) == 0 {
		b.WriteString("No credentials are stored for this target. A journey that needs one is `inconclusive`; say so under `uncovered`.\n\n")
	} else {
		names := make([]string, len(d.CredentialNames))
		for i, n := range d.CredentialNames {
			names[i] = "`$" + n + "`"
		}
		fmt.Fprintf(&b, "These environment variables hold credentials for this target: %s. Their values are not shown to you here; read them from the environment when a journey needs one. The map says which is for what.\n\n", strings.Join(names, ", "))
	}

	b.WriteString("## Budget\n\n")
	fmt.Fprintf(&b, "Model spend for the whole run is capped at $%.2f. When it is used up the session ends and the run is inconclusive, so cover the map's journeys broadly before going deep.\n", d.BudgetUSD)
	return b.String()
}

// EnsureVerifierImage returns the image the Verify session's pod runs: an
// external image the project pins, the platform's verifier image, or that image
// with the layer the project's setup script makes (D217, D249). The layer is
// built once per script and verifier image and shared by every run after, as a
// toolchain image is (D45, D81).
func (a *Activities) EnsureVerifierImage(ctx context.Context, s VerifySession) (string, error) {
	if s.Image.Ref != "" {
		return s.Image.Ref, nil
	}
	base := a.Agent.VerifierImage
	if base == "" {
		return "", temporal.NewNonRetryableApplicationError("this deployment has no verifier image (agent.verifierImage)", "config", nil)
	}
	if s.Image.Setup == "" {
		return base, nil
	}
	if a.Toolchain == nil {
		return "", verifyConfigError("verify.image.setup needs in-cluster image builds, which this deployment does not run")
	}
	script, found, err := a.GitHub.FileAt(ctx, s.Issue.Repo, s.Image.Setup, s.SHA)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", s.Image.Setup, err)
	}
	if !found {
		return "", verifyConfigError("verify.image.setup %s does not exist at %s", s.Image.Setup, short(s.SHA))
	}
	spec := images.VerifierSetup{Base: base, Script: script}
	if err := spec.Validate(); err != nil {
		return "", verifyConfigError("verify.image.setup %s: %v", s.Image.Setup, err)
	}
	repository, err := images.VerifierRepository(s.Issue.Repo)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("invalid repo", "config", err)
	}
	proxy := ""
	if len(s.Issue.EgressAllow) > 0 {
		if proxy, err = a.egressProxyURL(s.Issue, buildEgressTTL); err != nil {
			return "", err
		}
	}
	img, err := a.Toolchain.EnsureWith(ctx, repository, spec, images.EnsureOptions{EgressProxyURL: proxy,
		Progress: a.progressFor(ctx, uuidOf(s.Run.RunID), uuidOf(s.Run.StepRunID))})
	if err != nil {
		return "", err
	}
	a.Log.Info("verifier image ready", "repo", s.Issue.Repo, "image", img.Ref, "built", img.Built)
	return img.Ref, nil
}

// VerifyFinish is how a Verify run ended, as FinishVerifyRun records it.
type VerifyFinish struct {
	VerifyRunID string
	Status      domain.VerifyRunStatus
	Summary     string
	Report      json.RawMessage `json:",omitempty"`
	// ReleaseID and Changes are the release and its issues the run proves
	// (D286), which FinishVerifyRun records a proof for each; empty for a run
	// another trigger started.
	ReleaseID string              `json:",omitempty"`
	Changes   []VerifyChangeInput `json:",omitempty"`
}

// FinishVerifyRun ends a Verify run with its status, summary and report,
// records one proof per release issue it was given (D286), and ends its agent
// run if it has one: succeeded when every step succeeded. Idempotent: a run
// that is over keeps its first end, and a proof is recorded once.
func (a *Activities) FinishVerifyRun(ctx context.Context, in VerifyFinish) error {
	id, err := uuid.Parse(in.VerifyRunID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad verify run id", "input", err)
	}
	if _, err := a.Store.FinishVerifyRun(ctx, store.FinishVerifyRun{ID: id, Status: in.Status, Summary: in.Summary, Report: in.Report}); err != nil {
		return err
	}
	if err := a.recordVerifyChanges(ctx, id, in); err != nil {
		return err
	}
	runs, err := a.Store.ListVerifyRunRuns(ctx, id)
	if err != nil || len(runs) == 0 || runs[0].Status != domain.ExecRunning {
		return err
	}
	steps, err := a.Store.ListStepRuns(ctx, runs[0].ID)
	if err != nil {
		return err
	}
	status := domain.ExecSucceeded
	for _, s := range steps {
		if s.Status != domain.ExecSucceeded {
			status = domain.ExecFailed
		}
	}
	_, err = a.Store.TransitionRun(ctx, runs[0].ID, domain.ExecRunning, status)
	return err
}

// recordVerifyChanges records one proof per release issue a Verify run was
// given (D286), idempotently: the report's status, notes, steps and the run's
// evidence it cites, and inconclusive "not reached" for an issue the report
// never answered, which covers a run that ended in error or spent its budget.
// A run given no release issues records none.
func (a *Activities) recordVerifyChanges(ctx context.Context, id uuid.UUID, in VerifyFinish) error {
	if len(in.Changes) == 0 {
		return nil
	}
	releaseID := uuid.Nil
	if in.ReleaseID != "" {
		var err error
		if releaseID, err = uuid.Parse(in.ReleaseID); err != nil {
			return temporal.NewNonRetryableApplicationError("bad release id", "input", err)
		}
	}
	var report domain.VerifyReport
	if len(in.Report) > 0 {
		if r, err := domain.ParseVerifyReport(in.Report); err == nil {
			report = r
		}
	}
	byKey := make(map[string]domain.VerifyChange, len(report.Changes))
	for _, c := range report.Changes {
		byKey[strings.TrimSpace(c.Issue)] = c
	}
	var evidence map[string]bool
	if len(report.Changes) > 0 {
		ev, err := a.Store.ListVerifyEvidence(ctx, id)
		if err != nil {
			return err
		}
		evidence = make(map[string]bool, len(ev))
		for _, e := range ev {
			evidence[e.ID.String()] = true
		}
	}
	changes := make([]store.NewVerifyRunChange, 0, len(in.Changes))
	for _, c := range in.Changes {
		if c.IssueID == uuid.Nil {
			continue
		}
		n := store.NewVerifyRunChange{VerifyRunID: id, ReleaseID: releaseID, IssueID: c.IssueID,
			Status: domain.ChangeInconclusive, Notes: "not reached"}
		if rc, ok := byKey[strings.TrimSpace(c.Key)]; ok {
			n.Status = rc.Status
			n.Notes = rc.Notes
			n.Steps = rc.Steps
			n.EvidenceIDs = evidenceIDs(rc.Evidence, evidence)
		}
		changes = append(changes, n)
	}
	if len(changes) == 0 {
		return nil
	}
	_, err := a.Store.RecordVerifyChanges(ctx, changes)
	return err
}

// evidenceIDs are the ids of a report's evidence that are evidence of this
// run; an id the run never made is not a proof.
func evidenceIDs(ids []string, run map[string]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, s := range ids {
		if s = strings.TrimSpace(s); !run[s] {
			continue
		}
		if id, err := uuid.Parse(s); err == nil {
			out = append(out, id)
		}
	}
	return out
}
