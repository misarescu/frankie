package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/runner/workspace"
)

// publisher is the part of a prepared workspace the server uses after a session.
type publisher interface {
	Branch() string
	Publish(ctx context.Context) (workspace.Result, error)
}

func prepareWorkspace(ctx context.Context, cfg workspace.Config) (publisher, error) {
	return workspace.Prepare(ctx, cfg)
}

func prepareWorkspaces(ctx context.Context, cfgs []workspace.Config) (publisher, error) {
	return workspace.PrepareSet(ctx, cfgs)
}

var protoEventTypes = map[domain.EventType]runnerv1.EventType{
	domain.EventAssistantMessage: runnerv1.EventType_EVENT_TYPE_ASSISTANT_MESSAGE,
	domain.EventToolCall:         runnerv1.EventType_EVENT_TYPE_TOOL_CALL,
	domain.EventToolResult:       runnerv1.EventType_EVENT_TYPE_TOOL_RESULT,
	domain.EventFileDiff:         runnerv1.EventType_EVENT_TYPE_FILE_DIFF,
	domain.EventCommandOutput:    runnerv1.EventType_EVENT_TYPE_COMMAND_OUTPUT,
	domain.EventTokenUsage:       runnerv1.EventType_EVENT_TYPE_TOKEN_USAGE,
	domain.EventError:            runnerv1.EventType_EVENT_TYPE_ERROR,
	domain.EventDone:             runnerv1.EventType_EVENT_TYPE_DONE,
	domain.EventQuestion:         runnerv1.EventType_EVENT_TYPE_QUESTION,
	domain.EventOpenIssue:        runnerv1.EventType_EVENT_TYPE_OPEN_ISSUE,
	domain.EventFactoryCall:      runnerv1.EventType_EVENT_TYPE_FACTORY_CALL,
}

// Server implements RunnerService for a single session.
type Server struct {
	runnerv1.UnimplementedRunnerServiceServer

	harnesses map[runnerv1.Harness]Harness
	workdir   string
	// root holds the checkouts of a request with several workspaces, and is the
	// harness's directory then; workdir is the one checkout of a request with one.
	root string
	now  func() time.Time
	tick time.Duration // watchdog resolution

	prepare        func(context.Context, workspace.Config) (publisher, error)
	prepareAll     func(context.Context, []workspace.Config) (publisher, error)
	publishTimeout time.Duration

	// cgroupDir is the cgroup the session's usage is read from (M21, D275);
	// empty means the runner's own, found in /proc/self/cgroup. sampleEvery is
	// the interval between samples (defaultSampleEvery when zero).
	cgroupDir   string
	sampleEvery time.Duration

	// BrowserBin is the image's frankie-browser executable (--browser-bin); a
	// Verify session that asks for a browser fails to start without it (M20,
	// D248).
	BrowserBin string
	// browser starts the session's browser; tests replace it.
	browser func(BrowserSpec) (MCPServer, func(), error)
	// evidenceDir is where ReadFile takes a relative path from, EvidenceDir in a
	// pod; tests use a directory of their own.
	evidenceDir string

	mu        sync.Mutex
	starting  bool
	sessionID string
	session   Session
	log       *EventLog
	prompted  bool
	questions *questions    // nil unless the session offers ask_human
	issues    *openIssues   // nil unless the session offers open_issue
	factory   *factoryCalls // nil unless the session offers factory-driver
}

// NewServer returns a runner whose harness works in workdir, or, when a
// request has several workspaces, in workdir's parent with a checkout in each
// of its subdirectories.
func NewServer(workdir string, harnesses map[runnerv1.Harness]Harness) *Server {
	return &Server{harnesses: harnesses, workdir: workdir, root: filepath.Dir(workdir), now: time.Now, tick: time.Second,
		prepare: prepareWorkspace, prepareAll: prepareWorkspaces, publishTimeout: 10 * time.Minute, browser: StartBrowser, evidenceDir: EvidenceDir}
}

