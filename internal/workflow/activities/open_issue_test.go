package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

const repoIssues = "https://github.com/misarescu/Goodreads-Clone/issues/"

// issueHost is a git host: it numbers the issues it is given from 100.
type issueHost struct {
	trackertest.Base
	mu   sync.Mutex
	got  []domain.NewExternalIssue
	fail error
	// noRelations refuses a parent the way GitLab does.
	noRelations bool
}

func (h *issueHost) CreateIssue(_ context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != nil {
		return domain.ExternalIssue{}, h.fail
	}
	if h.noRelations && in.ParentRef != "" {
		return domain.ExternalIssue{}, domain.ErrIssueRelationUnsupported
	}
	h.got = append(h.got, in)
	n := 99 + len(h.got)
	return domain.ExternalIssue{Ref: fmt.Sprintf("%s%d", repoIssues, n), Scope: h.ScopeName, Number: n, Title: in.Title, Body: in.Body, Open: true, Labels: in.WithTypeLabel()}, nil
}

// Get reads an issue of the host, which is in its scope.
func (h *issueHost) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{Ref: ref, Scope: h.ScopeName, Open: true}, nil
}

func (h *issueHost) written() []domain.NewExternalIssue {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.got)
}

// answerLog is a runner that records what the control plane answered.
type answerLog struct {
	runnerv1.UnimplementedRunnerServiceServer
	mu      sync.Mutex
	replies []*runnerv1.IssueOpenedRequest
}

func (l *answerLog) IssueOpened(_ context.Context, r *runnerv1.IssueOpenedRequest) (*runnerv1.IssueOpenedResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.replies = append(l.replies, r)
	return &runnerv1.IssueOpenedResponse{}, nil
}

func (l *answerLog) last(t *testing.T) *runnerv1.IssueOpenedRequest {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.replies) == 0 {
		t.Fatal("the runner was not answered")
	}
	return l.replies[len(l.replies)-1]
}

func (l *answerLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.replies)
}

// openIssueFixture is a task under a story, a step of it running, and the pieces
// an open-issue request goes through: the real store and issue writer, a git
// host and a runner that records its answers.
type openIssueFixture struct {
	a      *Activities
	in     IssueRunInput
	run    StartRunResult
	step   uuid.UUID
	story  domain.Issue
	task   domain.Issue
	host   *issueHost
	answer *answerLog
	client runnerv1.RunnerServiceClient
}

func newOpenIssueFixture(t *testing.T) *openIssueFixture {
	t.Helper()
	st, base := readyIssue(t)
	task0, err := st.GetIssue(t.Context(), uuid.MustParse(base.IssueID))
	if err != nil {
		t.Fatal(err)
	}
	story, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: task0.ProjectID, Type: domain.IssueStory, Title: "Search", SourceRef: repoIssues + "5", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: task0.ProjectID, ParentID: &story.ID, Type: domain.IssueTask, Title: "Add search box",
		Status: domain.IssueReady, SourceRef: repoIssues + "6", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	in := base
	in.IssueID, in.IssueKey = task.ID.String(), task.Key

	host := &issueHost{Base: trackertest.Base{ScopeName: "misarescu/Goodreads-Clone"}}
	a := &Activities{Store: st, Log: quietLog(), PublicURL: "https://frankie.example/",
		IssueWriter: &issuewrite.Writer{Trackers: trackertest.Resolver{Tracker: host}, Store: st, Label: "factory"}}
	run := startedRun(t, a, in)
	run.Step = &AgentStep{StepID: "implement", Role: "coder", OpenIssue: true}
	step := uuid.MustParse(runningAgentStep(t, a, run))
	run.StepRunID = step.String()

	answer := &answerLog{}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, answer)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &openIssueFixture{a: a, in: in, run: run, step: step, story: story, task: task, host: host, answer: answer, client: runnerv1.NewRunnerServiceClient(conn)}
}

func (f *openIssueFixture) request(t *testing.T, id, typ, title string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"request_id": id, "type": typ, "title": title, "body": "Seen in `web/search.ts`."})
	f.a.openIssue(t.Context(), f.in, f.run, f.client, payload)
}

