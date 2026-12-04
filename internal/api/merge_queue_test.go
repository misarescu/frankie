package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
)

const queueRepo = "acme/widgets"

type fakeQueue struct {
	view workflow.QueueView
	// views, when set, answer per repository (a project of several, M15).
	views map[string]workflow.QueueView
	err   error
}

func (q fakeQueue) QueryWorkflowWithOptions(_ context.Context, req *client.QueryWorkflowWithOptionsRequest) (*client.QueryWorkflowWithOptionsResponse, error) {
	if q.err != nil {
		return nil, q.err
	}
	view := q.view
	if q.views != nil {
		var ok bool
		if view, ok = q.views[strings.TrimPrefix(req.WorkflowID, "merge-queue/")]; !ok || req.QueryType != workflow.MergeQueueQuery {
			return nil, errors.New("unexpected query " + req.WorkflowID + " " + req.QueryType)
		}
	} else if req.WorkflowID != "merge-queue/"+queueRepo || req.QueryType != workflow.MergeQueueQuery {
		return nil, errors.New("unexpected query " + req.WorkflowID + " " + req.QueryType)
	}
	p, err := converter.GetDefaultDataConverter().ToPayloads(view)
	if err != nil {
		return nil, err
	}
	return &client.QueryWorkflowWithOptionsResponse{QueryResult: client.NewValue(p)}, nil
}

type fakeChecks struct {
	status domain.CommitStatus
	err    error
	sha    string
}

func (c *fakeChecks) CommitStatus(_ context.Context, repo, sha string) (domain.CommitStatus, error) {
	c.sha = sha
	if repo != queueRepo {
		return domain.CommitStatus{}, errors.New("unexpected repo " + repo)
	}
	return c.status, c.err
}

// queuedIssue records an issue of acme/widgets waiting in its merge queue with
// an open change request and the enqueue step, and returns what the queue's
// query reports for it.
func queuedIssue(t *testing.T, st *store.Store, projectID uuid.UUID, title string, number int) (workflow.QueueViewEntry, domain.StepRun) {
	t.Helper()
	ctx := t.Context()
	is, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: projectID, Type: domain.IssueTask, Title: title, Status: domain.IssueQueued, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(ctx, store.NewRun{IssueID: is.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue-" + is.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: queueRepo, Number: number,
		ProviderRef: "https://github.com/acme/widgets/pull/" + string(rune('0'+number)), Branch: "agent/" + is.Key + "/x", HeadSHA: "sha-" + is.Key}); err != nil {
		t.Fatal(err)
	}
	enq, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: "enqueue", Attempt: 1, Kind: domain.StepAction})
	if err != nil {
		t.Fatal(err)
	}
	return workflow.QueueViewEntry{IssueKey: is.Key, WorkflowID: "issue-" + is.Key, RunID: run.ID.String(), StepID: "enqueue", Attempt: 1,
		Number: number, Branch: "agent/" + is.Key + "/x", HeadSHA: "sha-" + is.Key}, enq
}

// queueStep records a queue step of run in status running or succeeded.
func queueStep(t *testing.T, st *store.Store, entry workflow.QueueViewEntry, suffix string, kind domain.StepKind, attempt int, done bool) domain.StepRun {
	t.Helper()
	ctx := t.Context()
	run, err := uuid.Parse(entry.RunID)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: run, StepID: entry.StepID + suffix, Attempt: attempt, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	if sr, err = st.TransitionStepRun(ctx, sr.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if done {
		if sr, err = st.TransitionStepRun(ctx, sr.ID, domain.ExecRunning, domain.ExecSucceeded); err != nil {
			t.Fatal(err)
		}
	}
	return sr
}

// queueServer serves the API over st with the queue's sources.
func queueServer(t *testing.T, st *store.Store, queries workflow.QueueQuerier, checks CommitStatuser) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	(&Server{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Queries: queries, Checks: checks}).Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// queueProject creates the repository acme/widgets and its project (wdg).
func queueProject(t *testing.T, st *store.Store) domain.Project {
	t.Helper()
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...abcd"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: queueRepo, BaseBranch: "main",
		ProjectKeyPrefix: "wdg"}); err != nil {
		t.Fatal(err)
	}
	projects, err := st.ListProjects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if p.KeyPrefix == "wdg" {
			return p
		}
	}
	t.Fatal("no project wdg")
	return domain.Project{}
}

