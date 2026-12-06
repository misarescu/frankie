package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/runner/keepalive"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/store"
)

// sessionProgress is the heartbeat: how far the event stream was persisted.
type sessionProgress struct {
	Started bool
	LastSeq int64
	// KeyAlias names the session's virtual key, and KeyBudget is its cap; a
	// retried attempt reads the key's spend by its alias (D53). The key
	// itself never goes into heartbeat details.
	KeyAlias  string      `json:",omitempty"`
	KeyBudget float64     `json:",omitempty"`
	Tokens    tokenTotals `json:",omitempty"`
}

// RunAgentSession starts the harness through the runner, persists every event,
// and returns the done event. On a retry it resumes the stream after the last
// persisted event instead of starting the agent again.
func (a *Activities) RunAgentSession(ctx context.Context, in IssueRunInput, run StartRunResult, pod AgentPod) (SessionResult, error) {
	var progress sessionProgress
	if activity.HasHeartbeatDetails(ctx) {
		_ = activity.GetHeartbeatDetails(ctx, &progress)
	}
	runID, _ := uuid.Parse(run.RunID)
	stepID, _ := uuid.Parse(run.StepRunID)

	conn, runner, err := a.runnerConn(pod)
	if err != nil {
		return SessionResult{}, err
	}
	defer func() { _ = conn.Close() }()
	// Calls to the runner end, and the session fails, as soon as the agent pod
	// can no longer run it (D102); otherwise a lost sandbox leaves the event
	// stream waiting for hours.
	rctx, stopRunner := context.WithCancelCause(ctx)
	defer stopRunner(nil)
	if a.Kube != nil && pod.Name != "" {
		go func() {
			if err := watchAgentPod(rctx, a.Kube.CoreV1().Pods(a.Agent.Namespace), pod.Name, cmp.Or(a.SessionPodCheck, sessionPodCheck)); err != nil {
				stopRunner(err)
			}
		}()
	}

	set := a.sessionSettings(run)
	harness, err := runnerHarness(set.harness)
	if err != nil {
		return SessionResult{}, temporal.NewNonRetryableApplicationError(err.Error(), "harness", err)
	}

	var vkey string
	if !progress.Started {
		keyBudget, exhausted, err := a.sessionBudget(ctx, in, run, set)
		if err != nil {
			return SessionResult{}, err
		}
		if exhausted != "" {
			return SessionResult{Status: "failed", Reason: exhausted}, nil
		}
		// Credentials go to the runner over gRPC, never into the pod spec or the
		// workflow history.
		// Aliases are unique in the gateway; each attempt mints its own key.
		alias := fmt.Sprintf("run-%s-step-%s-attempt-%d", run.RunID, run.StepRunID, activity.GetInfo(ctx).Attempt)
		vkey, err = a.Gateway.CreateKey(ctx, gateway.KeyRequest{RunID: run.RunID, Alias: alias,
			Models: []string{set.model}, MaxBudgetUSD: keyBudget, TTL: set.timeout + 10*time.Minute})
		if err != nil {
			return SessionResult{}, err
		}
		progress.KeyAlias, progress.KeyBudget = alias, keyBudget
		started := false
		defer func() {
			if !started { // the session never got the key; do not leave it valid
				if err := a.Gateway.DeleteKey(context.WithoutCancel(ctx), vkey); err != nil {
					a.Log.Warn("delete unused virtual key", "run", run.RunID, "error", err)
				}
			}
		}()
		api, err := a.apiOfModel(ctx, set.model)
		if err != nil {
			return SessionResult{}, err
		}
		if set.beta, err = a.betaOfModel(ctx, set.model); err != nil {
			return SessionResult{}, err
		}
		req, start, err := a.sessionStart(ctx, in, run, set, harness, api, vkey)
		if err != nil {
			return SessionResult{}, err
		}
		if set.verify {
			// The browser and the target's credentials (D249).
			if req.Verify, err = a.verifySession(ctx, run, api); err != nil {
				return SessionResult{}, err
			}
		}
		_, err = runner.Start(rctx, req)
		if ended := podEndedCause(rctx); ended != nil {
			return lostRunner(ended), nil
		}
		// Only "already started" means an earlier attempt got this far; any other
		// failure (e.g. the workspace clone) is the real error.
		if err != nil && !isPrecondition(err, "already started") {
			return SessionResult{}, fmt.Errorf("runner start: %w", err)
		}
		prompt := Prompt(in, run.Branch, start.Continuing)
		switch {
		case run.ReleaseID != "" || run.VerifyRunID != "":
			prompt = releasePrompt(in, set.contract)
		case run.Step != nil:
			answers, err := a.issueAnswers(ctx, in.IssueID)
			if err != nil {
				return SessionResult{}, err
			}
			step := *run.Step
			if len(in.Repos) > 1 && set.readOnly && slices.Contains(step.Inputs, "diff") {
				// A reviewer cannot run git in each repository's directory.
				if step.Diffs, err = a.repoDiffs(ctx, in, run.Branch, step.Merged); err != nil {
					return SessionResult{}, err
				}
			}
			prompt = StepPrompt(in, run.Branch, start.Continuing, step, answers)
		}
		_, err = runner.Prompt(rctx, &runnerv1.PromptRequest{Text: prompt})
		if ended := podEndedCause(rctx); ended != nil {
			return lostRunner(ended), nil
		}
		if err != nil && !isPrecondition(err, "already prompted") {
			return SessionResult{}, fmt.Errorf("runner prompt: %w", err)
		}
		started = true
		progress.Started = true
		activity.RecordHeartbeat(ctx, progress)
	}

	stream, err := runner.Events(rctx, &runnerv1.EventsRequest{AfterSeq: progress.LastSeq})
	if ended := podEndedCause(rctx); ended != nil {
		return a.lostStartedRunner(ctx, stepID, progress, vkey, ended), nil
	}
	if err != nil {
		return SessionResult{}, err
	}
	beat := &sessionHeartbeat{progress: progress, record: func(p sessionProgress) { activity.RecordHeartbeat(ctx, p) }}
	keepCtx, stopKeepAlive := context.WithCancel(ctx)
	defer stopKeepAlive()
	go beat.keepAlive(keepCtx, sessionKeepAlive)
	for {
		resp, err := stream.Recv()
		if ended := podEndedCause(rctx); ended != nil {
			return a.lostStartedRunner(ctx, stepID, progress, vkey, ended), nil
		}
		if errors.Is(err, io.EOF) {
			return SessionResult{}, errors.New("runner stream ended without a done event")
		}
		if err != nil {
			return SessionResult{}, fmt.Errorf("runner events: %w", err)
		}
		e := resp.GetEvent()
		typ := domainEventType(e.GetType())
		if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, StepRunID: &stepID, Ts: e.GetTime().AsTime(), Type: typ, Payload: e.GetPayload()}); err != nil {
			return SessionResult{}, err
		}
		if progress.LastSeq == 0 {
			// The first event of the session, the end of the pod's startup (M21, D275).
			a.recordFirstOutput(ctx, stepID, e.GetTime().AsTime())
		}
		if typ == domain.EventQuestion {
			if err := a.openQuestion(ctx, stepID, e.GetPayload()); err != nil {
				return SessionResult{}, err
			}
		}
		if typ == domain.EventOpenIssue {
			a.openIssue(ctx, in, run, runner, e.GetPayload())
		}
		if typ == domain.EventFactoryCall {
			a.factoryCall(ctx, in, run, runner, e.GetPayload())
		}
		progress.LastSeq = e.GetSeq()
		if typ == domain.EventTokenUsage {
			progress.Tokens.observe(e.GetPayload())
		}
		beat.set(progress)
		if typ != domain.EventDone {
			continue
		}
		var done struct {
			Status, Reason, Result, Branch string
			CommitSHA                      string `json:"commit_sha"`
			Pushed                         bool
			Repos                          []repoOutcome
			Usage                          *sessionUsage
		}
		if err := json.Unmarshal(e.GetPayload(), &done); err != nil {
			return SessionResult{}, temporal.NewNonRetryableApplicationError("bad done payload", "runner", err)
		}
		// A multi-repository session reports the primary's outcome at the top
		// level, so what reads Branch, CommitSHA and Pushed keeps working.
		repos := repoResults(in, done.Repos)
		if repos != nil {
			p := repos[primaryRepo(in)]
			done.Branch, done.CommitSHA, done.Pushed = p.Branch, p.CommitSHA, p.Pushed
		}
		a.recordResources(ctx, stepID, done.Usage)
		// Read the key's spend before revoking it: the gateway forgets a deleted key.
		var spend float64
		if progress.KeyAlias != "" {
			spend = a.recordUsage(ctx, stepID, progress.KeyAlias, progress.Tokens)
		}
		if vkey != "" {
			if err := a.Gateway.DeleteKey(ctx, vkey); err != nil {
				a.Log.Warn("delete virtual key", "run", run.RunID, "error", err)
			}
		}
		if _, err := a.Store.SetStepRunCommit(ctx, stepID, done.CommitSHA); err != nil && done.CommitSHA != "" {
			return SessionResult{}, err
		}
		reason := cmp.Or(budgetReason(done.Status, spend, progress.KeyBudget), done.Reason)
		budgetUsed := budgetSpent(done.Status, spend, progress.KeyBudget)
		pushed := done.Pushed
		if repos != nil && !set.readOnly && done.Status == "succeeded" {
			// Each repository may end on a retried run's work (D82, D175).
			if err := a.carriedRepos(ctx, in, run, runID, stepID, repos); err != nil {
				return SessionResult{}, err
			}
			pushed = repos[primaryRepo(in)].Pushed
		} else if repos == nil && !pushed && !set.readOnly && done.Status == "succeeded" {
			carried, err := a.carriedOver(ctx, in, runID, stepID, done.CommitSHA)
			if err != nil {
				return SessionResult{}, err
			}
			if carried {
				a.Log.Info("agent step continues the branch's earlier work", "run", run.RunID, "step", run.StepRunID, "commit", done.CommitSHA)
				pushed = true
			}
		}
		return SessionResult{Status: done.Status, Reason: reason, Result: done.Result, Branch: done.Branch, CommitSHA: done.CommitSHA, Pushed: pushed, BudgetUsed: budgetUsed, Repos: repos}, nil
	}
}

