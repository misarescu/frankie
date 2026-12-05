package runnertest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/askhuman"
)

// Adapter describes a harness adapter for the conformance suite.
type Adapter struct {
	// Binary is the harness executable looked up on PATH.
	Binary string
	// New returns the adapter's harness running bin.
	New func(t *testing.T, bin string) runner.Harness
	// ShellTool is the harness's shell tool, as the model calls it.
	ShellTool string
	// APIs are the gateway APIs the harness speaks.
	APIs []runner.ModelAPI
	// ReadOnlyRole is a reviewer's tools, including bash:readonly.
	ReadOnlyRole []string
	// WriteTools are tool names the model must not be offered with ReadOnlyRole.
	WriteTools []string
	// Env adds to the pod environment, e.g. variables a harness needs to run offline.
	Env map[string]string
	// ShellArg is the field of the shell tool's input that holds the command
	// (FakeModel.ShellArg); default "command".
	ShellArg string
	// OwnCallIDs is set when the harness reports its own tool call IDs, not
	// the model's (Codex and Antigravity: their events carry item and step IDs).
	OwnCallIDs bool
	// AskTool is the runner's ask-human tool as the harness names it for
	// the model (askhuman.ServerName and askhuman.ToolName).
	AskTool string
	// FactoryTool is the factory-driver server's release_status tool as the
	// harness names it for the model (askhuman.FactoryDriverServerName and
	// askhuman.ToolReleaseStatus; M17, D211).
	FactoryTool string
	// FactoryEventTool is the name the harness reports in its tool_call events
	// for that tool when it is not the model's (Codex reports the server's own
	// name where the model uses it with _ for -); default FactoryTool.
	FactoryEventTool string
	// BrowserTool is the Verify browser server's browser_snapshot tool as the
	// harness names it for the model (runner.BrowserServerName and
	// browser_snapshot; M20, D248).
	BrowserTool string
	// MCPToolsUnlisted is set for a harness whose request to the model lists no
	// MCP tool though a call by name runs (Codex 0.172.0): the offered tools
	// are then not checked.
	MCPToolsUnlisted bool
	// ShellInput makes the arguments of the shell tool call from a command,
	// for a harness whose shell tool does not take a single string field
	// (it wins over ShellArg).
	ShellInput func(command string) map[string]any
	// AskInput likewise makes the arguments of the ask-human tool call from the question.
	AskInput func(question string) map[string]any
	// Smoke is the real model the smoke test calls; nil means OpenRouter.
	Smoke *SmokeTarget
	// RefusalEndsSession is set for a harness that ends the session at an
	// action no rule approves, instead of telling the model: the read-only
	// shell's refused write then fails the session, naming the refusal.
	RefusalEndsSession bool
}

// shellCallID is the ID the harness reports for the shell call: the model's,
// or for a harness that makes its own, the ID of the announced call that ran
// the scripted command.
func (a Adapter) shellCallID(events []Event) string {
	if !a.OwnCallIDs {
		return ToolCallID
	}
	for _, c := range payloads[runner.ToolCall](events) {
		if c.Name == a.ShellTool && shellCommand(c.Input) == ShellCommand {
			return c.ID
		}
	}
	return ""
}

// Conformance timeouts.
const (
	sessionTimeout = 120 * time.Second
	testModel      = "fake-model"
	testKey        = "sk-conformance"
)

// payloadTypes is the payload each normalized event type carries
// (runner.proto documents their JSON).
var payloadTypes = map[domain.EventType]reflect.Type{
	domain.EventAssistantMessage: reflect.TypeFor[runner.AssistantMessage](),
	domain.EventToolCall:         reflect.TypeFor[runner.ToolCall](),
	domain.EventToolResult:       reflect.TypeFor[runner.ToolResult](),
	domain.EventCommandOutput:    reflect.TypeFor[runner.CommandOutput](),
	domain.EventTokenUsage:       reflect.TypeFor[runner.TokenUsage](),
	domain.EventError:            reflect.TypeFor[runner.Error](),
	domain.EventDone:             reflect.TypeFor[runner.Done](),
}

