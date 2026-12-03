package activities

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
)

// toolResults is a runner that records the results the control plane returned.
type toolResults struct {
	runnerv1.UnimplementedRunnerServiceServer
	mu      sync.Mutex
	replies []*runnerv1.ToolResultRequest
}

func (l *toolResults) ToolResult(_ context.Context, r *runnerv1.ToolResultRequest) (*runnerv1.ToolResultResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.replies = append(l.replies, r)
	return &runnerv1.ToolResultResponse{}, nil
}

func (l *toolResults) last(t *testing.T) *runnerv1.ToolResultRequest {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.replies) == 0 {
		t.Fatal("the runner was not answered")
	}
	return l.replies[len(l.replies)-1]
}

func serveToolResults(t *testing.T) (*toolResults, runnerv1.RunnerServiceClient) {
	t.Helper()
	log := &toolResults{}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, log)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return log, runnerv1.NewRunnerServiceClient(conn)
}

// fakeFactory records the scope and tool of each call and answers as told.
type fakeFactory struct {
	scope  FactoryScope
	tool   string
	args   string
	result string
	err    error
}

func (f *fakeFactory) Call(_ context.Context, scope FactoryScope, tool string, args json.RawMessage) (string, error) {
	f.scope, f.tool, f.args = scope, tool, string(args)
	return f.result, f.err
}

func factoryEvent(id, tool, args string) []byte {
	b, _ := json.Marshal(map[string]any{"request_id": id, "tool": tool, "arguments": json.RawMessage(args)})
	return b
}

// M17, D211: a factory_call event of a release agent's session runs the tool for
// the release's project and release, as the agent, and the runner is answered
// with the result, or with the reason it failed.
func TestFactoryCallRunsTheToolForTheSessionsRelease(t *testing.T) {
	f := newReleaseFixture(t, agentOn)
	plan := f.prepare(t)
	s := f.session(t, ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, BaseBranch: "main", Step: ReleaseStepNotes})
	rel, err := f.a.Store.GetRelease(t.Context(), uuid.MustParse(plan.ReleaseID))
	if err != nil {
		t.Fatal(err)
	}
	log, client := serveToolResults(t)
	driver := &fakeFactory{result: `{"deployed":true}`}
	f.a.FactoryDriver = driver

	f.a.factoryCall(t.Context(), s.Issue, s.Run, client, factoryEvent("c1", "stage_status", `{"stage":"staging"}`))
	if driver.tool != "stage_status" || driver.args != `{"stage":"staging"}` || driver.scope.ProjectID != rel.ProjectID ||
		driver.scope.ReleaseID == nil || *driver.scope.ReleaseID != rel.ID || driver.scope.By != "agent:release-agent" {
		t.Errorf("call = %+v", driver)
	}
	if r := log.last(t); r.GetRequestId() != "c1" || r.GetResult() != `{"deployed":true}` || r.GetError() != "" {
		t.Errorf("answer = %+v", r)
	}

	driver.result, driver.err = "", errors.New(`no gate of flag "new-ui" waits for a decision`)
	f.a.factoryCall(t.Context(), s.Issue, s.Run, client, factoryEvent("c2", "propose_rollout_step", `{}`))
	if r := log.last(t); r.GetRequestId() != "c2" || r.GetResult() != "" || !strings.Contains(r.GetError(), "no gate of flag") {
		t.Errorf("failure answer = %+v", r)
	}
}

// A factory without the driver, and a session of no known release or issue,
// answer the agent with an error and run nothing.
func TestFactoryCallRefusals(t *testing.T) {
	f := newReleaseFixture(t, agentOn)
	plan := f.prepare(t)
	s := f.session(t, ReleaseAgentRequest{ReleaseID: plan.ReleaseID, Repo: relRepo, SHA: relSHA, BaseBranch: "main", Step: ReleaseStepNotes})
	log, client := serveToolResults(t)

	f.a.factoryCall(t.Context(), s.Issue, s.Run, client, factoryEvent("c1", "release_status", `{}`))
	if r := log.last(t); !strings.Contains(r.GetError(), "does not serve") {
		t.Errorf("no driver: %+v", r)
	}

	driver := &fakeFactory{result: "{}"}
	f.a.FactoryDriver = driver
	lost := s.Run
	lost.ReleaseID = uuid.NewString()
	f.a.factoryCall(t.Context(), s.Issue, lost, client, factoryEvent("c2", "release_status", `{}`))
	if r := log.last(t); !strings.Contains(r.GetError(), "could not be read") || driver.tool != "" {
		t.Errorf("a release that does not exist: %+v, call %+v", r, driver)
	}

	// Garbage and a request without an id are dropped: nobody waits for them.
	n := len(log.replies)
	f.a.factoryCall(t.Context(), s.Issue, s.Run, client, []byte(`not json`))
	f.a.factoryCall(t.Context(), s.Issue, s.Run, client, factoryEvent("", "release_status", `{}`))
	if len(log.replies) != n {
		t.Errorf("%d answers to unusable events", len(log.replies)-n)
	}
}

// A step that is not a release agent's reaches its issue's project.
func TestFactoryCallScopeOfAnIssueSession(t *testing.T) {
	f := newOpenIssueFixture(t)
	log, client := serveToolResults(t)
	driver := &fakeFactory{result: "{}"}
	f.a.FactoryDriver = driver
	f.a.factoryCall(t.Context(), f.in, f.run, client, factoryEvent("c1", "flag_rollout_status", `{"flag":"x"}`))
	if r := log.last(t); r.GetError() != "" {
		t.Fatalf("answer = %+v", r)
	}
	if driver.scope.ProjectID != f.task.ProjectID || driver.scope.ReleaseID != nil || driver.scope.By != "agent:coder" {
		t.Errorf("scope = %+v", driver.scope)
	}
}