// carriedOver reports whether a coding session that pushed nothing ended on
// work an earlier run of the issue left on its branch: no other step of this
// run recorded the commit, and the commit changes files over the base branch.
// A retried run then reviews and gates that work instead of failing because
// its agent found it already done (M5.2). A session that adds nothing to its
// own run's earlier push, after a loop back, still made no changes; a session
// that started from the base branch ends on it, which changes nothing.
func (a *Activities) carriedOver(ctx context.Context, in IssueRunInput, runID, stepID uuid.UUID, sha string) (bool, error) {
	if sha == "" {
		return false, nil
	}
	known, err := a.recordedByAnotherStep(ctx, runID, stepID, sha)
	if err != nil || known {
		return false, err
	}
	files, _, err := a.GitHub.Compare(ctx, in.Repo, in.BaseBranch, sha)
	if err != nil {
		return false, err
	}
	return len(files) > 0, nil
}

// recordedByAnotherStep reports whether a step of the run other than stepID
// recorded sha: a commit the run itself pushed or brought its branch to.
func (a *Activities) recordedByAnotherStep(ctx context.Context, runID, stepID uuid.UUID, sha string) (bool, error) {
	steps, err := a.Store.ListStepRuns(ctx, runID)
	if err != nil {
		return false, err
	}
	for _, s := range steps {
		if s.ID != stepID && s.CommitSHA == sha {
			return true, nil
		}
	}
	return false, nil
}