// D156: each entry is the issue, its change request, its position, and what
// the queue is doing with it or waiting on, since when.
func TestGetMergeQueue(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	first, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	second, enq2 := queuedIssue(t, st, p.ID, "Fix login", 2)
	queueStep(t, st, first, "-update", domain.StepAction, 1, true)
	queueStep(t, st, first, "-checks", domain.StepGate, 1, true)
	ci := queueStep(t, st, first, "-ci", domain.StepGate, 1, false)
	if _, err := st.SetStepRunCommit(t.Context(), ci.ID, "updated-sha"); err != nil {
		t.Fatal(err)
	}
	checks := &fakeChecks{status: domain.CommitStatus{State: domain.CheckPending, Checks: []domain.Check{
		{Name: "build", State: domain.CheckSuccess, URL: "https://ci/build"}, {Name: "e2e", State: domain.CheckPending}}}}
	srv := queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo, Current: &first, Pending: []workflow.QueueViewEntry{second}}}, checks)

	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if got.Repo != queueRepo || got.BaseBranch != "main" || got.Source != "workflow" || len(got.Entries) != 2 {
		t.Fatalf("queue = %+v", got)
	}
	a, b := got.Entries[0], got.Entries[1]
	if a.Position != 1 || a.IssueKey != first.IssueKey || a.IssueTitle != "Add search" || a.ChangeRequestNumber != 1 ||
		a.ChangeRequestURL != "https://github.com/acme/widgets/pull/1" || a.State != "ci" || a.Step != "ci" || a.StepStatus != "running" || a.Since == nil || a.Tries != 1 {
		t.Errorf("current = %+v", a)
	}
	if len(a.Checks) != 2 || a.Checks[0] != (queueCheckJSON{Name: "build", State: "success", URL: "https://ci/build"}) || a.Checks[1].Name != "e2e" || a.Checks[1].State != "pending" {
		t.Errorf("checks = %+v", a.Checks)
	}
	if checks.sha != "updated-sha" {
		t.Errorf("checks read at %q, want the commit the CI wait recorded", checks.sha)
	}
	if b.Position != 2 || b.IssueKey != second.IssueKey || b.State != "waiting" || b.Since == nil || b.Since.Before(enq2.CreatedAt) || len(b.Checks) != 0 {
		t.Errorf("pending = %+v", b)
	}
}

// What the current entry is doing follows its newest queue step.
func TestGetMergeQueueStates(t *testing.T) {
	tests := []struct {
		name  string
		steps func(*testing.T, *store.Store, workflow.QueueViewEntry)
		want  string
		step  string
	}{
		{name: "no step yet", steps: func(*testing.T, *store.Store, workflow.QueueViewEntry) {}, want: "starting"},
		{name: "updating", steps: func(t *testing.T, st *store.Store, e workflow.QueueViewEntry) {
			queueStep(t, st, e, "-update", domain.StepAction, 1, false)
		}, want: "updating", step: "update"},
		{name: "re-running a gate", steps: func(t *testing.T, st *store.Store, e workflow.QueueViewEntry) {
			queueStep(t, st, e, "-update", domain.StepAction, 1, true)
			queueStep(t, st, e, "-checks", domain.StepGate, 1, false)
		}, want: "gates", step: "checks"},
		{name: "merging", steps: func(t *testing.T, st *store.Store, e workflow.QueueViewEntry) {
			queueStep(t, st, e, "-update", domain.StepAction, 1, true)
			queueStep(t, st, e, "-ci", domain.StepGate, 1, true)
			queueStep(t, st, e, "-merge", domain.StepAction, 1, false)
		}, want: "merging", step: "merge"},
		{name: "updated again after the base moved", steps: func(t *testing.T, st *store.Store, e workflow.QueueViewEntry) {
			queueStep(t, st, e, "-update", domain.StepAction, 1, true)
			queueStep(t, st, e, "-ci", domain.StepGate, 1, true)
			queueStep(t, st, e, "-merge", domain.StepAction, 1, true)
			queueStep(t, st, e, "-update", domain.StepAction, 2, false)
		}, want: "updating", step: "update"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, _, _, _ := testServer(t)
			p := queueProject(t, st)
			e, _ := queuedIssue(t, st, p.ID, "Add search", 1)
			tt.steps(t, st, e)
			srv := queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo, Current: &e}}, &fakeChecks{})
			var got mergeQueueJSON
			if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 1 {
				t.Fatalf("GET = %d, %+v", code, got)
			}
			if g := got.Entries[0]; g.State != tt.want || g.Step != tt.step {
				t.Errorf("entry = %+v, want state %s step %s", g, tt.want, tt.step)
			}
		})
	}
}

