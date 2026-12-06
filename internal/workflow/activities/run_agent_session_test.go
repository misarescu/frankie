package activities

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors/github"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
)

func TestEveryRunnerEventTypeMaps(t *testing.T) {
	for v := range runnerv1.EventType_name {
		typ := runnerv1.EventType(v)
		if typ == runnerv1.EventType_EVENT_TYPE_UNSPECIFIED {
			continue
		}
		if _, ok := domainEventTypes[typ]; !ok {
			t.Errorf("%s has no domain event type", typ)
		}
	}
	if domainEventType(runnerv1.EventType_EVENT_TYPE_UNSPECIFIED) != domain.EventError {
		t.Error("unknown types should be recorded as errors")
	}
}

func TestIsPrecondition(t *testing.T) {
	already := status.Error(codes.FailedPrecondition, "a session was already started on this runner")
	prepare := status.Error(codes.FailedPrecondition, "prepare workspace: workspace: git clone: exit status 128")
	if !isPrecondition(already, "already started") {
		t.Error("an earlier attempt's session must count as started")
	}
	if isPrecondition(prepare, "already started") {
		t.Error("a failed workspace clone must not be mistaken for an earlier attempt")
	}
	if isPrecondition(status.Error(codes.Internal, "already started"), "already started") {
		t.Error("only FailedPrecondition counts")
	}
}

// A reviewer's session can read the issue branch but never push it: its token
// grant and its workspace are both read-only, and its tools are the role's.
func TestReviewerSessionIsReadOnly(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour, GitProxyURL: "http://cp:8081/",
		GatewayURL: "http://gw:4000", AuthorName: "frankie", AuthorEmail: "agent@frankie.invalid"}}
	start := StartPoint{CloneRef: "agent/gc-1/add-search", Continuing: true}

	reviewer := testRun
	reviewer.Step = &AgentStep{StepID: "code-reviewer", SystemPrompt: "review", Contract: "review-verdict",
		AllowedTools: []string{"read", "bash:readonly"}, Model: "claude-opus-5-5"}
	set := a.sessionSettings(reviewer)
	if g := a.sessionGrant(testInput, reviewer, set); !g.ReadOnly || g.IssueKey != "gc-1" {
		t.Errorf("reviewer grant = %+v", g)
	}
	req := a.startRequest(testInput, reviewer, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", start, "tok", "vkey")
	w := req.GetWorkspace()
	if !w.GetReadOnly() || w.GetCompareRef() != "main" || w.GetBaseRef() != "agent/gc-1/add-search" ||
		!slices.Equal(req.GetAllowedTools(), []string{"read", "bash:readonly"}) || req.GetModel() != "claude-opus-5-5" || req.GetSystemPrompt() != "review" {
		t.Errorf("reviewer start = %+v", req)
	}

	coder := testRun
	coder.Step = &AgentStep{StepID: "implement", SystemPrompt: "code"}
	set = a.sessionSettings(coder)
	if g := a.sessionGrant(testInput, coder, set); g.ReadOnly {
		t.Errorf("coder grant = %+v", g)
	}
	req = a.startRequest(testInput, coder, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", start, "tok", "vkey")
	if req.GetWorkspace().GetReadOnly() || len(req.GetAllowedTools()) != 0 || req.GetModel() != "claude-sonnet-5-5" {
		t.Errorf("coder start = %+v", req)
	}

	// IssueRun's step keeps the M2 settings.
	if set := a.sessionSettings(testRun); set.readOnly || set.systemPrompt != SystemPrompt() || set.timeout != time.Hour {
		t.Errorf("IssueRun settings = %+v", set)
	}
}

// A step's harness and model reach the runner with the gateway and the API
// the model is served with; only Claude Code still gets its legacy variables.
func TestStartRequestCarriesHarnessAndGateway(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour, GatewayURL: "http://gw:4000"},
		Providers: config.StaticProviders{
			{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}},
			{Name: "openrouter", Kind: "openrouter", Models: []string{"openai/gpt-5.6-terra"}},
			{Name: "gemini", Kind: "gemini", Models: []string{"gemini-3.8-flash"}},
		}}
	start := StartPoint{CloneRef: "main"}
	tests := []struct {
		name       string
		step       AgentStep
		harness    runnerv1.Harness
		api        runnerv1.ModelAPI
		anthropEnv bool
	}{
		{"default harness", AgentStep{StepID: "implement"}, runnerv1.Harness_HARNESS_CLAUDE_CODE, runnerv1.ModelAPI_MODEL_API_ANTHROPIC, true},
		{"opencode on OpenRouter", AgentStep{StepID: "implement", Harness: "opencode", Model: "openai/gpt-5.6-terra"},
			runnerv1.Harness_HARNESS_OPENCODE, runnerv1.ModelAPI_MODEL_API_OPENAI, false},
		{"opencode on Anthropic", AgentStep{StepID: "implement", Harness: "opencode"},
			runnerv1.Harness_HARNESS_OPENCODE, runnerv1.ModelAPI_MODEL_API_ANTHROPIC, false},
		{"antigravity on Gemini", AgentStep{StepID: "implement", Harness: "antigravity", Model: "gemini-3.8-flash"},
			runnerv1.Harness_HARNESS_ANTIGRAVITY, runnerv1.ModelAPI_MODEL_API_GEMINI, false},
		{"unknown model", AgentStep{StepID: "implement", Harness: "opencode", Model: "gone"},
			runnerv1.Harness_HARNESS_OPENCODE, runnerv1.ModelAPI_MODEL_API_UNSPECIFIED, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := testRun
			run.Step = &tt.step
			set := a.sessionSettings(run)
			h, err := runnerHarness(set.harness)
			if err != nil || h != tt.harness {
				t.Fatalf("harness = %v, %v", h, err)
			}
			api, err := a.apiOfModel(t.Context(), set.model)
			if err != nil {
				t.Fatal(err)
			}
			req := a.startRequest(testInput, run, set, h, api, start, "tok", "vkey")
			g := req.GetGateway()
			if req.GetHarness() != tt.harness || g.GetBaseUrl() != "http://gw:4000" || g.GetApiKey() != "vkey" || g.GetApi() != tt.api {
				t.Errorf("start = %+v", req)
			}
			if _, ok := req.GetEnv()["ANTHROPIC_AUTH_TOKEN"]; ok != tt.anthropEnv {
				t.Errorf("env = %v", req.GetEnv())
			}
		})
	}
	if h, err := runnerHarness("pi"); err != nil || h != runnerv1.Harness_HARNESS_PI {
		t.Errorf("pi = %v, %v", h, err)
	}
	if h, err := runnerHarness("codex"); err != nil || h != runnerv1.Harness_HARNESS_CODEX {
		t.Errorf("codex = %v, %v", h, err)
	}
	if _, err := runnerHarness("aider"); err == nil {
		t.Error("an unknown harness was accepted")
	}
}