// sessionSettings is how one agent session runs: the definition's step when
// there is one (Interpret), else the platform's M2 settings (IssueRun).
type sessionSettings struct {
	model, systemPrompt string
	harness             string
	budget              float64
	timeout             time.Duration
	allowedTools        []string
	readOnly            bool // a reviewer: read-only token and workspace
	askHuman            bool
	openIssue           bool
	factoryDriver       bool
	verify              bool   // a Verify run's session: browser, credentials and the verify tools (D249)
	contract            string // the step's output contract, if any
	// beta is the Anthropic beta the model's context window needs (D170).
	beta string
}

func (a *Activities) sessionSettings(run StartRunResult) sessionSettings {
	set := sessionSettings{model: a.Agent.Model, budget: a.Agent.BudgetUSD, timeout: a.Agent.SessionTimeout, systemPrompt: SystemPrompt()}
	if s := run.Step; s != nil {
		set.model, set.budget, set.timeout = cmp.Or(s.Model, set.model), cmp.Or(s.BudgetUSD, set.budget), cmp.Or(s.Timeout, set.timeout)
		set.systemPrompt, set.allowedTools, set.readOnly, set.contract = s.SystemPrompt, s.AllowedTools, s.Contract != "", s.Contract
		set.harness, set.askHuman, set.openIssue, set.factoryDriver = s.Harness, s.AskHuman, s.OpenIssue, s.FactoryDriver
		set.verify = s.Verify && run.VerifyRunID != ""
	}
	return set
}