// D177: the follow-up is written to the host at once as a draft, labelled
// agent-proposed with the intake label, under the story the task sits in, with
// a link back to the run and step; the agent is answered with its key.
func TestOpenIssueWritesTheFollowUp(t *testing.T) {
	f := newOpenIssueFixture(t)
	f.request(t, "r1", "bug", "Search crashes on empty input")

	in := f.host.written()
	if len(in) != 1 || in[0].Type != domain.IssueBug || in[0].ParentRef != f.story.SourceRef ||
		!slices.Equal(in[0].Labels, []string{domain.AgentProposedLabel, "factory"}) {
		t.Fatalf("written to the host: %+v", in)
	}
	for _, want := range []string{"Seen in `web/search.ts`.", "Proposed by an agent while working on " + f.task.Key,
		"https://frankie.example/runs/" + f.run.RunID + "?step=" + f.run.StepRunID, "does not start until a person asks"} {
		if !strings.Contains(in[0].Body, want) {
			t.Errorf("body lacks %q:\n%s", want, in[0].Body)
		}
	}
	reply := f.answer.last(t)
	if reply.GetRequestId() != "r1" || reply.GetError() != "" || reply.GetUrl() != repoIssues+"100" || reply.GetKey() == "" {
		t.Fatalf("answer = %+v", reply)
	}
	is, err := f.a.Store.GetIssueByKey(t.Context(), reply.GetKey())
	if err != nil || is.Status != domain.IssueDraft || is.Type != domain.IssueBug || is.CreatedBy != "agent:coder" || is.ParentID == nil || *is.ParentID != f.story.ID ||
		!slices.Contains(is.Labels, domain.AgentProposedLabel) {
		t.Errorf("recorded issue = %+v, %v", is, err)
	}
	o, ok, err := f.a.Store.GetAgentIssueOrigin(t.Context(), is.ID)
	if err != nil || !ok || o.StepRunID != f.step || o.SourceIssueKey != f.task.Key {
		t.Errorf("origin = %+v, %v, %v", o, ok, err)
	}
	// The run's transcript names the issue.
	events, err := f.a.Store.ListRunEvents(t.Context(), uuid.MustParse(f.run.RunID), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var opened []domain.Event
	for _, e := range events {
		if e.Type == domain.EventIssueOpened {
			opened = append(opened, e)
		}
	}
	if len(opened) != 1 || !strings.Contains(string(opened[0].Payload), reply.GetKey()) {
		t.Errorf("issue_opened events = %+v", opened)
	}
}

// A request the activity sees twice (a retry resuming the event stream) writes
// one issue and answers with the same key both times.
func TestOpenIssueIsIdempotentPerRequest(t *testing.T) {
	f := newOpenIssueFixture(t)
	f.request(t, "r1", "task", "Add retry")
	first := f.answer.last(t).GetKey()
	f.request(t, "r1", "task", "Add retry")
	if n := len(f.host.written()); n != 1 {
		t.Errorf("the host got %d issues, want 1", n)
	}
	if again := f.answer.last(t); f.answer.count() != 2 || again.GetKey() != first || again.GetError() != "" {
		t.Errorf("second answer = %+v (first key %s)", again, first)
	}
	if n, err := f.a.Store.CountAgentIssues(t.Context(), f.step); err != nil || n != 1 {
		t.Errorf("count = %d, %v", n, err)
	}
}

// A step opens at most domain.MaxAgentIssuesPerStep issues; the next is refused
// without reaching the host, and the agent is told why.
func TestOpenIssueLimitPerStep(t *testing.T) {
	f := newOpenIssueFixture(t)
	for i := range domain.MaxAgentIssuesPerStep {
		f.request(t, fmt.Sprintf("r%d", i), "task", fmt.Sprintf("Follow-up %d", i))
		if f.answer.last(t).GetError() != "" {
			t.Fatalf("request %d: %+v", i, f.answer.last(t))
		}
	}
	f.request(t, "r-over", "task", "One too many")
	reply := f.answer.last(t)
	if reply.GetKey() != "" || !strings.Contains(reply.GetError(), "limit") {
		t.Errorf("sixth answer = %+v", reply)
	}
	if n := len(f.host.written()); n != domain.MaxAgentIssuesPerStep {
		t.Errorf("the host got %d issues", n)
	}
}

func TestOpenIssueRefusals(t *testing.T) {
	tests := []struct {
		name  string
		setup func(f *openIssueFixture)
		typ   string
		title string
		want  string
	}{
		{"an epic", func(*openIssueFixture) {}, "epic", "Rewrite everything", "a task, a bug or a story"},
		{"an empty title", func(*openIssueFixture) {}, "task", "  ", "title is empty"},
		{"the host refuses", func(f *openIssueFixture) { f.host.fail = errors.New("403 Resource not accessible") }, "task", "Add retry", "the issue tracker refused the issue"},
		{"no writer", func(f *openIssueFixture) { f.a.IssueWriter = nil }, "task", "Add retry", "cannot write issues"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newOpenIssueFixture(t)
			tt.setup(f)
			f.request(t, "r1", tt.typ, tt.title)
			reply := f.answer.last(t)
			if reply.GetKey() != "" || !strings.Contains(reply.GetError(), tt.want) {
				t.Errorf("answer = %+v, want an error with %q", reply, tt.want)
			}
			if n, err := f.a.Store.CountAgentIssues(t.Context(), f.step); err != nil || n != 0 {
				t.Errorf("a refused request was counted: %d, %v", n, err)
			}
		})
	}
}