// M14, D166: the API of a model is read from the providers when a session
// starts, so a provider added meanwhile serves the next step, and a failing
// read fails the activity so it retries.
func TestAPIOfModelReadsTheCurrentProviders(t *testing.T) {
	src := &changingProviders{}
	a := &Activities{Providers: src}
	if api, err := a.apiOfModel(t.Context(), "gemini-3-pro"); err != nil || api != "" {
		t.Fatalf("before the provider exists: %q, %v", api, err)
	}
	src.ps = config.Providers{{Name: "google", Kind: "gemini", Models: []string{"gemini-3-pro"}}}
	if api, err := a.apiOfModel(t.Context(), "gemini-3-pro"); err != nil || api != config.APIGemini {
		t.Fatalf("after: %q, %v", api, err)
	}
	src.err = errors.New("database down")
	if _, err := a.apiOfModel(t.Context(), "gemini-3-pro"); err == nil {
		t.Error("a failing provider read was hidden")
	}
	if api, err := (&Activities{}).apiOfModel(t.Context(), "m"); err != nil || api != "" {
		t.Errorf("no source: %q, %v", api, err)
	}
}

// D170: a 1M context window needs Anthropic's beta, which Claude Code gets in
// its environment because its own anthropic-beta header replaces the gateway's.
func TestStartRequestAddsTheContextBetaForClaudeCode(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour, GatewayURL: "http://gw:4000"},
		Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-sonnet-5-5-1m"},
			Windows: map[string]int{"claude-sonnet-5-5-1m": 1_000_000}}}}
	for model, want := range map[string]string{"claude-sonnet-5-5": "", "claude-sonnet-5-5-1m": "context-1m-2025-08-07"} {
		run := testRun
		run.Step = &AgentStep{StepID: "implement", Model: model}
		set := a.sessionSettings(run)
		var err error
		if set.beta, err = a.betaOfModel(t.Context(), set.model); err != nil {
			t.Fatal(err)
		}
		req := a.startRequest(testInput, run, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, config.APIAnthropic, StartPoint{CloneRef: "main"}, "tok", "vkey")
		if got := req.GetEnv()["ANTHROPIC_BETAS"]; got != want {
			t.Errorf("%s: ANTHROPIC_BETAS = %q, want %q", model, got, want)
		}
	}
	if beta, err := (&Activities{}).betaOfModel(t.Context(), "m"); err != nil || beta != "" {
		t.Errorf("no source: %q, %v", beta, err)
	}
	if _, err := (&Activities{Providers: &changingProviders{err: errors.New("down")}}).betaOfModel(t.Context(), "m"); err == nil {
		t.Error("a failing provider read was hidden")
	}
}