// Start launches the harness session.
func (s *Server) Start(ctx context.Context, req *runnerv1.StartRequest) (*runnerv1.StartResponse, error) {
	h, ok := s.harnesses[req.GetHarness()]
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "unsupported harness %s", req.GetHarness())
	}
	timeout, err := durationArg("timeout", req.GetTimeout())
	if err != nil {
		return nil, err
	}
	idle, err := durationArg("idle_timeout", req.GetIdleTimeout())
	if err != nil {
		return nil, err
	}
	if req.GetMaxTurns() < 0 {
		return nil, status.Error(codes.InvalidArgument, "max_turns must be >= 0")
	}
	verify := req.GetVerify()
	if err := ValidateVerifyEnv(verify.GetEnv()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if verify.GetBrowser() && s.BrowserBin == "" {
		return nil, status.Error(codes.FailedPrecondition, "the session asks for a browser, which this image does not carry (use the verifier image)")
	}

	// Hold the lock only to claim the runner, not during the clone.
	s.mu.Lock()
	if s.session != nil || s.starting {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "a session was already started on this runner")
	}
	s.starting = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.starting = false
		s.mu.Unlock()
	}()

	// The pod's usage is sampled from here, so the clone counts, to the done
	// event (M21, D275). A start that fails stops it.
	sampler := StartSampler(cmp.Or(s.cgroupDir, CgroupDir()), s.sampleEvery)
	sampling := true
	defer func() {
		if sampling {
			sampler.Stop()
		}
	}()

	var ws publisher
	workdir := s.workdir
	switch {
	case len(req.GetWorkspaces()) > 0:
		cfgs, err := workspaceConfigs(s.root, req.GetWorkspaces())
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "workspaces: %v", err)
		}
		if ws, err = s.prepareAll(ctx, cfgs); err != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "prepare workspace: %v", err)
		}
		workdir = s.root
	case req.GetWorkspace() != nil:
		if ws, err = s.prepare(ctx, workspaceConfig(s.workdir, req.GetWorkspace())); err != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "prepare workspace: %v", err)
		}
	}

	log := NewEventLog(s.now)
	// A Verify session's credentials may be printed by the agent's commands:
	// they are replaced in every event (M20, D248).
	log.Redact(verify.GetEnv())
	emit := func(t domain.EventType, p any) {
		if d, ok := p.(Done); ok && t == domain.EventDone {
			if ws != nil {
				d = s.publish(ws, log, d)
			}
			d.Usage = sampler.Stop()
			p = d
		}
		log.Append(t, p)
	}
	cfg := SessionConfig{
		Workdir:      workdir,
		Model:        req.GetModel(),
		SystemPrompt: req.GetSystemPrompt(),
		Env:          sessionEnv(req.GetEnv(), verify.GetEnv()),
		MaxTurns:     int(req.GetMaxTurns()),
		AllowedTools: req.GetAllowedTools(),
		Gateway:      gatewayConfig(req.GetGateway()),
	}
	ended := make(chan struct{})
	var qs *questions
	var is *openIssues
	var fc *factoryCalls
	var stops []func() // the session's MCP servers
	stopAll := func() {
		for _, stop := range stops {
			stop()
		}
	}
	if req.GetAskHuman() || req.GetOpenIssue() {
		handler := &askhuman.Handler{}
		var tools []string
		if req.GetAskHuman() {
			qs = newQuestions(log, ended, s.now)
			handler.Ask, tools = qs.ask, append(tools, askhuman.ToolName)
		}
		if req.GetOpenIssue() {
			is = newOpenIssues(log, ended)
			handler.OpenIssue, tools = is.open, append(tools, askhuman.OpenIssueToolName)
		}
		server, stop, err := serveTools(handler, tools)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "frankie tools server: %v", err)
		}
		cfg.MCPServers, stops = append(cfg.MCPServers, server), append(stops, stop)
	}
	if req.GetFactoryDriver() || verify != nil {
		// The relay that serves the factory-driver server (M17, D211) and the
		// verify server (M20, D249): one mechanism, which a tool needs nothing of.
		fc = newFactoryCalls(log, ended)
	}
	if req.GetFactoryDriver() {
		// A second server, named for what it reaches: the factory (M17, D211).
		server, stop, err := serveTools(askhuman.FactoryDriverHandler(fc.call), askhuman.FactoryDriverToolNames)
		if err != nil {
			stopAll()
			return nil, status.Errorf(codes.Internal, "factory-driver server: %v", err)
		}
		cfg.MCPServers, stops = append(cfg.MCPServers, server), append(stops, stop)
	}
	if verify != nil {
		// A Verify session saves evidence and reads the known findings through
		// the control plane (M20, D249).
		server, stop, err := serveTools(askhuman.VerifyHandler(fc.call), askhuman.VerifyToolNames)
		if err != nil {
			stopAll()
			return nil, status.Errorf(codes.Internal, "verify server: %v", err)
		}
		cfg.MCPServers, stops = append(cfg.MCPServers, server), append(stops, stop)
	}
	if verify.GetBrowser() {
		server, stop, err := s.browser(BrowserSpec{Bin: s.BrowserBin, Dir: EvidenceDir, Images: verify.GetBrowserImages(), Environ: os.Environ(), Secrets: verify.GetEnv()})
		if err != nil {
			stopAll()
			return nil, status.Errorf(codes.Internal, "browser: %v", err)
		}
		cfg.MCPServers, stops = append(cfg.MCPServers, server), append(stops, stop)
	}
	// The session outlives this RPC, so it must not inherit its cancellation.
	sess, err := h.Start(context.WithoutCancel(ctx), cfg, emit)
	if err != nil {
		stopAll()
		return nil, status.Errorf(codes.Internal, "start harness: %v", err)
	}
	sampling = false // done stops it, or the session's end does
	go func() {
		<-sess.Done()
		sampler.Stop()
		close(ended)
		stopAll()
	}()
	s.mu.Lock()
	s.sessionID = domain.NewID().String()
	s.session, s.log, s.questions, s.issues, s.factory = sess, log, qs, is, fc
	id := s.sessionID
	s.mu.Unlock()
	go s.watch(sess, log, qs, timeout, idle)
	return &runnerv1.StartResponse{SessionId: id}, nil
}