// RunConformance runs the behaviors every harness adapter must share
// (docs/spec/04: the adapter contract) against the real binary and the fake
// model, once per API the harness speaks: a task through the gateway with a
// shell tool call, a steering message sent mid-turn, an abort, and a
// read-only shell refusing a write.
func RunConformance(t *testing.T, a Adapter) {
	bin := Binary(t, a.Binary)
	for _, api := range a.APIs {
		t.Run(string(api), func(t *testing.T) {
			t.Run("task", func(t *testing.T) { conformTask(t, a, bin, api) })
			t.Run("steer", func(t *testing.T) { conformSteer(t, a, bin, api) })
			t.Run("abort", func(t *testing.T) { conformAbort(t, a, bin, api) })
			t.Run("read-only shell", func(t *testing.T) { conformReadOnly(t, a, bin, api) })
			t.Run("ask human", func(t *testing.T) { conformAskHuman(t, a, bin, api) })
			t.Run("factory driver", func(t *testing.T) { conformFactoryDriver(t, a, bin, api) })
			t.Run("browser", func(t *testing.T) { conformBrowser(t, a, bin, api) })
		})
	}
}

// session is one harness session under test.
type session struct {
	runner.Session
	rec   *Recorder
	model *FakeModel
	work  string
}

func start(t *testing.T, a Adapter, bin string, api runner.ModelAPI, f *FakeModel, tools []string, mcp ...runner.MCPServer) *session {
	t.Helper()
	env := PodEnv(t)
	for k, v := range a.Env {
		env[k] = v
	}
	work := t.TempDir()
	cfg := runner.SessionConfig{
		Workdir: work, Model: testModel, SystemPrompt: "You are a Frankie conformance test agent.", Env: env, AllowedTools: tools,
		Gateway:    runner.Gateway{BaseURL: f.URL(), APIKey: testKey, API: api},
		MCPServers: mcp,
	}
	rec := &Recorder{}
	s, err := a.New(t, bin).Start(t.Context(), cfg, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Abort(runner.DoneAborted, "test cleanup")
		<-s.Done()
	})
	return &session{Session: s, rec: rec, model: f, work: work}
}

func (s *session) send(t *testing.T, text string) {
	t.Helper()
	if err := s.Send(text); err != nil {
		t.Fatalf("send %q: %v", text, err)
	}
}

func (s *session) wait(t *testing.T) runner.Done {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(sessionTimeout):
		t.Fatalf("the session did not end; events: %+v", s.rec.All())
	}
	checkStream(t, s.rec.All())
	return s.rec.Done(t)
}