type changingProviders struct {
	ps  config.Providers
	err error
}

func (c *changingProviders) Providers(context.Context) (config.Providers, error) { return c.ps, c.err }

// D55: the ask-human tool is offered exactly when the workflow says it relays
// answers.
func TestStartRequestOffersAskHuman(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}}
	for _, ask := range []bool{false, true} {
		run := testRun
		run.Step = &AgentStep{StepID: "implement", AskHuman: ask}
		set := a.sessionSettings(run)
		if got := a.startRequest(testInput, run, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", StartPoint{CloneRef: "main"}, "tok", "vkey").GetAskHuman(); got != ask {
			t.Errorf("AskHuman %v: start request asks %v", ask, got)
		}
	}
}

// D177: the open-issue tool is offered exactly to the steps whose role has it.
func TestStartRequestOffersOpenIssue(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}}
	for _, open := range []bool{false, true} {
		run := testRun
		run.Step = &AgentStep{StepID: "implement", OpenIssue: open}
		set := a.sessionSettings(run)
		if got := a.startRequest(testInput, run, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", StartPoint{CloneRef: "main"}, "tok", "vkey").GetOpenIssue(); got != open {
			t.Errorf("OpenIssue %v: start request offers %v", open, got)
		}
	}
}

// M17, D211: the factory-driver server is offered exactly to the steps that ask.
func TestStartRequestOffersFactoryDriver(t *testing.T) {
	a := &Activities{Agent: AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}}
	for _, on := range []bool{false, true} {
		run := testRun
		run.Step = &AgentStep{StepID: "notes", FactoryDriver: on}
		set := a.sessionSettings(run)
		if got := a.startRequest(testInput, run, set, runnerv1.Harness_HARNESS_CLAUDE_CODE, "", StartPoint{CloneRef: "main"}, "tok", "vkey").GetFactoryDriver(); got != on {
			t.Errorf("FactoryDriver %v: start request offers %v", on, got)
		}
	}
}

// eventRunner serves a fixed event stream and records the answers to open-issue
// requests and the results of factory-driver calls, like a runner whose agent
// opened an issue and then finished.
type eventRunner struct {
	answerLog
	results toolResults
	events  []*runnerv1.Event
}

func (r *eventRunner) ToolResult(ctx context.Context, req *runnerv1.ToolResultRequest) (*runnerv1.ToolResultResponse, error) {
	return r.results.ToolResult(ctx, req)
}

func (r *eventRunner) Events(_ *runnerv1.EventsRequest, s grpc.ServerStreamingServer[runnerv1.EventsResponse]) error {
	for _, e := range r.events {
		if err := s.Send(&runnerv1.EventsResponse{Event: e}); err != nil {
			return err
		}
	}
	return nil
}