// sessionEnv is the environment the harness process gets: the request's, and
// a Verify session's credentials, which cannot replace one of the request's
// (ValidateVerifyEnv keeps them off the names the runner sets).
func sessionEnv(env, verify map[string]string) map[string]string {
	if len(verify) == 0 {
		return env
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, verify)
	return out
}

// publish pushes the workspace of a succeeded session and records the outcome on
// its done event. File diffs are appended first, so done stays the last event.
// Failed, aborted and timed-out sessions push nothing.
func (s *Server) publish(ws publisher, log *EventLog, d Done) Done {
	if d.Status != DoneSucceeded {
		return d
	}
	d.Branch = ws.Branch()
	ctx, cancel := context.WithTimeout(context.Background(), s.publishTimeout)
	defer cancel()
	res, err := ws.Publish(ctx)
	d.Repos = res.Repos // also after a failed push: which repositories did get pushed
	if err != nil {
		log.Append(domain.EventError, Error{Message: "publishing the workspace failed", Detail: err.Error()})
		d.Status, d.Reason = DoneFailed, "push failed: "+err.Error()
		return d
	}
	for _, fd := range res.Diffs {
		log.Append(domain.EventFileDiff, fd)
	}
	if res.Truncated {
		log.Append(domain.EventError, Error{Message: "file diffs truncated", Detail: fmt.Sprintf("only the first %d changed files are reported", len(res.Diffs))})
	}
	d.CommitSHA, d.Pushed = res.CommitSHA, res.Pushed
	return d
}

// workspaceConfig is the checkout of one workspace in dir.
func workspaceConfig(dir string, w *runnerv1.Workspace) workspace.Config {
	return workspace.Config{
		Dir: dir, CloneURL: w.GetCloneUrl(), Token: w.GetToken(),
		BaseRef: w.GetBaseRef(), Branch: w.GetBranch(), CommitMessage: w.GetCommitMessage(),
		AuthorName: w.GetAuthorName(), AuthorEmail: w.GetAuthorEmail(),
		ReadOnly: w.GetReadOnly(), CompareRef: w.GetCompareRef(),
	}
}