// The run's merge approval (`<enqueue>-approval`, D92) is recorded before the
// entry joins the queue: it is not a queue step, so an entry the queue has not
// started on is starting, not re-running a gate called approval (M16 live run).
func TestGetMergeQueueIgnoresStepsBeforeTheEntryJoined(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	e, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	queueStep(t, st, e, "-approval", domain.StepGate, 2, true)
	run, err := uuid.Parse(e.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run, StepID: e.StepID, Attempt: 2, Kind: domain.StepAction}); err != nil {
		t.Fatal(err)
	}
	e.Attempt = 2
	srv := queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo, Current: &e}}, &fakeChecks{})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 1 {
		t.Fatalf("GET = %d, %+v", code, got)
	}
	if g := got.Entries[0]; g.State != "starting" || g.Step != "" {
		t.Errorf("entry = %+v, want starting with no step", g)
	}

	queueStep(t, st, e, "-update", domain.StepAction, 2, false)
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 1 {
		t.Fatalf("GET = %d, %+v", code, got)
	}
	if g := got.Entries[0]; g.State != "updating" || g.Step != "update" {
		t.Errorf("entry = %+v, want updating", g)
	}
}

// A finished CI wait reports the checks it recorded; a provider that cannot
// be read leaves them out but not the entry.
func TestGetMergeQueueChecksSources(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	e, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	queueStep(t, st, e, "-update", domain.StepAction, 1, true)
	ci := queueStep(t, st, e, "-ci", domain.StepGate, 1, false)
	view := fakeQueue{view: workflow.QueueView{Repo: queueRepo, Current: &e}}

	srv := queueServer(t, st, view, &fakeChecks{err: errors.New("rate limited")})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 1 || got.Entries[0].State != "ci" || len(got.Entries[0].Checks) != 0 {
		t.Fatalf("provider down: %d %+v", code, got)
	}

	details := []byte(`{"sha":"x","state":"success","checks":[{"name":"build","state":"success"}]}`)
	if _, err := st.RecordGateResult(t.Context(), store.NewGateResult{StepRunID: ci.ID, Type: domain.GateProviderChecks, Policy: domain.GateBlocking, Verdict: domain.GatePass, Details: details}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionStepRun(t.Context(), ci.ID, domain.ExecRunning, domain.ExecSucceeded); err != nil {
		t.Fatal(err)
	}
	got = mergeQueueJSON{}
	if code := getJSON(t, queueServer(t, st, view, nil).URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK ||
		len(got.Entries) != 1 || len(got.Entries[0].Checks) != 1 || got.Entries[0].Checks[0].Name != "build" {
		t.Fatalf("recorded checks: %d %+v", code, got)
	}
}

func TestGetMergeQueueEmptyAndErrors(t *testing.T) {
	st, _, _, _ := testServer(t)
	queueProject(t, st)

	var got mergeQueueJSON
	if code := getJSON(t, queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo}}, nil).URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK ||
		got.Entries == nil || len(got.Entries) != 0 || got.Repo != queueRepo {
		t.Errorf("empty queue: %d %+v", code, got)
	}
	if code := getJSON(t, queueServer(t, st, fakeQueue{err: errors.New("temporal down")}, nil).URL+"/api/projects/wdg/merge-queue", nil); code != http.StatusBadGateway {
		t.Errorf("temporal down = %d, want 502", code)
	}
	srv := queueServer(t, st, fakeQueue{}, nil)
	if code := getJSON(t, srv.URL+"/api/projects/nope/merge-queue", nil); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}
	// gc has no repository: nothing to queue, not an error.
	if code := getJSON(t, srv.URL+"/api/projects/gc/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 0 {
		t.Errorf("project without repository = %d %+v", code, got)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/projects/wdg/merge-queue", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", resp.StatusCode)
	}
}

