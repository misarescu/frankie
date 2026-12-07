package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner/workspace"
)

// fakeHarness answers every message with an assistant_message and only ends
// the session on Abort or finish.
type fakeHarness struct {
	mu       sync.Mutex
	sessions []*fakeSession
	cfg      SessionConfig
}

func (h *fakeHarness) Start(_ context.Context, cfg SessionConfig, emit Emit) (Session, error) {
	s := &fakeSession{emit: emit, done: make(chan struct{})}
	h.mu.Lock()
	h.sessions = append(h.sessions, s)
	h.cfg = cfg
	h.mu.Unlock()
	return s, nil
}

type fakeSession struct {
	emit Emit
	once sync.Once
	done chan struct{}
	mu   sync.Mutex
	sent []string
}

func (s *fakeSession) Send(text string) error {
	select {
	case <-s.done:
		return ErrSessionFinished
	default:
	}
	s.mu.Lock()
	s.sent = append(s.sent, text)
	s.mu.Unlock()
	s.emit(domain.EventAssistantMessage, AssistantMessage{Text: "got: " + text})
	return nil
}

func (s *fakeSession) finish(status DoneStatus, reason string) {
	s.once.Do(func() {
		s.emit(domain.EventDone, Done{Status: status, Reason: reason})
		close(s.done)
	})
}

func (s *fakeSession) Abort(status DoneStatus, reason string) { s.finish(status, reason) }
func (s *fakeSession) Done() <-chan struct{}                  { return s.done }

func newTestClient(t *testing.T, srv *Server) runnerv1.RunnerServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return runnerv1.NewRunnerServiceClient(conn)
}

func newTestRunner(t *testing.T) (runnerv1.RunnerServiceClient, *fakeHarness) {
	t.Helper()
	h := &fakeHarness{}
	srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
	srv.tick = 10 * time.Millisecond
	return newTestClient(t, srv), h
}

func wantCode(t *testing.T, err error, code codes.Code) {
	t.Helper()
	if status.Code(err) != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

func readAll(t *testing.T, c runnerv1.RunnerServiceClient, afterSeq int64) []*runnerv1.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := c.Events(ctx, &runnerv1.EventsRequest{AfterSeq: afterSeq})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var out []*runnerv1.Event
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		out = append(out, resp.GetEvent())
	}
}

func donePayload(t *testing.T, events []*runnerv1.Event) Done {
	t.Helper()
	last := events[len(events)-1]
	if last.GetType() != runnerv1.EventType_EVENT_TYPE_DONE {
		t.Fatalf("last event is %s, want DONE", last.GetType())
	}
	var d Done
	if err := json.Unmarshal(last.GetPayload(), &d); err != nil {
		t.Fatalf("decode done: %v", err)
	}
	return d
}