// D177: an open_issue event in the session's stream is answered through the
// runner with the issue the control plane wrote, and the session goes on.
func TestRunAgentSessionAnswersOpenIssueEvents(t *testing.T) {
	f := newOpenIssueFixture(t)
	req, _ := json.Marshal(map[string]string{"request_id": "r1", "type": "task", "title": "Add retry", "body": "Details."})
	runner := &eventRunner{events: []*runnerv1.Event{
		{Seq: 1, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_OPEN_ISSUE, Payload: req},
		{Seq: 2, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_DONE, Payload: []byte(`{"status":"failed","reason":"stop here"}`)},
	}}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, runner)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	f.a.RunnerAddr = func(AgentPod) string { return lis.Addr().String() }
	f.a.Agent = AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}
	env := activityEnv(f.a)
	env.SetHeartbeatDetails(sessionProgress{Started: true})

	val, err := env.ExecuteActivity(f.a.RunAgentSession, f.in, f.run, AgentPod{Name: "p", IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var res SessionResult
	if err := val.Get(&res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || res.Reason != "stop here" {
		t.Errorf("result = %+v", res)
	}
	if reply := runner.last(t); reply.GetRequestId() != "r1" || reply.GetKey() == "" || reply.GetError() != "" {
		t.Errorf("the runner was answered %+v", reply)
	}
	if n := len(f.host.written()); n != 1 {
		t.Errorf("the host got %d issues", n)
	}
}

// M17, D211: a factory_call event in the session's stream is persisted, run for
// the session's project, and answered through the runner; the session goes on.
func TestRunAgentSessionAnswersFactoryCallEvents(t *testing.T) {
	f := newOpenIssueFixture(t)
	call, _ := json.Marshal(map[string]any{"request_id": "c1", "tool": "flag_rollout_status", "arguments": map[string]string{"flag": "new-ui"}})
	runner := &eventRunner{events: []*runnerv1.Event{
		{Seq: 1, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_FACTORY_CALL, Payload: call},
		{Seq: 2, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_DONE, Payload: []byte(`{"status":"succeeded","result":"ok"}`)},
	}}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, runner)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	f.a.RunnerAddr = func(AgentPod) string { return lis.Addr().String() }
	f.a.Agent = AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}
	driver := &fakeFactory{result: `{"flag":"new-ui","state":"off"}`}
	f.a.FactoryDriver = driver
	env := activityEnv(f.a)
	env.SetHeartbeatDetails(sessionProgress{Started: true})

	val, err := env.ExecuteActivity(f.a.RunAgentSession, f.in, f.run, AgentPod{Name: "p", IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var res SessionResult
	if err := val.Get(&res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" {
		t.Errorf("result = %+v", res)
	}
	if reply := runner.results.last(t); reply.GetRequestId() != "c1" || reply.GetResult() != driver.result || reply.GetError() != "" {
		t.Errorf("the runner was answered %+v", reply)
	}
	if driver.tool != "flag_rollout_status" || driver.args != `{"flag":"new-ui"}` || driver.scope.ProjectID != f.task.ProjectID {
		t.Errorf("tool run = %+v", driver)
	}
	events, err := f.a.Store.ListRunEvents(t.Context(), uuid.MustParse(f.run.RunID), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e domain.Event) bool { return e.Type == domain.EventFactoryCall }) {
		t.Errorf("the call is not in the transcript: %+v", events)
	}
}

// D55: a question event becomes a pending question of the step; a malformed
// one is skipped rather than failing the session.
func TestOpenQuestionRecordsTheQuestion(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startedRun(t, a, in)
	step := uuid.MustParse(runningAgentStep(t, a, run))
	for _, payload := range []string{`{"question_id":"q1","question":"Which port?"}`, `{"question_id":"q1","question":"Which port?"}`,
		`{"question":"no id"}`, `not json`} {
		if err := a.openQuestion(t.Context(), step, []byte(payload)); err != nil {
			t.Fatalf("%s: %v", payload, err)
		}
	}
	pending, err := st.ListPendingQuestions(t.Context())
	if err != nil || len(pending) != 1 || pending[0].QuestionID != "q1" || pending[0].Text != "Which port?" || pending[0].StepRunID != step {
		t.Errorf("pending = %+v, %v", pending, err)
	}
	// M6 (D91): the issue waits for the answer.
	if is, _ := st.GetIssue(t.Context(), uuid.MustParse(in.IssueID)); is.Status != domain.IssueAwaitingHuman {
		t.Errorf("issue %s, want awaiting_human", is.Status)
	}
}

// runningAgentStep starts the run's implement step and marks it running, as
// launching its pod does, and returns its StepRun ID.
func runningAgentStep(t *testing.T, a *Activities, run StartRunResult) string {
	t.Helper()
	val, err := activityEnv(a).ExecuteActivity(a.StartStep, StepStart{RunID: run.RunID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	var stepRunID string
	if err := val.Get(&stepRunID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.TransitionStepRun(t.Context(), uuid.MustParse(stepRunID), domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	return stepRunID
}

// D56: a step's prompt gets the questions people answered for its issue.
func TestIssueAnswersReadsTheIssuesAnswers(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startedRun(t, a, in)
	step := uuid.MustParse(runningAgentStep(t, a, run))
	if err := a.openQuestion(t.Context(), step, []byte(`{"question_id":"q1","question":"Which field name?"}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := a.issueAnswers(t.Context(), in.IssueID); err != nil || len(got) != 0 {
		t.Fatalf("before the answer: %+v, %v", got, err)
	}
	if _, err := st.AnswerQuestion(t.Context(), step, "q1", "book_count", "ana"); err != nil {
		t.Fatal(err)
	}
	got, err := a.issueAnswers(t.Context(), in.IssueID)
	if err != nil || len(got) != 1 || got[0].Text != "Which field name?" || got[0].Answer != "book_count" {
		t.Errorf("answers = %+v, %v", got, err)
	}
	if _, err := a.issueAnswers(t.Context(), "not-a-uuid"); err == nil {
		t.Error("a bad issue id was accepted")
	}
}

// M5.2: a retried run whose coder finds the branch's earlier work done goes on
// to review and gate it; a coder that adds nothing to its own run's push, or
// to the base branch, still made no changes.
func TestCarriedOver(t *testing.T) {
	const earlier = "1111111111111111111111111111111111111111"
	changed := []github.ChangedFile{{Filename: ".factory/config.yaml", Status: "modified", Patch: "+egress:"}}
	for name, tt := range map[string]struct {
		files       []github.ChangedFile
		thisRunHad  string // a commit an earlier step of this run recorded
		sha         string
		wantCarried bool
		wantCompare bool
	}{
		"an earlier run's work":         {files: changed, sha: earlier, wantCarried: true, wantCompare: true},
		"this run's own push, again":    {files: changed, thisRunHad: earlier, sha: earlier},
		"nothing over the base branch":  {sha: earlier, wantCompare: true},
		"no commit reported":            {files: changed},
		"another commit earlier in run": {files: changed, thisRunHad: pushedSHA, sha: earlier, wantCarried: true, wantCompare: true},
	} {
		t.Run(name, func(t *testing.T) {
			gh, asked := compareServer(t, tt.files)
			st, in := readyIssue(t)
			a := &Activities{GitHub: gh, Store: st, Log: quietLog()}
			run := startedRun(t, a, in)
			if tt.thisRunHad != "" {
				first := uuid.MustParse(runningAgentStep(t, a, run))
				if _, err := st.SetStepRunCommit(t.Context(), first, tt.thisRunHad); err != nil {
					t.Fatal(err)
				}
			}
			step := uuid.MustParse(startStep(t, a, StepStart{RunID: run.RunID, StepID: "implement", Attempt: 2, Kind: domain.StepAgent}))
			if tt.sha != "" {
				if _, err := st.SetStepRunCommit(t.Context(), step, tt.sha); err != nil {
					t.Fatal(err)
				}
			}
			got, err := a.carriedOver(t.Context(), in, uuid.MustParse(run.RunID), step, tt.sha)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.wantCarried {
				t.Errorf("carried over = %v, want %v", got, tt.wantCarried)
			}
			if wantPath := "/repos/" + in.Repo + "/compare/" + in.BaseBranch + "..." + tt.sha; tt.wantCompare && *asked != wantPath {
				t.Errorf("compared %q, want %q", *asked, wantPath)
			}
		})
	}
}

// silentRunner streams no events, like a runner whose sandbox vanished: the
// stream stays open until the client gives up.
type silentRunner struct {
	runnerv1.UnimplementedRunnerServiceServer
}

func (silentRunner) Events(_ *runnerv1.EventsRequest, s grpc.ServerStreamingServer[runnerv1.EventsResponse]) error {
	<-s.Context().Done()
	return s.Context().Err()
}

// D102: a session whose agent pod fails while the event stream waits ends at
// once as a failed step naming the pod, instead of waiting for hours.
func TestRunAgentSessionFailsWhenItsPodEnds(t *testing.T) {
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, silentRunner{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "gc-1-implement-abc", Namespace: "frankie-agents"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	kube := fake.NewClientset(pod)
	a := &Activities{Kube: kube, Log: quietLog(), SessionPodCheck: 20 * time.Millisecond,
		RunnerAddr: func(AgentPod) string { return lis.Addr().String() },
		Agent:      AgentConfig{Namespace: "frankie-agents", Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}}
	env := activityEnv(a)
	// An earlier attempt started the session: this one only follows its events.
	env.SetHeartbeatDetails(sessionProgress{Started: true, LastSeq: 7})

	go func() {
		time.Sleep(200 * time.Millisecond)
		failed := pod.DeepCopy()
		failed.Status.Phase = corev1.PodFailed
		failed.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "runner",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 255, Reason: "Error"}}}}
		_, _ = kube.CoreV1().Pods("frankie-agents").UpdateStatus(context.Background(), failed, metav1.UpdateOptions{})
	}()

	start := time.Now()
	val, err := env.ExecuteActivity(a.RunAgentSession, testInput, testRun, AgentPod{Name: "gc-1-implement-abc", IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var res SessionResult
	if err := val.Get(&res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || !strings.Contains(res.Reason, "gc-1-implement-abc ended: Failed, runner exited 255 (Error)") {
		t.Errorf("result = %+v", res)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the lost sandbox was noticed after %s", took)
	}
}

// D102: only a stop caused by the pod's end counts as a lost sandbox.
func TestPodEndedCause(t *testing.T) {
	ended := &agentPodEndedError{pod: "p", why: "is gone"}
	ctx, stop := context.WithCancelCause(t.Context())
	if podEndedCause(ctx) != nil {
		t.Error("a running session has no cause")
	}
	stop(ended)
	if got := podEndedCause(ctx); got != ended {
		t.Errorf("cause = %v", got)
	}
	other, stopOther := context.WithCancelCause(t.Context())
	stopOther(errors.New("activity canceled"))
	if podEndedCause(other) != nil {
		t.Error("another cancellation is not a lost sandbox")
	}
	if r := lostRunner(ended); r.Status != "failed" || r.Reason != "the sandbox was lost: agent pod p is gone" {
		t.Errorf("lost runner = %+v", r)
	}
}

// M21 (D275): the session's first event is the step's first output, and the
// usage on its done event is stored on the step; a done event without usage
// leaves the step with none.
func TestRunAgentSessionRecordsUsageAndFirstOutput_M21(t *testing.T) {
	first := time.Date(2026, 12, 6, 10, 0, 41, 0, time.UTC)
	for name, tt := range map[string]struct {
		done string
		want *domain.StepResources
	}{
		"with usage": {`{"status":"succeeded","usage":{"peakMemoryBytes":1073741824,"cpuSeconds":93.5,"peakCPUMillicores":1750}}`,
			&domain.StepResources{PeakMemoryBytes: 1 << 30, CPUSeconds: 93.5, PeakCPUMillicores: 1750}},
		"without":       {`{"status":"succeeded"}`, nil},
		"unread cgroup": {`{"status":"succeeded","usage":{"peakMemoryBytes":0,"cpuSeconds":0,"peakCPUMillicores":0}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOpenIssueFixture(t)
			runner := &eventRunner{events: []*runnerv1.Event{
				{Seq: 1, Time: timestamppb.New(first), Type: runnerv1.EventType_EVENT_TYPE_ASSISTANT_MESSAGE, Payload: []byte(`{"text":"hello"}`)},
				{Seq: 2, Time: timestamppb.New(first.Add(time.Minute)), Type: runnerv1.EventType_EVENT_TYPE_DONE, Payload: []byte(tt.done)},
			}}
			lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := grpc.NewServer()
			runnerv1.RegisterRunnerServiceServer(srv, runner)
			go func() { _ = srv.Serve(lis) }()
			t.Cleanup(srv.Stop)
			f.a.RunnerAddr = func(AgentPod) string { return lis.Addr().String() }
			f.a.Agent = AgentConfig{Model: "claude-sonnet-5-5", SessionTimeout: time.Hour}
			env := activityEnv(f.a)
			env.SetHeartbeatDetails(sessionProgress{Started: true})
			if _, err := env.ExecuteActivity(f.a.RunAgentSession, f.in, f.run, AgentPod{Name: "p", IP: "127.0.0.1"}); err != nil {
				t.Fatal(err)
			}
			step, err := f.a.Store.GetStepRun(t.Context(), f.step)
			if err != nil {
				t.Fatal(err)
			}
			if step.Startup.FirstOutputAt == nil || !step.Startup.FirstOutputAt.Equal(first) {
				t.Errorf("first output = %v, want %v", step.Startup.FirstOutputAt, first)
			}
			switch {
			case tt.want == nil && step.Resources != nil:
				t.Errorf("resources = %+v, want none", step.Resources)
			case tt.want != nil && (step.Resources == nil || *step.Resources != *tt.want):
				t.Errorf("resources = %+v, want %+v", step.Resources, tt.want)
			}
		})
	}
}