// workspaceConfigs is the checkouts of several workspaces, each in its dir
// under root.
func workspaceConfigs(root string, ws []*runnerv1.Workspace) ([]workspace.Config, error) {
	cfgs := make([]workspace.Config, 0, len(ws))
	for i, w := range ws {
		if err := workspace.ValidDir(w.GetDir()); err != nil {
			return nil, fmt.Errorf("workspace %d: %w", i, err)
		}
		cfgs = append(cfgs, workspaceConfig(filepath.Join(root, w.GetDir()), w))
	}
	return cfgs, nil
}

// durationArg converts an optional, non-negative Duration field; unset means zero.
func durationArg(name string, d *durationpb.Duration) (time.Duration, error) {
	if d == nil {
		return 0, nil
	}
	if err := d.CheckValid(); err != nil || d.AsDuration() < 0 {
		return 0, status.Errorf(codes.InvalidArgument, "invalid %s", name)
	}
	return d.AsDuration(), nil
}

// Prompt sends the task. It is accepted once.
func (s *Server) Prompt(_ context.Context, req *runnerv1.PromptRequest) (*runnerv1.PromptResponse, error) {
	if req.GetText() == "" {
		return nil, status.Error(codes.InvalidArgument, "empty prompt")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.session == nil:
		return nil, status.Error(codes.FailedPrecondition, "no session; call Start first")
	case s.prompted:
		return nil, status.Error(codes.FailedPrecondition, "already prompted; use Steer for further messages")
	}
	if err := sendErr(s.session.Send(req.GetText())); err != nil {
		return nil, err
	}
	s.prompted = true
	return &runnerv1.PromptResponse{}, nil
}

// Steer injects a message into the running session.
func (s *Server) Steer(_ context.Context, req *runnerv1.SteerRequest) (*runnerv1.SteerResponse, error) {
	if req.GetText() == "" {
		return nil, status.Error(codes.InvalidArgument, "empty steer message")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.prompted {
		return nil, status.Error(codes.FailedPrecondition, "session has not been prompted")
	}
	if err := sendErr(s.session.Send(req.GetText())); err != nil {
		return nil, err
	}
	return &runnerv1.SteerResponse{}, nil
}

func sendErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSessionFinished):
		return status.Error(codes.FailedPrecondition, "session finished")
	default:
		return status.Errorf(codes.Internal, "send to harness: %v", err)
	}
}

// Answer delivers a person's answer to a question the agent asked.
func (s *Server) Answer(_ context.Context, req *runnerv1.AnswerRequest) (*runnerv1.AnswerResponse, error) {
	if req.GetQuestionId() == "" || req.GetText() == "" {
		return nil, status.Error(codes.InvalidArgument, "question_id and text are required")
	}
	s.mu.Lock()
	qs := s.questions
	s.mu.Unlock()
	if qs == nil {
		return nil, status.Error(codes.FailedPrecondition, "the session does not offer ask_human")
	}
	if err := qs.answer(req.GetQuestionId(), req.GetText()); err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	return &runnerv1.AnswerResponse{}, nil
}

// IssueOpened delivers the control plane's outcome to an open-issue request.
func (s *Server) IssueOpened(_ context.Context, req *runnerv1.IssueOpenedRequest) (*runnerv1.IssueOpenedResponse, error) {
	if req.GetRequestId() == "" || (req.GetKey() == "") == (req.GetError() == "") {
		return nil, status.Error(codes.InvalidArgument, "request_id and exactly one of key and error are required")
	}
	s.mu.Lock()
	is := s.issues
	s.mu.Unlock()
	if is == nil {
		return nil, status.Error(codes.FailedPrecondition, "the session does not offer open_issue")
	}
	if err := is.resolve(req.GetRequestId(), askhuman.Opened{Key: req.GetKey(), URL: req.GetUrl()}, req.GetError()); err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	return &runnerv1.IssueOpenedResponse{}, nil
}