func TestRunnerLifecycle(t *testing.T) {
	c, h := newTestRunner(t)
	ctx := t.Context()

	_, err := c.Prompt(ctx, &runnerv1.PromptRequest{Text: "x"})
	wantCode(t, err, codes.FailedPrecondition)
	stream, err := c.Events(ctx, &runnerv1.EventsRequest{})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	_, err = stream.Recv() // server-streaming errors surface on the first Recv
	wantCode(t, err, codes.FailedPrecondition)

	_, err = c.Start(ctx, &runnerv1.StartRequest{})
	wantCode(t, err, codes.InvalidArgument) // unspecified harness
	_, err = c.Start(ctx, &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Timeout: durationpb.New(-time.Second)})
	wantCode(t, err, codes.InvalidArgument)

	resp, err := c.Start(ctx, &runnerv1.StartRequest{
		StepRunId: "step-1", Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Model: "opus", SystemPrompt: "you are a coder", MaxTurns: 9,
		Env: map[string]string{"ANTHROPIC_BASE_URL": "http://gateway"}, AllowedTools: []string{"read", "bash:readonly"},
	})
	if err != nil || resp.GetSessionId() == "" {
		t.Fatalf("Start = %v, %v", resp, err)
	}
	if h.cfg.Workdir != "/workspace" || h.cfg.Model != "opus" || h.cfg.MaxTurns != 9 || h.cfg.Env["ANTHROPIC_BASE_URL"] != "http://gateway" ||
		!slices.Equal(h.cfg.AllowedTools, []string{"read", "bash:readonly"}) {
		t.Errorf("harness config = %+v", h.cfg)
	}
	_, err = c.Start(ctx, &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE})
	wantCode(t, err, codes.FailedPrecondition) // one session per runner

	_, err = c.Steer(ctx, &runnerv1.SteerRequest{Text: "early"})
	wantCode(t, err, codes.FailedPrecondition) // steer needs a prompt first
	_, err = c.Prompt(ctx, &runnerv1.PromptRequest{})
	wantCode(t, err, codes.InvalidArgument)

	if _, err := c.Prompt(ctx, &runnerv1.PromptRequest{Text: "build it"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	_, err = c.Prompt(ctx, &runnerv1.PromptRequest{Text: "again"})
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := c.Steer(ctx, &runnerv1.SteerRequest{Text: "and test it"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}

	h.sessions[0].finish(DoneSucceeded, "")
	events := readAll(t, c, 0)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3: %v", len(events), events)
	}
	for i, e := range events {
		if e.GetSeq() != int64(i+1) || e.GetTime() == nil {
			t.Errorf("event %d: seq %d time %v", i, e.GetSeq(), e.GetTime())
		}
	}
	if d := donePayload(t, events); d.Status != DoneSucceeded {
		t.Errorf("done = %+v", d)
	}

	// Resume after a seen seq replays only what follows.
	resumed := readAll(t, c, 2)
	if len(resumed) != 1 || resumed[0].GetSeq() != 3 {
		t.Errorf("resume after 2 = %v", resumed)
	}
	_, err = c.Steer(ctx, &runnerv1.SteerRequest{Text: "too late"})
	wantCode(t, err, codes.FailedPrecondition)
}

// A follower that connects before events exist receives them live, then the stream ends.
func TestRunnerEventsFollowLive(t *testing.T) {
	c, h := newTestRunner(t)
	ctx := t.Context()
	if _, err := c.Start(ctx, &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := make(chan []*runnerv1.Event)
	go func() { got <- readAll(t, c, 0) }()
	time.Sleep(50 * time.Millisecond)
	if _, err := c.Prompt(ctx, &runnerv1.PromptRequest{Text: "live"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	h.sessions[0].finish(DoneSucceeded, "")
	select {
	case events := <-got:
		if len(events) != 2 || events[0].GetType() != runnerv1.EventType_EVENT_TYPE_ASSISTANT_MESSAGE {
			t.Errorf("events = %v", events)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("live stream did not end after done")
	}
}

func TestRunnerAbort(t *testing.T) {
	c, _ := newTestRunner(t)
	ctx := t.Context()
	_, err := c.Abort(ctx, &runnerv1.AbortRequest{})
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := c.Start(ctx, &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := c.Abort(ctx, &runnerv1.AbortRequest{}); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	d := donePayload(t, readAll(t, c, 0))
	if d.Status != DoneAborted || d.Reason != "aborted by control plane" {
		t.Errorf("done = %+v", d)
	}
}

// FR-AG-3: wall-clock and idle timeouts end the session with status timeout.
func TestRunnerTimeouts(t *testing.T) {
	tests := []struct {
		name       string
		req        *runnerv1.StartRequest
		keepBusy   bool
		wantReason string
	}{
		{name: "idle", req: &runnerv1.StartRequest{IdleTimeout: durationpb.New(100 * time.Millisecond)},
			wantReason: "no harness output"},
		{name: "wall-clock despite activity", req: &runnerv1.StartRequest{
			Timeout: durationpb.New(300 * time.Millisecond), IdleTimeout: durationpb.New(time.Hour)},
			keepBusy: true, wantReason: "wall-clock timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestRunner(t)
			ctx := t.Context()
			tt.req.Harness = runnerv1.Harness_HARNESS_CLAUDE_CODE
			if _, err := c.Start(ctx, tt.req); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if _, err := c.Prompt(ctx, &runnerv1.PromptRequest{Text: "go"}); err != nil {
				t.Fatalf("Prompt: %v", err)
			}
			if tt.keepBusy {
				go func() {
					for range 100 {
						if _, err := c.Steer(context.Background(), &runnerv1.SteerRequest{Text: "busy"}); err != nil {
							return
						}
						time.Sleep(20 * time.Millisecond)
					}
				}()
			}
			start := time.Now()
			d := donePayload(t, readAll(t, c, 0))
			if d.Status != DoneTimeout || !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("done = %+v; want timeout %q", d, tt.wantReason)
			}
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("timeout took %s", elapsed)
			}
		})
	}
}

func TestEveryRunnerEventTypeHasAProtoType(t *testing.T) {
	for _, typ := range []domain.EventType{
		domain.EventAssistantMessage, domain.EventToolCall, domain.EventToolResult, domain.EventFileDiff,
		domain.EventCommandOutput, domain.EventTokenUsage, domain.EventError, domain.EventDone,
	} {
		if pt, ok := protoEventTypes[typ]; !ok || pt == runnerv1.EventType_EVENT_TYPE_UNSPECIFIED {
			t.Errorf("%s has no proto event type", typ)
		}
	}
}

type fakePublisher struct {
	mu    sync.Mutex
	cfg   workspace.Config
	res   workspace.Result
	err   error
	calls int
}

func (f *fakePublisher) Branch() string { return f.cfg.Branch }

func (f *fakePublisher) Publish(context.Context) (workspace.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.res, f.err
}

func (f *fakePublisher) publishCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// newWorkspaceRunner returns a runner whose workspace preparation is faked.
func newWorkspaceRunner(t *testing.T, pub *fakePublisher, prepareErr error) (runnerv1.RunnerServiceClient, *fakeHarness) {
	t.Helper()
	h := &fakeHarness{}
	srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
	srv.tick = 10 * time.Millisecond
	srv.prepare = func(_ context.Context, cfg workspace.Config) (publisher, error) {
		if prepareErr != nil {
			return nil, prepareErr
		}
		pub.cfg = cfg
		return pub, nil
	}
	return newTestClient(t, srv), h
}

var testWorkspace = &runnerv1.Workspace{
	CloneUrl: "http://controlplane:8081/git/misarescu/toy.git", Token: "fgp1.t.s",
	BaseRef: "agent/frk-42/fix", Branch: "agent/frk-42/fix", CommitMessage: "frk-42: changes",
	AuthorName: "frankie-agent", AuthorEmail: "agent@frankie.invalid", CompareRef: "main",
}

func startWithWorkspace(t *testing.T, c runnerv1.RunnerServiceClient) {
	t.Helper()
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Workspace: testWorkspace}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := c.Prompt(t.Context(), &runnerv1.PromptRequest{Text: "fix it"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
}

func eventTypes(events []*runnerv1.Event) []runnerv1.EventType {
	out := make([]runnerv1.EventType, 0, len(events))
	for _, e := range events {
		out = append(out, e.GetType())
	}
	return out
}

// FR-SB-6: a succeeded session's workspace is pushed; file diffs precede done.
func TestRunnerPublishesWorkspaceOnSuccess(t *testing.T) {
	pub := &fakePublisher{res: workspace.Result{CommitSHA: "abc123", Pushed: true, Diffs: []workspace.FileDiff{
		{Path: "a.go", Diff: "+a"}, {Path: "b.go", Diff: "+b"}}}}
	c, h := newWorkspaceRunner(t, pub, nil)
	startWithWorkspace(t, c)
	want := workspace.Config{Dir: "/workspace", CloneURL: testWorkspace.GetCloneUrl(), Token: testWorkspace.GetToken(),
		BaseRef: "agent/frk-42/fix", Branch: "agent/frk-42/fix", CommitMessage: "frk-42: changes",
		AuthorName: "frankie-agent", AuthorEmail: "agent@frankie.invalid", CompareRef: "main"}
	if pub.cfg != want {
		t.Errorf("workspace config = %+v, want %+v", pub.cfg, want)
	}

	h.sessions[0].finish(DoneSucceeded, "")
	events := readAll(t, c, 0)
	wantTypes := []runnerv1.EventType{runnerv1.EventType_EVENT_TYPE_ASSISTANT_MESSAGE, runnerv1.EventType_EVENT_TYPE_FILE_DIFF,
		runnerv1.EventType_EVENT_TYPE_FILE_DIFF, runnerv1.EventType_EVENT_TYPE_DONE}
	if got := eventTypes(events); !slices.Equal(got, wantTypes) {
		t.Fatalf("event types = %v, want %v", got, wantTypes)
	}
	var diff workspace.FileDiff
	if err := json.Unmarshal(events[1].GetPayload(), &diff); err != nil || diff.Path != "a.go" {
		t.Errorf("file_diff payload = %s, %v", events[1].GetPayload(), err)
	}
	d := donePayload(t, events)
	if d.Status != DoneSucceeded || d.Branch != "agent/frk-42/fix" || d.CommitSHA != "abc123" || !d.Pushed {
		t.Errorf("done = %+v", d)
	}
	if pub.publishCalls() != 1 {
		t.Errorf("Publish called %d times", pub.publishCalls())
	}
}

// Failed, aborted and timed-out sessions push nothing.
func TestRunnerDoesNotPublishUnsuccessfulSessions(t *testing.T) {
	for _, st := range []DoneStatus{DoneFailed, DoneAborted, DoneTimeout} {
		t.Run(string(st), func(t *testing.T) {
			pub := &fakePublisher{}
			c, h := newWorkspaceRunner(t, pub, nil)
			startWithWorkspace(t, c)
			h.sessions[0].finish(st, "it went wrong")
			d := donePayload(t, readAll(t, c, 0))
			if d.Status != st || d.Pushed || d.CommitSHA != "" || pub.publishCalls() != 0 {
				t.Errorf("done = %+v, publish calls %d", d, pub.publishCalls())
			}
		})
	}
}

func TestRunnerPushFailureFailsTheSession(t *testing.T) {
	pub := &fakePublisher{err: errors.New("non-fast-forward")}
	c, h := newWorkspaceRunner(t, pub, nil)
	startWithWorkspace(t, c)
	h.sessions[0].finish(DoneSucceeded, "")
	events := readAll(t, c, 0)
	d := donePayload(t, events)
	if d.Status != DoneFailed || !strings.Contains(d.Reason, "push failed: non-fast-forward") || d.Pushed {
		t.Errorf("done = %+v", d)
	}
	if got := events[len(events)-2].GetType(); got != runnerv1.EventType_EVENT_TYPE_ERROR {
		t.Errorf("event before done = %s, want ERROR", got)
	}
}

func TestRunnerReportsTruncatedDiffs(t *testing.T) {
	pub := &fakePublisher{res: workspace.Result{CommitSHA: "abc", Pushed: true, Truncated: true,
		Diffs: []workspace.FileDiff{{Path: "a", Diff: "+"}}}}
	c, h := newWorkspaceRunner(t, pub, nil)
	startWithWorkspace(t, c)
	h.sessions[0].finish(DoneSucceeded, "")
	events := readAll(t, c, 0)
	if got := events[len(events)-2].GetType(); got != runnerv1.EventType_EVENT_TYPE_ERROR {
		t.Errorf("event before done = %s, want ERROR about truncation", got)
	}
	if d := donePayload(t, events); d.Status != DoneSucceeded {
		t.Errorf("truncation must not fail the session: %+v", d)
	}
}

// A failed clone fails Start and leaves the runner free for a retry.
func TestRunnerWorkspacePrepareFailure(t *testing.T) {
	c, _ := newWorkspaceRunner(t, &fakePublisher{}, errors.New("clone: authentication failed"))
	_, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Workspace: testWorkspace})
	wantCode(t, err, codes.FailedPrecondition)
	if !strings.Contains(err.Error(), "authentication failed") {
		t.Errorf("err = %v", err)
	}
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
		t.Errorf("Start after a failed prepare: %v", err)
	}
}

// newWorkspacesRunner returns a runner whose workdir is /workspace/repo, as in
// a pod, and whose workspace preparation is faked.
func newWorkspacesRunner(t *testing.T, pub *fakePublisher) (runnerv1.RunnerServiceClient, *fakeHarness, *[]workspace.Config) {
	t.Helper()
	h := &fakeHarness{}
	srv := NewServer("/workspace/repo", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
	srv.tick = 10 * time.Millisecond
	var prepared []workspace.Config
	srv.prepare = func(_ context.Context, cfg workspace.Config) (publisher, error) {
		prepared = append(prepared, cfg)
		return pub, nil
	}
	srv.prepareAll = func(_ context.Context, cfgs []workspace.Config) (publisher, error) {
		prepared, pub.cfg = cfgs, cfgs[0]
		return pub, nil
	}
	return newTestClient(t, srv), h, &prepared
}

func workspaceIn(dir string) *runnerv1.Workspace {
	w := proto.Clone(testWorkspace).(*runnerv1.Workspace)
	w.Dir, w.CloneUrl = dir, "http://controlplane:8081/git/misarescu/"+dir+".git"
	return w
}

// M15: with several workspaces each is cloned under the workspace root, the
// harness works in the root, and done lists each repository.
func TestRunnerWorkspacesAreCheckedOutSideBySide(t *testing.T) {
	pub := &fakePublisher{res: workspace.Result{CommitSHA: "api1", Pushed: true, Repos: []workspace.RepoResult{
		{Dir: "api", Branch: "agent/frk-42/fix", CommitSHA: "api1", Pushed: true},
		{Dir: "web", Branch: "agent/frk-42/fix", CommitSHA: "web0"}}}}
	c, h, prepared := newWorkspacesRunner(t, pub)
	req := &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Workspaces: []*runnerv1.Workspace{workspaceIn("api"), workspaceIn("web")}}
	if _, err := c.Start(t.Context(), req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := c.Prompt(t.Context(), &runnerv1.PromptRequest{Text: "fix it"}); err != nil {
		t.Fatal(err)
	}
	if len(*prepared) != 2 || (*prepared)[0].Dir != "/workspace/api" || (*prepared)[1].Dir != "/workspace/web" ||
		(*prepared)[1].CloneURL != "http://controlplane:8081/git/misarescu/web.git" || (*prepared)[1].CompareRef != "main" {
		t.Errorf("prepared = %+v", *prepared)
	}
	if h.cfg.Workdir != "/workspace" {
		t.Errorf("harness workdir = %q, want the root", h.cfg.Workdir)
	}

	h.sessions[0].finish(DoneSucceeded, "")
	d := donePayload(t, readAll(t, c, 0))
	want := []workspace.RepoResult{{Dir: "api", Branch: "agent/frk-42/fix", CommitSHA: "api1", Pushed: true}, {Dir: "web", Branch: "agent/frk-42/fix", CommitSHA: "web0"}}
	if d.Status != DoneSucceeded || d.Branch != "agent/frk-42/fix" || d.CommitSHA != "api1" || !d.Pushed || !slices.Equal(d.Repos, want) {
		t.Errorf("done = %+v", d)
	}
}

// The old single workspace keeps working in the runner's workdir, whatever
// the root is.
func TestRunnerSingleWorkspaceKeepsItsWorkdir(t *testing.T) {
	c, h, prepared := newWorkspacesRunner(t, &fakePublisher{})
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Workspace: testWorkspace}); err != nil {
		t.Fatal(err)
	}
	if len(*prepared) != 1 || (*prepared)[0].Dir != "/workspace/repo" || h.cfg.Workdir != "/workspace/repo" {
		t.Errorf("prepared %+v, harness workdir %q", *prepared, h.cfg.Workdir)
	}
	h.sessions[0].finish(DoneSucceeded, "")
	if d := donePayload(t, readAll(t, c, 0)); d.Repos != nil {
		t.Errorf("done lists repositories for a single workspace: %+v", d)
	}
}