// Without Temporal the queue is read from the open change requests of the
// project's queued issues, oldest first.
func TestGetMergeQueueFromDatabase(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	first, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	queueStep(t, st, first, "-update", domain.StepAction, 1, false)
	queuedIssue(t, st, p.ID, "Fix login", 2)

	var got mergeQueueJSON
	if code := getJSON(t, queueServer(t, st, nil, nil).URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if got.Source != "database" || len(got.Entries) != 2 || got.Entries[0].IssueKey != first.IssueKey || got.Entries[0].State != "updating" ||
		got.Entries[1].State != "waiting" || got.Entries[1].Position != 2 {
		t.Errorf("queue = %+v", got)
	}
}

// M15 (D179): a project of several repositories shows each one's queue, in the
// declared order, and groups a change set's members: a green one holds the head
// and says which repositories it waits for.
func TestGetMergeQueueOfSeveralRepositories(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) != 1 {
		t.Fatalf("connections = %v, %v", conns, err)
	}
	if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conns[0].ID, FullName: "acme/mobile", BaseBranch: "develop", ProjectName: p.Name, By: "ana"}); err != nil {
		t.Fatal(err)
	}
	held, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	held.SetID, held.Held = "set-1", true
	checking := workflow.QueueViewEntry{IssueKey: held.IssueKey, WorkflowID: held.WorkflowID, RunID: held.RunID, StepID: "merge/mobile", Attempt: 1, Number: 4, Branch: held.Branch, SetID: "set-1"}
	behind := workflow.QueueViewEntry{IssueKey: "wdg-9", Number: 5, SetID: "set-2"}
	revert := workflow.QueueViewEntry{IssueKey: held.IssueKey, Number: 10, SetID: "set-0", Revert: true}
	queries := fakeQueue{views: map[string]workflow.QueueView{
		queueRepo:     {Repo: queueRepo, Current: &held},
		"acme/mobile": {Repo: "acme/mobile", Current: &checking, Pending: []workflow.QueueViewEntry{behind, revert}},
	}}
	srv := queueServer(t, st, queries, &fakeChecks{})

	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if got.Repo != queueRepo || len(got.Entries) != 1 || len(got.Queues) != 2 {
		t.Fatalf("queue = %+v", got)
	}
	api, mobile := got.Queues[0], got.Queues[1]
	if api.Repo != queueRepo || !api.Primary || api.BaseBranch != "main" || mobile.Repo != "acme/mobile" || mobile.Primary || mobile.BaseBranch != "develop" {
		t.Errorf("queues = %+v, %+v: the primary's first, then each in the declared order", api, mobile)
	}
	h := api.Entries[0]
	if h.State != "held" || h.Repo != queueRepo || h.SetID != "set-1" || !slices.Equal(h.SetRepos, []string{queueRepo, "acme/mobile"}) || !slices.Equal(h.WaitingFor, []string{"acme/mobile"}) {
		t.Errorf("held entry = %+v", h)
	}
	if !slices.Equal(got.Entries[0].WaitingFor, h.WaitingFor) {
		t.Errorf("top-level entries are not the primary's: %+v", got.Entries)
	}
	c := mobile.Entries[0]
	if c.State == "held" || c.Repo != "acme/mobile" || c.SetID != "set-1" || !slices.Equal(c.SetRepos, []string{queueRepo, "acme/mobile"}) || len(c.WaitingFor) != 0 {
		t.Errorf("checking entry = %+v", c)
	}
	if b := mobile.Entries[1]; b.SetID != "set-2" || !slices.Equal(b.SetRepos, []string{"acme/mobile"}) || b.State != "waiting" {
		t.Errorf("waiting entry = %+v", b)
	}
	if r := mobile.Entries[2]; !r.Revert || r.SetID != "set-0" || len(r.SetRepos) != 0 {
		t.Errorf("revert entry = %+v", r)
	}
}

