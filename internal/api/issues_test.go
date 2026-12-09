package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// boardFixture adds an epic with three tasks to the test server's project:
// gc-2 epic > gc-3, gc-4, gc-5, where gc-4 and gc-5 wait for gc-3, and gc-5 for
// the running gc-1 as well. gc-1 (from testServer) has one run.
func boardFixture(t *testing.T, st *store.Store, run domain.Run) map[string]domain.Issue {
	t.Helper()
	ctx := t.Context()
	running, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetProject(ctx, running.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(typ domain.IssueType, title string, parent *domain.Issue) domain.Issue {
		in := store.NewIssue{ProjectID: p.ID, Type: typ, Title: title, CreatedBy: "t", Labels: []string{"factory"}}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := st.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	epic := mk(domain.IssueEpic, "Search", nil)
	api := mk(domain.IssueTask, "Search API", &epic)
	ui := mk(domain.IssueTask, "Search UI", &epic)
	docs := mk(domain.IssueTask, "Search docs", &epic)
	for _, e := range [][2]domain.Issue{{ui, api}, {docs, api}, {docs, running}} {
		if err := st.AddIssueDependency(ctx, e[0].ID, e[1].ID); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]domain.Issue{"running": running, "epic": epic, "api": api, "ui": ui, "docs": docs}
}

// D59: one list carries what the board needs to draw the hierarchy and the DAG.
func TestListIssues(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is := boardFixture(t, st, run)
	// gc-6 .. gc-10: a dependency on gc-10 sorts after gc-3 by number, not before it as text would.
	var tenth domain.Issue
	for range 5 {
		var err error
		tenth, err = st.CreateIssue(t.Context(), store.NewIssue{ProjectID: is["epic"].ProjectID, Type: domain.IssueBug, Title: "filler", CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddIssueDependency(t.Context(), is["docs"].ID, tenth.ID); err != nil {
		t.Fatal(err)
	}

	// M5.1: each issue carries its newest change request.
	for _, n := range []int{7, 8} {
		if _, err := st.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: run.IssueID, RunID: run.ID, Repo: "misarescu/Goodreads-Clone",
			Number: n, ProviderRef: fmt.Sprintf("https://github.com/misarescu/Goodreads-Clone/pull/%d", n), Branch: fmt.Sprintf("agent/gc-1/try-%d", n), HeadSHA: "abc"}); err != nil {
			t.Fatal(err)
		}
	}

	var got []issueSummaryJSON
	if code := getJSON(t, srv.URL+"/api/issues?project=misarescu/Goodreads-Clone", &got); code != http.StatusOK {
		t.Fatalf("GET /api/issues = %d", code)
	}
	by := map[string]issueSummaryJSON{}
	for _, x := range got {
		by[x.Key] = x
	}
	if len(got) != 10 {
		t.Fatalf("got %d issues, want 10: %+v", len(got), got)
	}
	docs := by[is["docs"].Key]
	if docs.Parent != is["epic"].Key || docs.Type != "task" || docs.Status != "draft" ||
		!slices.Equal(docs.DependsOn, []string{is["running"].Key, is["api"].Key, "gc-10"}) || !slices.Equal(docs.Labels, []string{"factory"}) {
		t.Errorf("docs = %+v", docs)
	}
	if epic := by[is["epic"].Key]; epic.Parent != "" || epic.DependsOn == nil || len(epic.DependsOn) != 0 || epic.LatestRun != nil {
		t.Errorf("epic = %+v; want a root with no dependencies and no run", epic)
	}
	if r := by[is["running"].Key]; r.LatestRun == nil || r.LatestRun.ID != run.ID || r.LatestRun.Status != "running" {
		t.Errorf("running issue latest run = %+v, want %s running", r.LatestRun, run.ID)
	}
	if cr := by[is["running"].Key].ChangeRequest; cr == nil || cr.Number != 8 || cr.Status != "open" || !strings.HasSuffix(cr.URL, "/pull/8") {
		t.Errorf("running issue change request = %+v, want the newest, #8 open", cr)
	}
	if cr := by[is["epic"].Key].ChangeRequest; cr != nil {
		t.Errorf("epic change request = %+v, want none", cr)
	}

	for _, tt := range []struct {
		query string
		want  int
	}{
		{"", http.StatusBadRequest},
		{"?project=nope/nope", http.StatusNotFound},
	} {
		if code := getJSON(t, srv.URL+"/api/issues"+tt.query, nil); code != tt.want {
			t.Errorf("GET /api/issues%s = %d, want %d", tt.query, code, tt.want)
		}
	}
}

func TestGetIssue(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is := boardFixture(t, st, run)
	ctx := t.Context()

	sr, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddStepRunUsage(ctx, sr.ID, domain.Usage{CostUSD: 0.4, InputTokens: 1000, OutputTokens: 50}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: run.IssueID, RunID: run.ID, Repo: "misarescu/Goodreads-Clone",
		Number: 7, ProviderRef: "https://github.com/misarescu/Goodreads-Clone/pull/7", Branch: "agent/gc-1/search", HeadSHA: "abc"}); err != nil {
		t.Fatal(err)
	}

	var running issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is["running"].Key, &running); code != http.StatusOK {
		t.Fatalf("GET running issue = %d", code)
	}
	if running.Project != "misarescu/Goodreads-Clone" || running.Status != "running" || running.Title != "Add <b>search</b>" {
		t.Errorf("running = %+v", running)
	}
	if len(running.LiveRuns) != 1 || running.LiveRuns[0].ID != run.ID || running.LiveRuns[0].IssueKey != is["running"].Key {
		t.Errorf("live runs = %+v; want the issue's active run (M5.1)", running.LiveRuns)
	}
	if len(running.Runs) != 1 || running.Runs[0].ID != run.ID || running.Runs[0].CostUSD != 0.4 || running.Runs[0].Workflow != run.WorkflowVersion {
		t.Errorf("runs = %+v", running.Runs)
	}
	if running.Usage != (usageJSON{CostUSD: 0.4, InputTokens: 1000, OutputTokens: 50}) {
		t.Errorf("usage = %+v", running.Usage)
	}
	if len(running.ChangeRequests) != 1 || running.ChangeRequests[0].URL != "https://github.com/misarescu/Goodreads-Clone/pull/7" {
		t.Errorf("change requests = %+v", running.ChangeRequests)
	}
	if len(running.Dependents) != 1 || running.Dependents[0].Key != is["docs"].Key {
		t.Errorf("dependents = %+v, want [%s]", running.Dependents, is["docs"].Key)
	}

	var epic issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is["epic"].Key, &epic); code != http.StatusOK {
		t.Fatalf("GET epic = %d", code)
	}
	if keys := refKeys(epic.Children); !slices.Equal(keys, []string{is["api"].Key, is["ui"].Key, is["docs"].Key}) {
		t.Errorf("epic children = %v", keys)
	}
	if epic.Parent != nil || epic.Runs == nil || len(epic.Runs) != 0 || epic.LiveRuns == nil || epic.ChangeRequests == nil || epic.AcceptanceCriteria == nil {
		t.Errorf("epic = %+v; want no parent and empty (not null) lists", epic)
	}

	// M5.1: a sub-issue covered by its parent's start request says so.
	if _, err := st.RequestIssueStart(ctx, []uuid.UUID{is["epic"].ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	var covered issueDetailJSON
	getJSON(t, srv.URL+"/api/issues/"+is["ui"].Key, &covered)
	if covered.StartRequestedBy != "ana" || covered.StartRequestedVia != is["epic"].Key || covered.StartRequestedAt != nil {
		t.Errorf("covered sub-issue: by %q via %q at %v; want ana via %s and no request of its own",
			covered.StartRequestedBy, covered.StartRequestedVia, covered.StartRequestedAt, is["epic"].Key)
	}

	var api issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is["api"].Key, &api); code != http.StatusOK {
		t.Fatalf("GET api task = %d", code)
	}
	if api.Parent == nil || api.Parent.Key != is["epic"].Key || api.Parent.Type != "epic" {
		t.Errorf("api parent = %+v", api.Parent)
	}
	if keys := refKeys(api.Dependents); !slices.Equal(keys, []string{is["ui"].Key, is["docs"].Key}) {
		t.Errorf("api dependents = %v", keys)
	}
	var docs issueDetailJSON
	getJSON(t, srv.URL+"/api/issues/"+is["docs"].Key, &docs)
	if keys := refKeys(docs.DependsOn); !slices.Equal(keys, []string{is["running"].Key, is["api"].Key}) {
		t.Errorf("docs depends on = %v", keys)
	}

	if code := getJSON(t, srv.URL+"/api/issues/gc-999", nil); code != http.StatusNotFound {
		t.Errorf("unknown issue = %d, want 404", code)
	}
}

// D142: both issue endpoints carry the total of the issue and everything under
// it, canceled issues included; a leaf's total equals its own cost.
func TestIssueTotalCost(t *testing.T) {
	st, srv, run, _ := testServer(t)
	ctx := t.Context()
	running, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(typ domain.IssueType, status domain.IssueStatus, parent *domain.Issue) domain.Issue {
		in := store.NewIssue{ProjectID: running.ProjectID, Type: typ, Title: string(typ), Status: status, CreatedBy: "t"}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := st.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	epic := mk(domain.IssueEpic, domain.IssueDraft, nil)
	story := mk(domain.IssueStory, domain.IssueDraft, &epic)
	task := mk(domain.IssueTask, domain.IssueDraft, &story)
	canceled := mk(domain.IssueTask, domain.IssueCanceled, &story)
	for _, c := range []struct {
		issue domain.Issue
		cost  float64
	}{{epic, 0.5}, {story, 0.25}, {task, 1}, {canceled, 2}, {running, 4}} {
		r := run // the running issue's active run; the others get one each
		if c.issue.ID != running.ID {
			if r, err = st.CreateRun(ctx, store.NewRun{IssueID: c.issue.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "wf-" + c.issue.Key}); err != nil {
				t.Fatal(err)
			}
		}
		sr, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: r.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddStepRunUsage(ctx, sr.ID, domain.Usage{CostUSD: c.cost}); err != nil {
			t.Fatal(err)
		}
	}

	type costs struct{ own, total float64 }
	want := map[string]costs{
		epic.Key: {0.5, 3.75}, story.Key: {0.25, 3.25}, task.Key: {1, 1}, canceled.Key: {2, 2}, running.Key: {4, 4},
	}
	var list []issueSummaryJSON
	if code := getJSON(t, srv.URL+"/api/issues?project=misarescu/Goodreads-Clone", &list); code != http.StatusOK || len(list) != len(want) {
		t.Fatalf("GET /api/issues = %d, %d issues; want 200, %d", code, len(list), len(want))
	}
	for _, x := range list {
		if got := (costs{x.CostUSD, x.TotalCostUSD}); got != want[x.Key] {
			t.Errorf("listed %s: cost %v, total %v; want %+v", x.Key, got.own, got.total, want[x.Key])
		}
	}
	for key, w := range want {
		var d issueDetailJSON
		if code := getJSON(t, srv.URL+"/api/issues/"+key, &d); code != http.StatusOK {
			t.Fatalf("GET %s = %d", key, code)
		}
		if got := (costs{d.Usage.CostUSD, d.TotalCostUSD}); got != w {
			t.Errorf("%s page: cost %v, total %v; want %+v", key, got.own, got.total, w)
		}
	}
}

func refKeys(refs []issueRefJSON) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Key
	}
	return out
}