// A request that carries both gets the several.
func TestRunnerWorkspacesWinOverWorkspace(t *testing.T) {
	c, h, prepared := newWorkspacesRunner(t, &fakePublisher{})
	req := &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Workspace: testWorkspace,
		Workspaces: []*runnerv1.Workspace{workspaceIn("api")}}
	if _, err := c.Start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if len(*prepared) != 1 || (*prepared)[0].Dir != "/workspace/api" || h.cfg.Workdir != "/workspace" {
		t.Errorf("prepared %+v, harness workdir %q", *prepared, h.cfg.Workdir)
	}
}

func TestRunnerRefusesWorkspacesWithoutAUsableDir(t *testing.T) {
	for name, dir := range map[string]string{"empty": "", "parent": "..", "nested": "a/b"} {
		t.Run(name, func(t *testing.T) {
			c, _, prepared := newWorkspacesRunner(t, &fakePublisher{})
			_, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
				Workspaces: []*runnerv1.Workspace{workspaceIn("api"), workspaceIn(dir)}})
			wantCode(t, err, codes.InvalidArgument)
			if len(*prepared) != 0 {
				t.Errorf("prepared %+v before refusing", *prepared)
			}
			if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
				t.Errorf("Start after a refused request: %v", err)
			}
		})
	}
}