// D190: a repository's merge queue is one whichever project an issue is in, so
// the database view of a project that shares a repository lists the other
// project's queued issues in it too.
func TestGetMergeQueueFromDatabaseOfASharedRepository(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) != 1 {
		t.Fatalf("connections = %v, %v", conns, err)
	}
	other, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conns[0].ID, FullName: "acme/gateway", ProjectKeyPrefix: "gw"})
	if err != nil {
		t.Fatal(err)
	}
	widgets, err := st.GetRepositoryByFullName(t.Context(), queueRepo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkRepositoryToProject(t.Context(), other.Projects[0].ID, widgets.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	mine, _ := queuedIssue(t, st, p.ID, "Add search", 1)
	theirs, _ := queuedIssue(t, st, other.Projects[0].ID, "Route it", 2)

	var got mergeQueueJSON
	if code := getJSON(t, queueServer(t, st, nil, nil).URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if len(got.Entries) != 2 || got.Entries[0].IssueKey != mine.IssueKey || got.Entries[1].IssueKey != theirs.IssueKey {
		t.Errorf("queue of acme/widgets = %+v, want both projects' issues in arrival order", got.Entries)
	}
}

// A batch is listed once, in merge order, with each entry's place, candidate
// commit and state: the first merging, the second green and waiting, the third
// syncing, and one behind the batch still waiting (M16, D206).
func TestGetMergeQueueBatch(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	a, _ := queuedIssue(t, st, p.ID, "A", 1)
	b, _ := queuedIssue(t, st, p.ID, "B", 2)
	c, _ := queuedIssue(t, st, p.ID, "C", 3)
	d, _ := queuedIssue(t, st, p.ID, "D", 4)
	a.Candidate, b.Candidate, c.Candidate = "cand-a", "cand-b", "cand-c"
	queueStep(t, st, a, "-update", domain.StepAction, 1, true)
	queueStep(t, st, a, "-ci", domain.StepGate, 1, true)
	queueStep(t, st, a, "-merge", domain.StepAction, 1, false)
	queueStep(t, st, b, "-update", domain.StepAction, 1, true)
	queueStep(t, st, b, "-ci", domain.StepGate, 1, true)
	queueStep(t, st, c, "-update", domain.StepAction, 1, true)
	queueStep(t, st, c, "-sync", domain.StepAction, 1, false)
	view := workflow.QueueView{Repo: queueRepo, Current: &a, Batch: []workflow.QueueViewEntry{a, b, c}, Pending: []workflow.QueueViewEntry{d}}
	srv := queueServer(t, st, fakeQueue{view: view}, &fakeChecks{})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	type want struct {
		state     string
		pos, size int
		candidate string
	}
	wants := []want{{"merging", 1, 3, "cand-a"}, {"green", 2, 3, "cand-b"}, {"syncing", 3, 3, "cand-c"}, {"waiting", 0, 0, ""}}
	if len(got.Entries) != len(wants) {
		t.Fatalf("entries = %+v, want %d", got.Entries, len(wants))
	}
	for i, w := range wants {
		g := got.Entries[i]
		if g.Position != i+1 || g.State != w.state || g.BatchPosition != w.pos || g.BatchSize != w.size || g.CandidateSHA != w.candidate {
			t.Errorf("entry %d = %+v, want %+v", i+1, g, w)
		}
	}
}

// While the queue waits for more change requests to fill a batch, the view says until when.
func TestGetMergeQueueFilling(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	a, _ := queuedIssue(t, st, p.ID, "A", 1)
	until := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	srv := queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo, Pending: []workflow.QueueViewEntry{a}, FillingUntil: until}}, &fakeChecks{})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if got.FillingUntil == nil || !got.FillingUntil.Equal(until) || len(got.Queues) != 1 || got.Queues[0].FillingUntil == nil {
		t.Errorf("filling_until = %v, queues %+v, want %v", got.FillingUntil, got.Queues, until)
	}
}

// A red entry's branch being put back reads as resetting.
func TestGetMergeQueueBatchResetting(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	a, _ := queuedIssue(t, st, p.ID, "A", 1)
	b, _ := queuedIssue(t, st, p.ID, "B", 2)
	queueStep(t, st, b, "-update", domain.StepAction, 1, true)
	queueStep(t, st, b, "-reset", domain.StepAction, 1, false)
	srv := queueServer(t, st, fakeQueue{view: workflow.QueueView{Repo: queueRepo, Current: &a, Batch: []workflow.QueueViewEntry{a, b}}}, &fakeChecks{})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 2 {
		t.Fatalf("GET = %d, %+v", code, got)
	}
	if g := got.Entries[1]; g.State != "resetting" || g.Step != "reset" {
		t.Errorf("entry = %+v", g)
	}
}