// D177: the page of an issue an agent opened links back to the run and step
// that proposed it, and an issue no agent opened has no such link.
func TestIssueDetailShowsWhoProposedIt(t *testing.T) {
	st, srv, run, _ := testServer(t)
	running, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	proposed, _, err := st.RecordWrittenIssue(t.Context(), store.WrittenIssue{NewIssue: store.NewIssue{ProjectID: running.ProjectID, Type: domain.IssueTask,
		Title: "Retry flake", SourceRef: "https://github.com/o/r/issues/77", Labels: []string{"factory", domain.AgentProposedLabel}, CreatedBy: "agent:coder"},
		Origin: &store.AgentOrigin{StepRunID: step.ID, RunID: run.ID, RequestID: "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Labels     []string `json:"labels"`
		ProposedBy *struct {
			RunID     string `json:"run_id"`
			StepRunID string `json:"step_run_id"`
			StepID    string `json:"step_id"`
			IssueKey  string `json:"issue_key"`
		} `json:"proposed_by"`
	}
	if code := getJSON(t, srv.URL+"/api/issues/"+proposed.Key, &got); code != http.StatusOK || got.ProposedBy == nil {
		t.Fatalf("GET issue = %d, proposed_by %+v", code, got.ProposedBy)
	}
	if p := got.ProposedBy; p.RunID != run.ID.String() || p.StepRunID != step.ID.String() || p.StepID != "implement" || p.IssueKey != running.Key ||
		!slices.Contains(got.Labels, domain.AgentProposedLabel) {
		t.Errorf("proposed_by %+v, labels %v", p, got.Labels)
	}
	got.ProposedBy = nil
	if code := getJSON(t, srv.URL+"/api/issues/"+running.Key, &got); code != http.StatusOK || got.ProposedBy != nil {
		t.Errorf("an issue no agent opened: %d, proposed_by %+v", code, got.ProposedBy)
	}
}

// D286: an issue's page carries its newest proof, with the version of the
// release it was proved in.
func TestIssueCarriesItsLatestProof_D286(t *testing.T) {
	st, srv, run, _ := testServer(t)
	ctx := t.Context()
	is, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetProject(ctx, is.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	record := func(version domain.Version, notes string, steps []string) (store.VerifyRun, domain.Release) {
		t.Helper()
		rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: "misarescu/Goodreads-Clone", SHA: uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range [][2]domain.ReleaseStatus{{domain.ReleasePending, domain.ReleaseInProgress}, {domain.ReleaseInProgress, domain.ReleaseSucceeded}} {
			if _, err := st.TransitionRelease(ctx, rel.ID, step[0], step[1], ""); err != nil {
				t.Fatal(err)
			}
		}
		if rel, err = st.SetReleaseVersion(ctx, rel.ID, "", version, "", ""); err != nil {
			t.Fatal(err)
		}
		v, err := st.CreateVerifyRun(ctx, store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease,
			ReleaseID: rel.ID, BudgetUSD: 3, TemporalWorkflowID: "verify/" + uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.RecordVerifyChanges(ctx, []store.NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: is.ID,
			Status: domain.ChangeVerified, Notes: notes, Steps: steps}}); err != nil {
			t.Fatal(err)
		}
		return v, rel
	}
	record(domain.Version{Minor: 1}, "the first pass", nil)
	time.Sleep(2 * time.Millisecond) // separate the rows so the newest is unambiguous
	newest, rel := record(domain.Version{Minor: 2}, "the second pass", []string{"open the book", "check the shelf"})

	var got issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is.Key, &got); code != http.StatusOK {
		t.Fatalf("GET issue = %d", code)
	}
	if got.Proof == nil || got.Proof.VerifyRunID != newest.ID || got.Proof.Notes != "the second pass" ||
		got.Proof.Status != "verified" || got.Proof.ReleaseVersion != rel.Version {
		t.Fatalf("proof = %+v; want the newest proof in %s", got.Proof, rel.Version)
	}
	if want := []string{"open the book", "check the shelf"}; !slices.Equal(got.Proof.Steps, want) {
		t.Errorf("steps = %+v, want %+v", got.Proof.Steps, want)
	}
}

// D159: the issue page shows the issue's flag, from its text.
func TestIssueDetailHasFlag(t *testing.T) {
	st, srv, run, _ := testServer(t)
	running, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	flagged, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: running.ProjectID, Type: domain.IssueTask, Title: "Redesign",
		Spec: "Flag: new-ui\nRedesign the shelf.", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if code := getJSON(t, srv.URL+"/api/issues/"+flagged.Key, &got); code != http.StatusOK || got["flag"] != "new-ui" {
		t.Fatalf("flagged issue = %d, flag %v", code, got["flag"])
	}
	got = nil
	if code := getJSON(t, srv.URL+"/api/issues/"+running.Key, &got); code != http.StatusOK {
		t.Fatalf("GET issue = %d", code)
	}
	if _, has := got["flag"]; has {
		t.Errorf("an issue without a flag has flag %v", got["flag"])
	}
}