// sessionGrant is the git proxy grant of the session's token (D21): push to the
// issue's agent branches, or read only for a reviewer.
func (a *Activities) sessionGrant(in IssueRunInput, run StartRunResult, set sessionSettings) gitproxy.Grant {
	return gitproxy.Grant{Repo: in.Repo, IssueKey: in.IssueKey, StepRunID: run.StepRunID, ReadOnly: set.readOnly}
}

// sessionStart is the runner's Start for the session and the start point its
// prompt is written for. An issue with several repositories (M15) gets one
// workspace and one git proxy token per repository; any other gets the single
// workspace and token it always had.
func (a *Activities) sessionStart(ctx context.Context, in IssueRunInput, run StartRunResult, set sessionSettings, harness runnerv1.Harness, api config.API, vkey string) (*runnerv1.StartRequest, StartPoint, error) {
	if len(in.Repos) > 1 {
		workspaces, start, err := a.repoWorkspaces(ctx, in, run, set)
		if err != nil {
			return nil, StartPoint{}, err
		}
		req := a.startRequest(in, run, set, harness, api, start, "", vkey)
		withRepos(req, in, workspaces)
		return req, start, nil
	}
	start, err := a.startPoint(ctx, in, run.Branch)
	if err != nil {
		return nil, StartPoint{}, err
	}
	token, err := a.Signer.Issue(a.sessionGrant(in, run, set), set.timeout+10*time.Minute)
	if err != nil {
		return nil, StartPoint{}, err
	}
	return a.startRequest(in, run, set, harness, api, start, token, vkey), start, nil
}

// startRequest is the runner's Start for the session. Credentials travel only
// here, over gRPC, never in the pod spec or the workflow history.
func (a *Activities) startRequest(in IssueRunInput, run StartRunResult, set sessionSettings, harness runnerv1.Harness, api config.API, start StartPoint, token, vkey string) *runnerv1.StartRequest {
	var env map[string]string
	if harness == runnerv1.Harness_HARNESS_CLAUDE_CODE {
		// Runners older than StartRequest.gateway read these; drop them once
		// every toolchain image has a newer runner.
		env = map[string]string{
			"ANTHROPIC_BASE_URL":   a.Agent.GatewayURL,
			"ANTHROPIC_AUTH_TOKEN": vkey,
			// Background tasks must stay on a model the key allows.
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": set.model,
			"ANTHROPIC_SMALL_FAST_MODEL":    set.model,
		}
		// Claude Code sends an anthropic-beta header of its own, which replaces the
		// one the gateway adds for a 1M window (checked against the pinned
		// gateway, D170), so the beta goes in its own environment.
		if set.beta != "" {
			env["ANTHROPIC_BETAS"] = set.beta
		}
	}
	return &runnerv1.StartRequest{
		StepRunId: run.StepRunID, Harness: harness, Model: set.model,
		SystemPrompt:  set.systemPrompt,
		Env:           env,
		Gateway:       &runnerv1.Gateway{BaseUrl: a.Agent.GatewayURL, ApiKey: vkey, Api: modelAPI(api)},
		Timeout:       durationpb.New(set.timeout),
		IdleTimeout:   durationpb.New(a.Agent.IdleTimeout),
		Workspace:     a.workspace(in, run, set, start, token),
		AllowedTools:  set.allowedTools,
		AskHuman:      set.askHuman,
		OpenIssue:     set.openIssue,
		FactoryDriver: set.factoryDriver,
	}
}

// workspace is the git checkout of in.Repo for the runner.
func (a *Activities) workspace(in IssueRunInput, run StartRunResult, set sessionSettings, start StartPoint, token string) *runnerv1.Workspace {
	return &runnerv1.Workspace{
		CloneUrl: strings.TrimSuffix(a.Agent.GitProxyURL, "/") + "/git/" + in.Repo + ".git", Token: token,
		BaseRef: start.CloneRef, Branch: run.Branch, CommitMessage: in.IssueKey + ": " + in.Title,
		AuthorName: a.Agent.AuthorName, AuthorEmail: a.Agent.AuthorEmail,
		// Reviewers cannot push: their workspace is read-only as well as their token.
		ReadOnly: set.readOnly, CompareRef: in.BaseBranch,
	}
}

// isPrecondition reports a FailedPrecondition whose message contains phrase.
func isPrecondition(err error, phrase string) bool {
	st := status.Convert(err)
	return st.Code() == codes.FailedPrecondition && strings.Contains(st.Message(), phrase)
}