// A push that failed in one repository fails the session, and done still says
// which repositories were pushed.
func TestRunnerPartialPushFailureStillListsTheRepositories(t *testing.T) {
	pub := &fakePublisher{err: errors.New("web: non-fast-forward"), res: workspace.Result{Repos: []workspace.RepoResult{
		{Dir: "api", CommitSHA: "api1", Pushed: true}, {Dir: "web", CommitSHA: "web0"}}}}
	c, h, _ := newWorkspacesRunner(t, pub)
	req := &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Workspaces: []*runnerv1.Workspace{workspaceIn("api"), workspaceIn("web")}}
	if _, err := c.Start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	h.sessions[0].finish(DoneSucceeded, "")
	d := donePayload(t, readAll(t, c, 0))
	if d.Status != DoneFailed || !strings.Contains(d.Reason, "web: non-fast-forward") || len(d.Repos) != 2 || !d.Repos[0].Pushed {
		t.Errorf("done = %+v", d)
	}
}

func TestGatewayConfig(t *testing.T) {
	tests := []struct {
		in   *runnerv1.Gateway
		want Gateway
	}{
		{nil, Gateway{}},
		{&runnerv1.Gateway{BaseUrl: "http://gw:4000", ApiKey: "sk", Api: runnerv1.ModelAPI_MODEL_API_ANTHROPIC}, Gateway{BaseURL: "http://gw:4000", APIKey: "sk", API: ModelAPIAnthropic}},
		{&runnerv1.Gateway{BaseUrl: "http://gw", Api: runnerv1.ModelAPI_MODEL_API_OPENAI}, Gateway{BaseURL: "http://gw", API: ModelAPIOpenAI}},
		{&runnerv1.Gateway{BaseUrl: "http://gw", Api: runnerv1.ModelAPI_MODEL_API_GEMINI}, Gateway{BaseURL: "http://gw", API: ModelAPIGemini}},
		{&runnerv1.Gateway{BaseUrl: "http://gw"}, Gateway{BaseURL: "http://gw"}},
	}
	for _, tt := range tests {
		if got := gatewayConfig(tt.in); got != tt.want {
			t.Errorf("gatewayConfig(%v) = %+v, want %+v", tt.in, got, tt.want)
		}
	}
}