// ToolResult delivers the control plane's result to a call of a factory-driver
// or verify tool.
func (s *Server) ToolResult(_ context.Context, req *runnerv1.ToolResultRequest) (*runnerv1.ToolResultResponse, error) {
	if req.GetRequestId() == "" || (req.GetResult() == "") == (req.GetError() == "") {
		return nil, status.Error(codes.InvalidArgument, "request_id and exactly one of result and error are required")
	}
	s.mu.Lock()
	fc := s.factory
	s.mu.Unlock()
	if fc == nil {
		return nil, status.Error(codes.FailedPrecondition, "the session does not offer the factory-driver or verify server")
	}
	if err := fc.resolve(req.GetRequestId(), req.GetResult(), req.GetError()); err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	return &runnerv1.ToolResultResponse{}, nil
}

// Abort stops the session.
func (s *Server) Abort(_ context.Context, req *runnerv1.AbortRequest) (*runnerv1.AbortResponse, error) {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess == nil {
		return nil, status.Error(codes.FailedPrecondition, "no session")
	}
	reason := req.GetReason()
	if reason == "" {
		reason = "aborted by control plane"
	}
	sess.Abort(DoneAborted, reason)
	return &runnerv1.AbortResponse{}, nil
}

// Events streams the session's events from after_seq until done.
func (s *Server) Events(req *runnerv1.EventsRequest, stream runnerv1.RunnerService_EventsServer) error {
	s.mu.Lock()
	log := s.log
	s.mu.Unlock()
	if log == nil {
		return status.Error(codes.FailedPrecondition, "no session")
	}
	return log.Follow(stream.Context(), req.GetAfterSeq(), func(e Event) error {
		return stream.Send(&runnerv1.EventsResponse{Event: &runnerv1.Event{
			Seq:     e.Seq,
			Time:    timestamppb.New(e.Time),
			Type:    protoEventTypes[e.Type],
			Payload: e.Payload,
		}})
	})
}

// watch enforces the wall-clock and idle timeouts (FR-AG-3). Idle time does
// not run while an ask-human question waits for a person.
func (s *Server) watch(sess Session, log *EventLog, qs *questions, timeout, idle time.Duration) {
	if timeout <= 0 && idle <= 0 {
		return
	}
	start := s.now()
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-sess.Done():
			return
		case <-ticker.C:
			now := s.now()
			if timeout > 0 && now.Sub(start) >= timeout {
				sess.Abort(DoneTimeout, fmt.Sprintf("wall-clock timeout after %s", timeout))
				return
			}
			last := log.LastActivity()
			if qs != nil {
				waiting, resolved := qs.waiting()
				if waiting {
					continue
				}
				if resolved.After(last) {
					last = resolved
				}
			}
			if idle > 0 && now.Sub(last) >= idle {
				sess.Abort(DoneTimeout, fmt.Sprintf("no harness output for %s", idle))
				return
			}
		}
	}
}

// gatewayConfig converts StartRequest.gateway; nil gives the zero Gateway.
func gatewayConfig(g *runnerv1.Gateway) Gateway {
	out := Gateway{BaseURL: g.GetBaseUrl(), APIKey: g.GetApiKey()}
	switch g.GetApi() {
	case runnerv1.ModelAPI_MODEL_API_ANTHROPIC:
		out.API = ModelAPIAnthropic
	case runnerv1.ModelAPI_MODEL_API_OPENAI:
		out.API = ModelAPIOpenAI
	case runnerv1.ModelAPI_MODEL_API_GEMINI:
		out.API = ModelAPIGemini
	}
	return out
}

// serveTools serves an MCP endpoint, the frankie server or factory-driver, with
// the tools the handler offers, on a loopback port for the session's harness, and returns it as the
// harness sees it.
func serveTools(handler *askhuman.Handler, tools []string) (MCPServer, func(), error) {
	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return MCPServer{}, nil, err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return MCPServer{Name: cmp.Or(handler.Name, askhuman.ServerName), URL: "http://" + lis.Addr().String(), Tools: tools}, stop, nil
}