var domainEventTypes = map[runnerv1.EventType]domain.EventType{
	runnerv1.EventType_EVENT_TYPE_ASSISTANT_MESSAGE: domain.EventAssistantMessage,
	runnerv1.EventType_EVENT_TYPE_TOOL_CALL:         domain.EventToolCall,
	runnerv1.EventType_EVENT_TYPE_TOOL_RESULT:       domain.EventToolResult,
	runnerv1.EventType_EVENT_TYPE_FILE_DIFF:         domain.EventFileDiff,
	runnerv1.EventType_EVENT_TYPE_COMMAND_OUTPUT:    domain.EventCommandOutput,
	runnerv1.EventType_EVENT_TYPE_TOKEN_USAGE:       domain.EventTokenUsage,
	runnerv1.EventType_EVENT_TYPE_ERROR:             domain.EventError,
	runnerv1.EventType_EVENT_TYPE_DONE:              domain.EventDone,
	runnerv1.EventType_EVENT_TYPE_QUESTION:          domain.EventQuestion,
	runnerv1.EventType_EVENT_TYPE_OPEN_ISSUE:        domain.EventOpenIssue,
	runnerv1.EventType_EVENT_TYPE_FACTORY_CALL:      domain.EventFactoryCall,
}

func domainEventType(t runnerv1.EventType) domain.EventType {
	if d, ok := domainEventTypes[t]; ok {
		return d
	}
	return domain.EventError
}

// runnerHarness is the runner's harness for a definition's harness name.
func runnerHarness(name string) (runnerv1.Harness, error) {
	switch name {
	case "", "claude-code":
		return runnerv1.Harness_HARNESS_CLAUDE_CODE, nil
	case "opencode":
		return runnerv1.Harness_HARNESS_OPENCODE, nil
	case "pi":
		return runnerv1.Harness_HARNESS_PI, nil
	case "codex":
		return runnerv1.Harness_HARNESS_CODEX, nil
	case "antigravity":
		return runnerv1.Harness_HARNESS_ANTIGRAVITY, nil
	}
	return runnerv1.Harness_HARNESS_UNSPECIFIED, fmt.Errorf("harness %q is not supported by the runner", name)
}

// apiOfModel is the API the gateway serves a model with, from the providers as
// they are now (D166, D48): a provider added in the UI serves the next step. A
// model no provider serves has none, which leaves the choice to the harness.
func (a *Activities) apiOfModel(ctx context.Context, model string) (config.API, error) {
	if a.Providers == nil {
		return "", nil
	}
	ps, err := a.Providers.Providers(ctx)
	if err != nil {
		return "", fmt.Errorf("read model providers: %w", err)
	}
	return ps.GatewayAPIs()[model], nil
}

// betaOfModel is the Anthropic beta the model's context window needs, from the
// providers as they are now (D170); "" for a model that needs none.
func (a *Activities) betaOfModel(ctx context.Context, model string) (string, error) {
	if a.Providers == nil {
		return "", nil
	}
	ps, err := a.Providers.Providers(ctx)
	if err != nil {
		return "", fmt.Errorf("read model providers: %w", err)
	}
	return ps.BetaOf(model), nil
}

// modelAPI is the runner's model API; unknown models leave it to the harness's default.
func modelAPI(api config.API) runnerv1.ModelAPI {
	switch api {
	case config.APIAnthropic:
		return runnerv1.ModelAPI_MODEL_API_ANTHROPIC
	case config.APIOpenAI:
		return runnerv1.ModelAPI_MODEL_API_OPENAI
	case config.APIGemini:
		return runnerv1.ModelAPI_MODEL_API_GEMINI
	}
	return runnerv1.ModelAPI_MODEL_API_UNSPECIFIED
}

// runnerConn connects to an agent pod's runner.
func (a *Activities) runnerConn(pod AgentPod) (*grpc.ClientConn, runnerv1.RunnerServiceClient, error) {
	addr := net.JoinHostPort(pod.IP, fmt.Sprint(sandbox.RunnerPort))
	if a.RunnerAddr != nil {
		addr = a.RunnerAddr(pod)
	}
	// Keepalive pings notice a runner whose sandbox vanished while its pod
	// still looks alive, e.g. on a lost node (D102).
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()), keepalive.Client())
	if err != nil {
		return nil, nil, fmt.Errorf("runner %s: %w", addr, err)
	}
	return conn, runnerv1.NewRunnerServiceClient(conn), nil
}