// askOverMCP calls the session's ask_human tool as a harness would, and
// returns the tool result's raw stream.
func askOverMCP(t *testing.T, url, question string) <-chan string {
	t.Helper()
	out := make(chan string, 1)
	go func() {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ask_human","arguments":{"question":"` + question + `"}}}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			out <- err.Error()
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			out <- err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		out <- string(b)
	}()
	return out
}

// docs/spec/04, "Human intervention": the agent asks through the runner's
// MCP server, the question is an event, and the person's answer (Answer)
// returns from the tool call. The idle timeout waits for the person.
func TestAskHuman(t *testing.T) {
	h := &fakeHarness{}
	srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
	srv.tick = 10 * time.Millisecond
	c := newTestClient(t, srv)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true,
		IdleTimeout: durationpb.New(100 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 1 || servers[0].Name != "frankie" || !slices.Equal(servers[0].Tools, []string{"ask_human"}) || !strings.HasPrefix(servers[0].URL, "http://127.0.0.1:") {
		t.Fatalf("MCP servers = %+v", servers)
	}
	if _, err := c.Prompt(t.Context(), &runnerv1.PromptRequest{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	result := askOverMCP(t, servers[0].URL, "Which port?")

	var questionID string
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := c.Events(ctx, &runnerv1.EventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for questionID == "" {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("no question event: %v", err)
		}
		if e := resp.GetEvent(); e.GetType() == runnerv1.EventType_EVENT_TYPE_QUESTION {
			var q Question
			_ = json.Unmarshal(e.GetPayload(), &q)
			if q.Question != "Which port?" {
				t.Errorf("question = %+v", q)
			}
			questionID = q.QuestionID
		}
	}
	// Several idle timeouts pass while the person thinks.
	time.Sleep(350 * time.Millisecond)
	h.mu.Lock()
	sess := h.sessions[0]
	h.mu.Unlock()
	select {
	case <-sess.Done():
		t.Fatal("the idle timeout ended the session while a question waited")
	default:
	}
	_, err = c.Answer(t.Context(), &runnerv1.AnswerRequest{QuestionId: "nope", Text: "x"})
	wantCode(t, err, codes.NotFound)
	if _, err := c.Answer(t.Context(), &runnerv1.AnswerRequest{QuestionId: questionID, Text: "8080"}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, `"text":"8080"`) || !strings.Contains(got, `"isError":false`) {
		t.Errorf("tool result = %s", got)
	}
	// Once answered, idle time runs again.
	select {
	case <-sess.Done():
	case <-time.After(2 * time.Second):
		t.Error("the idle timeout did not resume after the answer")
	}
}

// callMCP calls a tool of the session's MCP server as a harness would and
// returns the raw reply.
func callMCP(t *testing.T, url, body string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// openIssueRequest waits for the session's open_issue event and returns it.
func openIssueRequest(t *testing.T, c runnerv1.RunnerServiceClient) OpenIssue {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := c.Events(ctx, &runnerv1.EventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("no open_issue event: %v", err)
		}
		if e := resp.GetEvent(); e.GetType() == runnerv1.EventType_EVENT_TYPE_OPEN_ISSUE {
			var p OpenIssue
			_ = json.Unmarshal(e.GetPayload(), &p)
			return p
		}
	}
}

// D177: the agent opens an issue through the runner's MCP server, the request
// is an event, and the control plane's IssueOpened returns the key to the call.
// The runner holds no credential: it only relays.
func TestOpenIssueTool(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, OpenIssue: true}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 1 || servers[0].Name != "frankie" || !slices.Equal(servers[0].Tools, []string{"open_issue"}) {
		t.Fatalf("MCP servers = %+v", servers)
	}
	if list := callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); strings.Contains(list, "ask_human") || !strings.Contains(list, "open_issue") {
		t.Errorf("tools/list = %s", list)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"open_issue","arguments":{"type":"bug","title":"Flaky retry test","body":"Fails 1 in 10."}}}`)
	}()

	p := openIssueRequest(t, c)
	if p.Type != "bug" || p.Title != "Flaky retry test" || p.Body != "Fails 1 in 10." || p.RequestID == "" {
		t.Errorf("payload = %+v", p)
	}
	_, err := c.IssueOpened(t.Context(), &runnerv1.IssueOpenedRequest{RequestId: "nope", Key: "gc-9"})
	wantCode(t, err, codes.NotFound)
	_, err = c.IssueOpened(t.Context(), &runnerv1.IssueOpenedRequest{RequestId: p.RequestID})
	wantCode(t, err, codes.InvalidArgument)
	if _, err := c.IssueOpened(t.Context(), &runnerv1.IssueOpenedRequest{RequestId: p.RequestID, Key: "gc-9", Url: "https://github.com/o/r/issues/9"}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, "gc-9") || !strings.Contains(got, "https://github.com/o/r/issues/9") || !strings.Contains(got, `"isError":false`) {
		t.Errorf("tool result = %s", got)
	}
}

// A failure the control plane reports comes back to the agent as a tool error,
// and both tools share one MCP server.
func TestOpenIssueToolFailure(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true, OpenIssue: true}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 1 || !slices.Equal(servers[0].Tools, []string{"ask_human", "open_issue"}) {
		t.Fatalf("MCP servers = %+v", servers)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"open_issue","arguments":{"title":"X","body":"y"}}}`)
	}()
	p := openIssueRequest(t, c)
	if p.Type != "task" {
		t.Errorf("the type defaults to task, got %q", p.Type)
	}
	if _, err := c.IssueOpened(t.Context(), &runnerv1.IssueOpenedRequest{RequestId: p.RequestID, Error: "this step opened 5 issues already"}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, "opened 5 issues already") || !strings.Contains(got, `"isError":true`) {
		t.Errorf("tool result = %s", got)
	}
}