// A batched entry that went back to pending and is tried again is read by its
// current pass: the steps of the pass before are history, so it starts over
// instead of showing the old pass's merge (M16, D206). A synced entry's wait
// for CI on the synced commit reads as ci.
func TestGetMergeQueueBatchPasses(t *testing.T) {
	st, _, _, _ := testServer(t)
	p := queueProject(t, st)
	a, _ := queuedIssue(t, st, p.ID, "A", 1)
	b, _ := queuedIssue(t, st, p.ID, "B", 2)
	c, _ := queuedIssue(t, st, p.ID, "C", 3)
	a.BatchSize, b.BatchSize, c.BatchSize = 3, 3, 3
	a.Passes = 1 // pass 2 is attempt 2: nothing recorded yet
	queueStep(t, st, a, "-update", domain.StepAction, 1, true)
	queueStep(t, st, a, "-ci", domain.StepGate, 1, true)
	queueStep(t, st, a, "-merge", domain.StepAction, 1, true)
	queueStep(t, st, b, "-update", domain.StepAction, 1, true)
	queueStep(t, st, b, "-ci", domain.StepGate, 1, true)
	queueStep(t, st, b, "-sync", domain.StepAction, 1, true)
	queueStep(t, st, b, "-sync-ci", domain.StepGate, 1, false)
	c.Passes = 2 // attempt 3
	queueStep(t, st, c, "-update", domain.StepAction, 3, true)
	queueStep(t, st, c, "-ci", domain.StepGate, 3, true)
	view := workflow.QueueView{Repo: queueRepo, Current: &a, Batch: []workflow.QueueViewEntry{a, b, c}}
	srv := queueServer(t, st, fakeQueue{view: view}, &fakeChecks{})
	var got mergeQueueJSON
	if code := getJSON(t, srv.URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK || len(got.Entries) != 3 {
		t.Fatalf("GET = %d, %+v", code, got)
	}
	for i, want := range []string{"starting", "ci", "green"} {
		if g := got.Entries[i]; g.State != want {
			t.Errorf("entry %d state = %q, want %q (%+v)", i+1, g.State, want, g)
		}
	}
}

// D228: the queue view lists the change requests it merged last, newest
// first, and says of each whether a person can revert it, and if not why.
func TestGetMergeQueueMerged(t *testing.T) {
	st, _, _, _ := testServer(t)
	ctx := t.Context()
	p := queueProject(t, st)
	merge := func(title string, number int, sha string) string {
		e, _ := queuedIssue(t, st, p.ID, title, number)
		is, _ := st.GetIssueByKey(ctx, e.IssueKey)
		crs, _ := st.ListChangeRequestsForIssue(ctx, is.ID)
		if _, err := st.RecordChangeRequestMerged(ctx, crs[0].ID, sha); err != nil {
			t.Fatal(err)
		}
		return e.IssueKey
	}
	byHand := merge("Fix login", 1, "")
	search := merge("Search by ISBN", 2, "m3rge")
	queuedIssue(t, st, p.ID, "Author bios", 3)

	var got mergeQueueJSON
	if code := getJSON(t, queueServer(t, st, nil, nil).URL+"/api/projects/wdg/merge-queue", &got); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if len(got.Merged) != 2 || len(got.Entries) != 1 {
		t.Fatalf("merged %+v, entries %d", got.Merged, len(got.Entries))
	}
	m := got.Merged[0]
	if m.IssueKey != search || m.Number != 2 || m.Status != "merged" || m.MergeSHA != "m3rge" || m.MergedAt == nil || m.RevertRefusal != "" || m.Reverting {
		t.Errorf("newest = %+v", m)
	}
	if h := got.Merged[1]; h.IssueKey != byHand || !strings.Contains(h.RevertRefusal, "merged on the git host") {
		t.Errorf("merged by hand = %+v", h)
	}
}