// openQuestion records a question the agent asked, for the inbox to show
// until someone answers it (D55). A malformed one is only logged: nobody
// could answer it, and the runner's wall-clock timeout bounds its wait.
func (a *Activities) openQuestion(ctx context.Context, stepRunID uuid.UUID, payload []byte) error {
	var q struct {
		QuestionID string `json:"question_id"`
		Question   string `json:"question"`
	}
	if err := json.Unmarshal(payload, &q); err != nil || q.QuestionID == "" || strings.TrimSpace(q.Question) == "" {
		a.Log.Warn("unusable question event", "step", stepRunID, "payload", string(payload))
		return nil
	}
	if _, err := a.Store.OpenQuestion(ctx, store.NewQuestion{StepRunID: stepRunID, QuestionID: q.QuestionID, Question: q.Question}); err != nil {
		return err
	}
	return a.syncWaiting(ctx, stepRunID)
}

// issueAnswers are the ask-human questions people answered for the issue,
// in any of its runs, for the step's prompt (D56).
func (a *Activities) issueAnswers(ctx context.Context, issueID string) ([]domain.Question, error) {
	id, err := uuid.Parse(issueID)
	if err != nil {
		return nil, temporal.NewNonRetryableApplicationError("bad issue id", "input", err)
	}
	return a.Store.ListAnsweredQuestions(ctx, id)
}

// podEndedCause is why the runner calls were stopped, when the agent pod ended.
func podEndedCause(rctx context.Context) *agentPodEndedError {
	var ended *agentPodEndedError
	if errors.As(context.Cause(rctx), &ended) {
		return ended
	}
	return nil
}

// lostRunner is the result of a session whose agent pod ended before the agent
// was prompted: the step fails with the pod's reason (D102). The unused
// virtual key is deleted by RunAgentSession's deferred cleanup.
func lostRunner(ended *agentPodEndedError) SessionResult {
	return SessionResult{Status: "failed", Reason: "the sandbox was lost: " + ended.Error()}
}

// lostStartedRunner is lostRunner for a session the agent already worked in:
// its spend so far is recorded and its virtual key revoked, as when a session
// finishes (D102).
func (a *Activities) lostStartedRunner(ctx context.Context, stepID uuid.UUID, progress sessionProgress, vkey string, ended *agentPodEndedError) SessionResult {
	if progress.KeyAlias != "" {
		a.recordUsage(ctx, stepID, progress.KeyAlias, progress.Tokens)
	}
	if vkey != "" {
		if err := a.Gateway.DeleteKey(ctx, vkey); err != nil {
			a.Log.Warn("delete virtual key", "step_run", stepID, "error", err)
		}
	}
	a.Log.Warn("agent session lost its sandbox", "step_run", stepID, "reason", ended.Error())
	return lostRunner(ended)
}

// sessionUsage is what the runner's done event says the pod used (M21, D275):
// runner.Usage as it is on the wire. The control plane does not import the
// runner, which is the other side of the gRPC contract.
type sessionUsage struct {
	PeakMemoryBytes   int64   `json:"peakMemoryBytes"`
	CPUSeconds        float64 `json:"cpuSeconds"`
	PeakCPUMillicores int     `json:"peakCPUMillicores"`
}

// recordFirstOutput stores the time of the session's first event as the step's
// first output; the first one recorded stays, so a resumed session does not
// move it. A measurement never fails the step.
func (a *Activities) recordFirstOutput(ctx context.Context, stepID uuid.UUID, at time.Time) {
	if _, err := a.Store.SetStepRunFirstOutput(ctx, stepID, at); err != nil {
		a.Log.Warn("record the step's first output", "step_run", stepID, "error", err)
	}
}

// recordResources stores what the pod used. A done event without usage (a
// runner that could not read its cgroup, or an older one) leaves none.
func (a *Activities) recordResources(ctx context.Context, stepID uuid.UUID, u *sessionUsage) {
	if u == nil {
		return
	}
	r := domain.StepResources{PeakMemoryBytes: u.PeakMemoryBytes, CPUSeconds: u.CPUSeconds, PeakCPUMillicores: u.PeakCPUMillicores}
	if r.IsZero() {
		return
	}
	if _, err := a.Store.SetStepRunResources(ctx, stepID, r); err != nil {
		a.Log.Warn("record the step's resource usage", "step_run", stepID, "error", err)
	}
}