func TestIssueOpenedWithoutOpenIssue(t *testing.T) {
	c, _ := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true}); err != nil {
		t.Fatal(err)
	}
	_, err := c.IssueOpened(t.Context(), &runnerv1.IssueOpenedRequest{RequestId: "r", Key: "gc-1"})
	wantCode(t, err, codes.FailedPrecondition)
}

// factoryCallRequest waits for the session's factory_call event and returns it.
func factoryCallRequest(t *testing.T, c runnerv1.RunnerServiceClient) FactoryCall {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := c.Events(ctx, &runnerv1.EventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("no factory_call event: %v", err)
		}
		if e := resp.GetEvent(); e.GetType() == runnerv1.EventType_EVENT_TYPE_FACTORY_CALL {
			var p FactoryCall
			_ = json.Unmarshal(e.GetPayload(), &p)
			return p
		}
	}
}

// M17, D211: with factory_driver the runner serves a second MCP server, named
// factory-driver, beside frankie. A call is an event, and the control plane's
// ToolResult is the call's result: the runner reads nothing of the factory.
func TestFactoryDriverTools(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true, FactoryDriver: true}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 2 || servers[0].Name != "frankie" || servers[1].Name != "factory-driver" ||
		!slices.Equal(servers[1].Tools, []string{"release_status", "stage_status", "flag_rollout_status", "propose_rollout_step"}) || servers[0].URL == servers[1].URL {
		t.Fatalf("MCP servers = %+v", servers)
	}
	if list := callMCP(t, servers[1].URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); strings.Contains(list, "ask_human") || !strings.Contains(list, "propose_rollout_step") {
		t.Errorf("tools/list = %s", list)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[1].URL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"stage_status","arguments":{"stage":"staging"}}}`)
	}()
	p := factoryCallRequest(t, c)
	if p.Tool != "stage_status" || string(p.Arguments) != `{"stage":"staging"}` || p.RequestID == "" {
		t.Errorf("payload = %+v", p)
	}
	_, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: "nope", Result: "{}"})
	wantCode(t, err, codes.NotFound)
	_, err = c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: p.RequestID})
	wantCode(t, err, codes.InvalidArgument)
	if _, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: p.RequestID, Result: `{"deployed":true,"phase":"succeeded"}`}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, "succeeded") || !strings.Contains(got, `"isError":false`) {
		t.Errorf("tool result = %s", got)
	}
}

// A failure the control plane reports is the tool's error, and a call the
// runner can refuse on its own never leaves the sandbox.
func TestFactoryDriverToolFailure(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, FactoryDriver: true}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 1 || servers[0].Name != "factory-driver" {
		t.Fatalf("MCP servers = %+v", servers)
	}
	if got := callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_rollout_step","arguments":{"flag":"new-ui","step":"internal","decision":"maybe","reason":"r"}}}`); !strings.Contains(got, "advance or hold") || !strings.Contains(got, `"isError":true`) {
		t.Errorf("a bad decision = %s", got)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"flag_rollout_status","arguments":{"flag":"new-ui"}}}`)
	}()
	p := factoryCallRequest(t, c)
	if p.Tool != "flag_rollout_status" {
		t.Errorf("the refused call left the sandbox: first call = %+v", p)
	}
	if _, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: p.RequestID, Error: `this project has no flag "new-ui"`}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, "no flag") || !strings.Contains(got, `"isError":true`) {
		t.Errorf("tool result = %s", got)
	}
}

// M20, D249: a Verify session is offered the verify server, whose calls are
// relayed to the control plane like the factory-driver server's.
func TestVerifyTools(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Verify: &runnerv1.VerifySession{}}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 1 || servers[0].Name != "verify" || !slices.Equal(servers[0].Tools, []string{"record_evidence", "open_findings"}) {
		t.Fatalf("MCP servers = %+v", servers)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[0].URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"record_evidence","arguments":{"path":"cover.png","kind":"screenshot","caption":"the cover overlaps the title"}}}`)
	}()
	p := factoryCallRequest(t, c)
	if p.Tool != "record_evidence" || !strings.Contains(string(p.Arguments), `"path":"cover.png"`) || p.RequestID == "" {
		t.Errorf("payload = %+v", p)
	}
	if _, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: p.RequestID, Result: `{"evidence_id":"e1"}`}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; !strings.Contains(got, "e1") || !strings.Contains(got, `"isError":false`) {
		t.Errorf("tool result = %s", got)
	}
}