// waitForFirstTaskRequest waits until the model holds the first task request.
func (s *session) waitForFirstTaskRequest(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(sessionTimeout)
	for len(s.model.TaskRequests()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no task request reached the model; events: %+v", s.rec.All())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// reporter is the part of testing.T checkStream reports through.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// checkStream checks invariants of every stream: payloads of the right type
// for their event, exactly one done event and it is last, tool results and
// command output answering an announced tool call, and token usage as
// non-decreasing session totals.
func checkStream(t reporter, events []Event) {
	t.Helper()
	calls := map[string]bool{}
	var last runner.TokenUsage
	for i, e := range events {
		want, ok := payloadTypes[e.Type]
		if !ok {
			t.Errorf("event %d: unknown type %q", i, e.Type)
			continue
		}
		if got := reflect.TypeOf(e.Payload); got != want {
			t.Errorf("event %d (%s): payload %v, want %v", i, e.Type, got, want)
			continue
		}
		switch p := e.Payload.(type) {
		case runner.Done:
			if i != len(events)-1 {
				t.Errorf("done event %d is not the last of %d", i, len(events))
			}
		case runner.ToolCall:
			if p.ID == "" || p.Name == "" {
				t.Errorf("event %d: tool call without id or name: %+v", i, p)
			}
			calls[p.ID] = true
		case runner.ToolResult:
			if !calls[p.ToolCallID] {
				t.Errorf("event %d: tool result for unannounced call %q", i, p.ToolCallID)
			}
		case runner.CommandOutput:
			if !calls[p.ToolCallID] {
				t.Errorf("event %d: command output for unannounced call %q", i, p.ToolCallID)
			}
		case runner.TokenUsage:
			if p.InputTokens < last.InputTokens || p.OutputTokens < last.OutputTokens || p.Turns < last.Turns || p.CostUSD < last.CostUSD {
				t.Errorf("event %d: token usage went down: %+v after %+v", i, p, last)
			}
			last = p
		}
	}
	if n := countType(events, domain.EventDone); n != 1 {
		t.Errorf("%d done events, want 1", n)
	}
}

func countType(events []Event, typ domain.EventType) int {
	n := 0
	for _, e := range events {
		if e.Type == typ {
			n++
		}
	}
	return n
}

func payloads[T any](events []Event) []T {
	var out []T
	for _, e := range events {
		if p, ok := e.Payload.(T); ok {
			out = append(out, p)
		}
	}
	return out
}

func conformTask(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	s := start(t, a, bin, api, a.fake(t), nil)
	s.send(t, "Create hello.txt")
	d := s.wait(t)
	events := s.rec.All()

	if d.Status != runner.DoneSucceeded || d.ExitCode != 0 || d.HarnessSessionID == "" || !strings.HasPrefix(d.Result, FinalPrefix) {
		t.Errorf("done = %+v", d)
	}
	if errs := payloads[runner.Error](events); len(errs) > 0 {
		t.Errorf("a clean session reported errors: %+v", errs)
	}
	if b, err := os.ReadFile(filepath.Join(s.work, "hello.txt")); err != nil || string(b) != "hello\n" {
		t.Errorf("the shell call did not run: hello.txt = %q, %v", b, err)
	}
	texts := payloads[runner.AssistantMessage](events)
	if !slices.ContainsFunc(texts, func(m runner.AssistantMessage) bool { return m.Text == FirstAnswer }) {
		t.Errorf("assistant messages %+v lack %q", texts, FirstAnswer)
	}
	callID := a.shellCallID(events)
	calls := payloads[runner.ToolCall](events)
	if !slices.ContainsFunc(calls, func(c runner.ToolCall) bool {
		return c.ID == callID && c.Name == a.ShellTool && shellCommand(c.Input) == ShellCommand
	}) {
		t.Errorf("tool calls %+v lack the shell call", calls)
	}
	outs := payloads[runner.CommandOutput](events)
	if !slices.ContainsFunc(outs, func(o runner.CommandOutput) bool { return o.ToolCallID == callID && !o.IsError }) {
		t.Errorf("command outputs %+v lack the shell call's", outs)
	}
	usage := payloads[runner.TokenUsage](events)
	if len(usage) == 0 {
		t.Fatal("no token usage")
	}
	// Two task answers of 100 input and 20 output tokens each; a harness may
	// add side requests (titles), never fewer.
	if u := usage[len(usage)-1]; u.InputTokens < 200 || u.OutputTokens < 40 || u.Turns < 1 {
		t.Errorf("final usage = %+v", u)
	}

	reqs := s.model.Requests()
	for _, r := range reqs {
		if r.API != string(api) || r.Model != testModel || !strings.Contains(r.Auth, testKey) {
			t.Errorf("request reached the gateway as api %q model %q auth %q", r.API, r.Model, r.Auth)
		}
	}
	if task := s.model.TaskRequests(); len(task) < 2 || !slices.Contains(task[0].Tools, a.ShellTool) {
		t.Errorf("task requests = %+v", task)
	}
	if err := s.Send("more"); !errors.Is(err, runner.ErrSessionFinished) {
		t.Errorf("Send after the end = %v, want ErrSessionFinished", err)
	}
}

func conformSteer(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	f := a.fake(t)
	f.Hold = make(chan struct{})
	s := start(t, a, bin, api, f, nil)
	s.send(t, "Create hello.txt")
	s.waitForFirstTaskRequest(t)
	const steer = "Also mention bananas"
	s.send(t, steer)
	close(f.Hold)
	d := s.wait(t)

	if d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
	task := f.TaskRequests()
	if task[0].SawUser(steer) {
		t.Error("the steer reached the request it was sent during")
	}
	if !task[len(task)-1].SawUser(steer) || !strings.Contains(d.Result, steer) {
		t.Errorf("the steer did not reach the session: last request %+v, result %q", task[len(task)-1], d.Result)
	}
}

func conformAbort(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	f := a.fake(t)
	f.Hold = make(chan struct{})
	defer close(f.Hold)
	s := start(t, a, bin, api, f, nil)
	s.send(t, "Create hello.txt")
	s.waitForFirstTaskRequest(t)
	s.Abort(runner.DoneAborted, "operator abort")
	if d := s.wait(t); d.Status != runner.DoneAborted || d.Reason != "operator abort" {
		t.Fatalf("done = %+v", d)
	}
	if err := s.Send("late"); !errors.Is(err, runner.ErrSessionFinished) {
		t.Errorf("Send after abort = %v, want ErrSessionFinished", err)
	}
	if _, err := os.Stat(filepath.Join(s.work, "hello.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an aborted session ran its tool call: %v", err)
	}
}

func conformReadOnly(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	s := start(t, a, bin, api, a.fake(t), a.ReadOnlyRole)
	s.send(t, "Create hello.txt")
	d := s.wait(t)
	if a.RefusalEndsSession {
		if d.Status != runner.DoneFailed || !strings.Contains(d.Reason, "refused") {
			t.Fatalf("done = %+v, want failed with the refusal as its reason", d)
		}
	} else if d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(s.work, "hello.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a read-only shell wrote hello.txt: %v", err)
	}
	outs := payloads[runner.CommandOutput](s.rec.All())
	callID := a.shellCallID(s.rec.All())
	if !slices.ContainsFunc(outs, func(o runner.CommandOutput) bool { return o.ToolCallID == callID && o.IsError }) {
		t.Errorf("command outputs %+v lack a refused shell call", outs)
	}
	task := s.model.TaskRequests()
	if len(task) == 0 {
		t.Fatal("no task request")
	}
	for _, w := range a.WriteTools {
		if slices.Contains(task[0].Tools, w) {
			t.Errorf("a read-only role was offered %s: %v", w, task[0].Tools)
		}
	}
}

// shellCommand is the command of a shell tool call's input, whatever its Go type.
func shellCommand(input any) string {
	b, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	var in struct {
		Command     string `json:"command"`
		CommandLine string `json:"CommandLine"` // Antigravity
	}
	_ = json.Unmarshal(b, &in)
	return cmp.Or(in.Command, in.CommandLine)
}

// conformAskHuman: the model calls the runner's ask-human tool (served by
// the real askhuman handler), the call waits for the person, and the answer
// reaches the model as the tool's result. A read-only role, the strictest,
// may ask too. The server also offers open_issue (D177), as a step whose role
// opts in has both: the harness must accept two tools of one server.
func conformAskHuman(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	const answer = "Port 8080, please."
	asked := make(chan string, 1)
	srv := httptest.NewServer(&askhuman.Handler{Progress: 200 * time.Millisecond,
		OpenIssue: func(context.Context, domain.AgentIssueRequest) (askhuman.Opened, error) {
			return askhuman.Opened{Key: "gc-1"}, nil
		},
		Ask: func(ctx context.Context, q string) (string, error) {
			asked <- q
			select {
			case <-time.After(500 * time.Millisecond): // a person takes a moment
				return answer, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}})
	t.Cleanup(srv.Close)
	f := a.fake(t)
	f.AskTool = a.AskTool
	s := start(t, a, bin, api, f, a.ReadOnlyRole,
		runner.MCPServer{Name: askhuman.ServerName, URL: srv.URL, Tools: []string{askhuman.ToolName, askhuman.OpenIssueToolName}})
	s.send(t, "Start the server")
	d := s.wait(t)

	select {
	case q := <-asked:
		if q != AskQuestion {
			t.Errorf("asked %q", q)
		}
	default:
		t.Fatalf("the harness never called the ask-human tool; offered %v; events %+v", f.TaskRequests()[0].Tools, s.rec.All())
	}
	if d.Status != runner.DoneSucceeded || !strings.Contains(d.Result, answer) {
		t.Errorf("done = %+v; the answer did not reach the model", d)
	}
	calls := payloads[runner.ToolCall](s.rec.All())
	if !slices.ContainsFunc(calls, func(c runner.ToolCall) bool { return c.Name == a.AskTool }) {
		t.Errorf("tool calls %+v lack %s", calls, a.AskTool)
	}
}

// conformFactoryDriver: the model calls a tool of the factory-driver server
// (served by the real handler, as the runner serves it beside frankie), the
// call reaches the relay, and its result reaches the model. A read-only role,
// the release agent's, may use it, and every tool of the server is offered to
// the model under the server's name (M17, D211).
func conformFactoryDriver(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	const result = `{"status":"succeeded","stage":"staging-green-marker"}`
	calls := make(chan string, 4)
	srv := httptest.NewServer(askhuman.FactoryDriverHandler(func(_ context.Context, tool string, _ json.RawMessage) (string, error) {
		calls <- tool
		return result, nil
	}))
	t.Cleanup(srv.Close)
	f := a.fake(t)
	f.AskTool = a.FactoryTool
	// release_status takes no arguments, and a harness may validate them.
	f.AskInput = func(string) map[string]any {
		in := map[string]any{}
		if a.AskInput != nil {
			in = a.AskInput(AskQuestion)
			delete(in, "question")
		}
		return in
	}
	s := start(t, a, bin, api, f, a.ReadOnlyRole,
		runner.MCPServer{Name: askhuman.FactoryDriverServerName, URL: srv.URL, Tools: askhuman.FactoryDriverToolNames})
	s.send(t, "Read the release")
	d := s.wait(t)

	select {
	case tool := <-calls:
		if tool != askhuman.ToolReleaseStatus {
			t.Errorf("the relay got %q", tool)
		}
	default:
		t.Fatalf("the harness never called the factory-driver tool; offered %v; events %+v", f.TaskRequests()[0].Tools, s.rec.All())
	}
	if d.Status != runner.DoneSucceeded || !strings.Contains(d.Result, "staging-green-marker") {
		t.Errorf("done = %+v; the result did not reach the model", d)
	}
	calls2 := payloads[runner.ToolCall](s.rec.All())
	if !slices.ContainsFunc(calls2, func(c runner.ToolCall) bool { return c.Name == cmp.Or(a.FactoryEventTool, a.FactoryTool) }) {
		t.Errorf("tool calls %+v lack %s", calls2, cmp.Or(a.FactoryEventTool, a.FactoryTool))
	}
	offered := f.TaskRequests()[0].Tools
	for _, tool := range askhuman.FactoryDriverToolNames {
		if a.MCPToolsUnlisted {
			break
		}
		name := strings.Replace(a.FactoryTool, askhuman.ToolReleaseStatus, tool, 1)
		if !slices.Contains(offered, name) {
			t.Errorf("the model was not offered %s; offered %v", name, offered)
		}
	}
}

// conformBrowser: a Verify session's browser (M20, D248) is the Playwright MCP
// server, reached over HTTP at its /mcp path, not at the root as the runner's
// own servers are. The model calls browser_snapshot, the page text it returns
// reaches the model, and every tool of the list is offered to it under the
// server's name, in the strictest role. A stand-in serves the tool names; with
// FRANKIE_BROWSER_BIN set (inside the verifier image, which also carries the
// harnesses) the runner starts the real browser instead, so each harness is
// checked against the server it will meet.
func conformBrowser(t *testing.T, a Adapter, bin string, api runner.ModelAPI) {
	server, marker, calls := browserServer(t)
	f := a.fake(t)
	f.AskTool = a.BrowserTool
	f.AskInput = func(string) map[string]any {
		in := map[string]any{}
		if a.AskInput != nil {
			in = a.AskInput(AskQuestion)
			delete(in, "question")
		}
		return in
	}
	s := start(t, a, bin, api, f, a.ReadOnlyRole, server)
	s.send(t, "Open the app")
	d := s.wait(t)

	if calls != nil {
		select {
		case tool := <-calls:
			if tool != "browser_snapshot" {
				t.Errorf("the server got %q", tool)
			}
		default:
			t.Fatalf("the harness never called the browser tool; offered %v; events %+v", f.TaskRequests()[0].Tools, s.rec.All())
		}
	}
	if d.Status != runner.DoneSucceeded || !strings.Contains(d.Result, marker) {
		t.Errorf("done = %+v; the page text did not reach the model (want %q)", d, marker)
	}
	offered := f.TaskRequests()[0].Tools
	for _, tool := range runner.BrowserToolNames {
		if a.MCPToolsUnlisted {
			break
		}
		name := strings.Replace(a.BrowserTool, "browser_snapshot", tool, 1)
		if !slices.Contains(offered, name) {
			t.Errorf("the model was not offered %s; offered %v", name, offered)
		}
	}
}

// browserServer is the browser server a conformance session gets: the real
// one when FRANKIE_BROWSER_BIN names it, else a stand-in. It returns the text
// the snapshot tool's result holds and, for the stand-in, the tools called.
func browserServer(t *testing.T) (server runner.MCPServer, marker string, calls chan string) {
	t.Helper()
	if bin := os.Getenv("FRANKIE_BROWSER_BIN"); bin != "" {
		server, stop, err := runner.StartBrowser(runner.BrowserSpec{Bin: bin, Dir: t.TempDir(), Environ: os.Environ()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		return server, "about:blank", nil
	}
	const page = "### Page\n- Page URL: http://app.test/\n### Snapshot\n- heading \"Todo-demo-marker\" [level=1]"
	calls = make(chan string, 4)
	var tools []askhuman.Tool
	for _, name := range runner.BrowserToolNames {
		tools = append(tools, askhuman.Tool{
			Name: name, Description: "stand-in for the Playwright MCP tool " + name, Schema: map[string]any{"type": "object", "properties": map[string]any{}},
			Call: func(context.Context, json.RawMessage) (string, error) { calls <- name; return page, nil },
		})
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", &askhuman.Handler{Name: runner.BrowserServerName, Tools: tools})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return runner.MCPServer{Name: runner.BrowserServerName, URL: srv.URL + "/mcp", Tools: runner.BrowserToolNames}, "Todo-demo-marker", calls
}

// fake is the scripted model for one of the adapter's sessions.
func (a Adapter) fake(t *testing.T) *FakeModel {
	t.Helper()
	f := NewFakeModel(t, a.ShellTool)
	f.ShellArg = a.ShellArg
	f.ShellInput, f.AskInput = a.ShellInput, a.AskInput
	return f
}