// A host that keeps no parent (GitLab) still gets the follow-up, without one.
func TestOpenIssueWithoutParentWhenTheHostKeepsNone(t *testing.T) {
	f := newOpenIssueFixture(t)
	f.host.noRelations = true
	f.request(t, "r1", "task", "Add retry")
	reply := f.answer.last(t)
	in := f.host.written()
	if reply.GetError() != "" || len(in) != 1 || in[0].ParentRef != "" {
		t.Fatalf("answer %+v, written %+v", reply, in)
	}
	is, err := f.a.Store.GetIssueByKey(t.Context(), reply.GetKey())
	if err != nil || is.ParentID != nil {
		t.Errorf("recorded issue = %+v, %v", is, err)
	}
}

// A follow-up sits beside the issue the step works on, under that issue's
// parent, whatever either one's type label (D214); never under the issue itself,
// which runs and would become a parent waiting for the follow-up.
func TestAgentIssueParent(t *testing.T) {
	f := newOpenIssueFixture(t)
	ctx := t.Context()
	epic, err := f.a.Store.CreateIssue(ctx, store.NewIssue{ProjectID: f.task.ProjectID, Type: domain.IssueEpic, Title: "Discovery", SourceRef: repoIssues + "1", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	under := func(is domain.Issue, typ domain.IssueType) *domain.Issue {
		p, err := f.a.agentIssueParent(ctx, typ, is)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := under(f.task, domain.IssueTask); p == nil || p.ID != f.story.ID {
		t.Errorf("a task's follow-up task: parent %+v, want its story", p)
	}
	if p := under(f.task, domain.IssueStory); p == nil || p.ID != f.story.ID {
		t.Errorf("a story beside a story's task: parent %+v, want that story", p)
	}
	if p := under(f.story, domain.IssueTask); p != nil {
		t.Errorf("a follow-up of a root story: parent %+v, want none, not the story itself", p)
	}
	if p := under(epic, domain.IssueStory); p != nil {
		t.Errorf("a follow-up of a root epic: parent %+v, want none", p)
	}
	orphan, err := f.a.Store.CreateIssue(ctx, store.NewIssue{ProjectID: f.task.ProjectID, Type: domain.IssueTask, Title: "Loose", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if p := under(orphan, domain.IssueTask); p != nil {
		t.Errorf("a task with no parent: parent %+v, want none", p)
	}
}

func TestOpenIssueIgnoresAnUnusableEvent(t *testing.T) {
	f := newOpenIssueFixture(t)
	for _, payload := range []string{`not json`, `{"title":"no request id"}`} {
		f.a.openIssue(t.Context(), f.in, f.run, f.client, []byte(payload))
	}
	if f.answer.count() != 0 || len(f.host.written()) != 0 {
		t.Errorf("an unusable event was answered %d times, wrote %d issues", f.answer.count(), len(f.host.written()))
	}
}

// D268: a second proposal with the same title (other case, spacing or trailing
// punctuation), from another step of the run, writes nothing and answers with
// the first issue; a different title still writes.
func TestOpenIssueDoesNotProposeTheSameTitleTwice(t *testing.T) {
	f := newOpenIssueFixture(t)
	f.request(t, "r1", "task", "Show the review count on the mobile home screen")
	first := f.answer.last(t)
	if first.GetError() != "" || first.GetKey() == "" {
		t.Fatalf("first answer = %+v", first)
	}
	f.request(t, "r2", "task", "  show the review count  on the Mobile home screen. ")
	if n := len(f.host.written()); n != 1 {
		t.Fatalf("the host got %d issues, want 1", n)
	}
	dup := f.answer.last(t)
	if dup.GetKey() != first.GetKey() || dup.GetUrl() != first.GetUrl() ||
		!strings.Contains(dup.GetError(), "already proposed as "+first.GetKey()) || !strings.Contains(dup.GetError(), first.GetUrl()) {
		t.Errorf("duplicate answer = %+v, first = %+v", dup, first)
	}
	if n, err := f.a.Store.CountAgentIssues(t.Context(), f.step); err != nil || n != 1 {
		t.Errorf("count = %d, %v; a duplicate does not count against the step", n, err)
	}
	f.request(t, "r3", "task", "Show the rating count on the mobile home screen")
	if n := len(f.host.written()); n != 2 || f.answer.last(t).GetError() != "" {
		t.Errorf("a different title: host got %d issues, answer %+v", n, f.answer.last(t))
	}
}

// D268: a canceled earlier proposal does not block the same title again.
func TestOpenIssueCanceledProposalDoesNotBlock(t *testing.T) {
	f := newOpenIssueFixture(t)
	f.request(t, "r1", "task", "Add retry")
	first, err := f.a.Store.GetIssueByKey(t.Context(), f.answer.last(t).GetKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.CancelIssue(t.Context(), first.ID, "test", "not wanted"); err != nil {
		t.Fatal(err)
	}
	f.request(t, "r2", "task", "Add retry")
	if n := len(f.host.written()); n != 2 {
		t.Errorf("the host got %d issues, want 2", n)
	}
	if again := f.answer.last(t); again.GetError() != "" || again.GetKey() == first.Key {
		t.Errorf("answer = %+v", again)
	}
}