// A session offered both servers relays both through one mechanism, and a
// session that is not a Verify session has no verify server.
func TestVerifyAndFactoryDriverShareTheRelay_M20(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, FactoryDriver: true, Verify: &runnerv1.VerifySession{}}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 2 || servers[0].Name != "factory-driver" || servers[1].Name != "verify" {
		t.Fatalf("MCP servers = %+v", servers)
	}
	result := make(chan string, 1)
	go func() {
		result <- callMCP(t, servers[1].URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"open_findings"}}`)
	}()
	p := factoryCallRequest(t, c)
	if p.Tool != "open_findings" {
		t.Errorf("payload = %+v", p)
	}
	if _, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: p.RequestID, Result: `[]`}); err != nil {
		t.Fatal(err)
	}
	<-result

	plain, ph := newTestRunner(t)
	if _, err := plain.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, FactoryDriver: true}); err != nil {
		t.Fatal(err)
	}
	ph.mu.Lock()
	defer ph.mu.Unlock()
	if len(ph.cfg.MCPServers) != 1 || ph.cfg.MCPServers[0].Name != "factory-driver" {
		t.Errorf("a session that is not a Verify session has %+v", ph.cfg.MCPServers)
	}
}

func TestToolResultWithoutFactoryDriver(t *testing.T) {
	c, _ := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true}); err != nil {
		t.Fatal(err)
	}
	_, err := c.ToolResult(t.Context(), &runnerv1.ToolResultRequest{RequestId: "r", Result: "{}"})
	wantCode(t, err, codes.FailedPrecondition)
}

func TestAnswerWithoutAskHuman(t *testing.T) {
	c, h := newTestRunner(t)
	if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	servers := h.cfg.MCPServers
	h.mu.Unlock()
	if len(servers) != 0 {
		t.Errorf("MCP servers without ask_human: %+v", servers)
	}
	_, err := c.Answer(t.Context(), &runnerv1.AnswerRequest{QuestionId: "q", Text: "x"})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = c.Answer(t.Context(), &runnerv1.AnswerRequest{})
	wantCode(t, err, codes.InvalidArgument)
}

// verifyRunner is a runner whose browser is a stand-in that records its spec
// and how often it was stopped.
type verifyRunner struct {
	c       runnerv1.RunnerServiceClient
	h       *fakeHarness
	mu      sync.Mutex
	spec    BrowserSpec
	started int
	stopped int
}

func newVerifyRunner(t *testing.T, withBrowser bool) *verifyRunner {
	t.Helper()
	v := &verifyRunner{h: &fakeHarness{}}
	srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: v.h})
	srv.tick = 10 * time.Millisecond
	if withBrowser {
		srv.BrowserBin = "/usr/local/bin/frankie-browser"
	}
	srv.browser = func(s BrowserSpec) (MCPServer, func(), error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.spec, v.started = s, v.started+1
		return MCPServer{Name: BrowserServerName, URL: "http://127.0.0.1:1/mcp", Tools: BrowserToolNames}, func() {
			v.mu.Lock()
			v.stopped++
			v.mu.Unlock()
		}, nil
	}
	v.c = newTestClient(t, srv)
	return v
}

// M20, D248: a Verify session that asks for a browser gets the playwright MCP
// server beside the others, started with the evidence directory and the
// request's choice about images, and stopped when the session ends.
func TestVerifySessionOffersTheBrowser(t *testing.T) {
	v := newVerifyRunner(t, true)
	if _, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true,
		Verify: &runnerv1.VerifySession{Browser: true}}); err != nil {
		t.Fatal(err)
	}
	v.h.mu.Lock()
	servers := v.h.cfg.MCPServers
	v.h.mu.Unlock()
	if len(servers) != 3 || servers[0].Name != "frankie" || servers[1].Name != "verify" || servers[2].Name != "playwright" || !slices.Contains(servers[2].Tools, "browser_snapshot") {
		t.Fatalf("MCP servers = %+v", servers)
	}
	v.mu.Lock()
	if v.started != 1 || v.spec.Dir != EvidenceDir || v.spec.Images || v.spec.Bin != "/usr/local/bin/frankie-browser" {
		t.Errorf("browser spec = %+v (started %d)", v.spec, v.started)
	}
	v.mu.Unlock()
	v.h.sessions[0].finish(DoneSucceeded, "")
	readAll(t, v.c, 0)
	deadline := time.Now().Add(5 * time.Second)
	for {
		v.mu.Lock()
		stopped := v.stopped
		v.mu.Unlock()
		if stopped == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the browser was stopped %d times after the session ended, want 1", stopped)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVerifySessionBrowserImagesFollowTheRequest(t *testing.T) {
	v := newVerifyRunner(t, true)
	if _, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Verify: &runnerv1.VerifySession{Browser: true, BrowserImages: true}}); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.spec.Images {
		t.Errorf("browser spec = %+v, want images", v.spec)
	}
}

// frk-15: the browser tool types a credential by name, so the browser's start
// must be given the session's credentials (a secrets file the server substitutes
// from and redacts), not only the harness's environment.
func TestVerifySessionBrowserGetsTheCredentials(t *testing.T) {
	v := newVerifyRunner(t, true)
	const password = "s3cr3t-form-value"
	if _, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Verify: &runnerv1.VerifySession{Browser: true, Env: map[string]string{"FORM_PW": password}}}); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if got := fmt.Sprintf("%+v", v.spec); !strings.Contains(got, "FORM_PW") || !strings.Contains(got, password) {
		t.Error("the browser's spec carries no credential")
	}
}

// An image without a browser fails the start, before anything is cloned or run.
func TestVerifySessionBrowserNeedsTheImage(t *testing.T) {
	v := newVerifyRunner(t, false)
	_, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Verify: &runnerv1.VerifySession{Browser: true}})
	wantCode(t, err, codes.FailedPrecondition)
	if v.started != 0 || len(v.h.sessions) != 0 {
		t.Errorf("started %d browsers and %d sessions", v.started, len(v.h.sessions))
	}
	// The runner stays usable: a session that needs no browser starts.
	if _, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
		t.Fatal(err)
	}
}

// M20, D248: a Verify session's credentials reach the harness's environment,
// and nowhere an event, an error or a log could carry them.
func TestVerifySessionEnvReachesTheHarnessAndNeverTheStream(t *testing.T) {
	const password = "hunter2-Correct-Horse"
	v := newVerifyRunner(t, true)
	if _, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE,
		Env:    map[string]string{"HOME": "/home/agent"},
		Verify: &runnerv1.VerifySession{Env: map[string]string{"TEST_USER_PASSWORD": password, "TEST_USER": "alice"}}}); err != nil {
		t.Fatal(err)
	}
	v.h.mu.Lock()
	env := v.h.cfg.Env
	v.h.mu.Unlock()
	if env["TEST_USER_PASSWORD"] != password || env["TEST_USER"] != "alice" || env["HOME"] != "/home/agent" {
		t.Errorf("harness env = %v", env)
	}
	// The agent's own command prints the password, and the model echoes it.
	if _, err := v.c.Prompt(t.Context(), &runnerv1.PromptRequest{Text: "I logged in with " + password + ` and "quoted ` + password + `"`}); err != nil {
		t.Fatal(err)
	}
	v.h.sessions[0].finish(DoneFailed, "login failed for "+password)
	events := readAll(t, v.c, 0)
	for _, e := range events {
		if strings.Contains(string(e.GetPayload()), password) {
			t.Errorf("event %d (%s) carries the credential: %s", e.GetSeq(), e.GetType(), e.GetPayload())
		}
	}
	if !strings.Contains(string(events[0].GetPayload()), "[redacted:TEST_USER_PASSWORD]") {
		t.Errorf("the redaction left no marker: %s", events[0].GetPayload())
	}
	if d := donePayload(t, events); !strings.Contains(d.Reason, "[redacted:TEST_USER_PASSWORD]") {
		t.Errorf("done reason = %q", d.Reason)
	}
}

// Names the runner or a harness uses, and names that are not variables, are
// refused with an error that does not repeat the value.
func TestVerifySessionRefusesBadEnv(t *testing.T) {
	v := newVerifyRunner(t, true)
	for name, env := range map[string]map[string]string{
		"reserved":       {"ANTHROPIC_BASE_URL": "http://evil.example"},
		"proxy":          {"HTTPS_PROXY": "http://evil.example"},
		"path":           {"PATH": "/tmp"},
		"lowercase":      {"password": "x"},
		"not identifier": {"A-B": "x"},
	} {
		_, err := v.c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, Verify: &runnerv1.VerifySession{Env: env}})
		wantCode(t, err, codes.InvalidArgument)
		for _, val := range env {
			if len(val) > 1 && strings.Contains(err.Error(), val) {
				t.Errorf("%s: the error repeats the value: %v", name, err)
			}
		}
	}
	if len(v.h.sessions) != 0 {
		t.Errorf("a refused request started %d sessions", len(v.h.sessions))
	}
}

// A browser that does not start fails the Start and takes the session's other
// servers down with it.
func TestVerifySessionBrowserStartFailure(t *testing.T) {
	h := &fakeHarness{}
	srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
	srv.BrowserBin = "/usr/local/bin/frankie-browser"
	srv.browser = func(BrowserSpec) (MCPServer, func(), error) { return MCPServer{}, nil, errors.New("chromium missing") }
	c := newTestClient(t, srv)
	_, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE, AskHuman: true,
		Verify: &runnerv1.VerifySession{Browser: true}})
	wantCode(t, err, codes.Internal)
	if !strings.Contains(err.Error(), "chromium missing") || len(h.sessions) != 0 {
		t.Errorf("err = %v, sessions = %d", err, len(h.sessions))
	}
}

// M21 (D275): the done event carries what the pod used from Start to the end
// of the session, and a runner that cannot read its cgroup still ends the
// session cleanly.
func TestRunnerReportsUsageOnDone_M21(t *testing.T) {
	run := func(t *testing.T, cgroup string, readable bool) Done {
		t.Helper()
		h := &fakeHarness{}
		srv := NewServer("/workspace", map[runnerv1.Harness]Harness{runnerv1.Harness_HARNESS_CLAUDE_CODE: h})
		srv.tick, srv.cgroupDir, srv.sampleEvery = 10*time.Millisecond, cgroup, 5*time.Millisecond
		c := newTestClient(t, srv)
		if _, err := c.Start(t.Context(), &runnerv1.StartRequest{Harness: runnerv1.Harness_HARNESS_CLAUDE_CODE}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		if readable {
			cgroupFiles(t, cgroup, "8192", "16384", 2_000_000)
		}
		h.sessions[0].finish(DoneSucceeded, "")
		return donePayload(t, readAll(t, c, 0))
	}

	dir := t.TempDir()
	cgroupFiles(t, dir, "4096", "", 0)
	d := run(t, dir, true)
	if d.Usage == nil || d.Usage.PeakMemoryBytes != 16384 || d.Usage.CPUSeconds != 2 {
		t.Errorf("done usage = %+v, want 16384 bytes and 2 s", d.Usage)
	}

	if d := run(t, filepath.Join(t.TempDir(), "gone"), false); d.Status != DoneSucceeded || d.Usage != nil {
		t.Errorf("without cgroup files: done = %+v, want a clean end and no usage", d)
	}
}
