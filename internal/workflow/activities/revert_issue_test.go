package activities

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

const revertSnapshot = `{"workflow":{"name":"default-build","version":1,"steps":[
 {"id":"code","agent":{"role":"coder"}},
 {"id":"checks","gate":{"type":"command","run":["mise run test"]}},
 {"id":"review","gate":{"type":"agent-verdict"}}]},
 "mergeMethod":"merge","egressAllow":["registry.npmjs.org"]}`

// mergedIssueFixture is an issue of acme/app whose change request #201 the
// merge queue merged.
type mergedIssueFixture struct {
	a     *Activities
	issue domain.Issue
	cr    domain.ChangeRequest
}

func newMergedIssueFixture(t *testing.T) *mergedIssueFixture {
	t.Helper()
	return newMergedIssueFixtureWith(t, revertSnapshot)
}

// newMergedIssueFixtureWith is newMergedIssueFixture for a run that merged
// under snapshot.
func newMergedIssueFixtureWith(t *testing.T, snapshot string) *mergedIssueFixture {
	t.Helper()
	ctx := t.Context()
	st := storetest.New(t)
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	app, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/app", BaseBranch: "trunk", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: app.Projects[0].ID, Type: domain.IssueTask, Title: "Search by ISBN",
		Status: domain.IssueReady, CreatedBy: "test", Labels: []string{"search"}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(ctx, store.NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(snapshot), WorkflowVersion: "default-build@1",
		TemporalWorkflowID: "issue-" + is.Key, TemporalRunID: "the-merged-run"})
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []domain.ExecStatus{domain.ExecRunning, domain.ExecSucceeded} {
		from := map[domain.ExecStatus]domain.ExecStatus{domain.ExecRunning: domain.ExecPending, domain.ExecSucceeded: domain.ExecRunning}[to]
		if _, err := st.TransitionRun(ctx, run.ID, from, to); err != nil {
			t.Fatal(err)
		}
	}
	for _, to := range []domain.IssueStatus{domain.IssueRunning, domain.IssueQueued} {
		from := map[domain.IssueStatus]domain.IssueStatus{domain.IssueRunning: domain.IssueReady, domain.IssueQueued: domain.IssueRunning}[to]
		if _, err := st.TransitionIssue(ctx, is.ID, from, to); err != nil {
			t.Fatal(err)
		}
	}
	cr, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: "acme/app", Number: 201,
		ProviderRef: "https://github.com/acme/app/pull/201", Branch: "agent/" + is.Key + "/search-by-isbn", HeadSHA: queuedHead})
	if err != nil {
		t.Fatal(err)
	}
	if is, err = st.RecordChangeRequestMerged(ctx, cr.ID, mergedAt); err != nil || is.Status != domain.IssueMerged {
		t.Fatalf("merge: %+v, %v", is, err)
	}
	return &mergedIssueFixture{a: &Activities{Store: st, Log: quietLog()}, issue: is, cr: cr}
}

func (f *mergedIssueFixture) start(t *testing.T, reason string) RevertStarted {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.StartRevert, RevertIssueInput{IssueID: f.issue.ID.String(), IssueKey: f.issue.Key,
		ChangeRequestID: f.cr.ID.String(), Reason: reason, By: "mihai"})
	if err != nil {
		t.Fatalf("StartRevert: %v", err)
	}
	var out RevertStarted
	_ = v.Get(&out)
	return out
}

// D228: a revert records a run of the issue with the definition the change
// merged under and its one step, says who asked and why, and hands the revert
// the merged change request, the repository's base branch, the queue's
// command gates and the merge method. A retry finds the same run and step.
func TestStartRevert(t *testing.T) {
	f := newMergedIssueFixture(t)
	out := f.start(t, " search broke the catalogue ")
	if out.Refused != "" || out.RunID == "" {
		t.Fatalf("started = %+v", out)
	}
	req := out.Request
	if req.RunID != out.RunID || req.WorkflowID != "default-test-workflow-id" || req.Coordinator != req.WorkflowID || req.SetID != "" ||
		req.StepID != RevertStepID || req.Attempt != 1 || req.Number != 201 || req.Branch != f.cr.Branch {
		t.Errorf("request = %+v", req)
	}
	if req.Issue.Repo != "acme/app" || req.Issue.BaseBranch != "trunk" || req.Issue.IssueKey != f.issue.Key || req.Issue.EgressAllow[0] != "registry.npmjs.org" {
		t.Errorf("issue = %+v", req.Issue)
	}
	if req.Member.ChangeRequestID != f.cr.ID.String() || req.Member.MergeSHA != mergedAt || !req.Member.Merged || req.Member.BaseSHA != "" {
		t.Errorf("member = %+v", req.Member)
	}
	if len(req.Gates) != 1 || req.Gates[0].StepID != "checks" || req.Method != domain.MergeCommit {
		t.Errorf("gates %+v, method %s", req.Gates, req.Method)
	}
	if req.Why != "Reverted from Frankie by mihai: search broke the catalogue" {
		t.Errorf("why = %q", req.Why)
	}
	run, err := f.a.Store.GetRun(t.Context(), uuid.MustParse(out.RunID))
	if err != nil || run.IssueID != f.issue.ID || run.Status != domain.ExecRunning || run.WorkflowVersion != RevertWorkflowVersion ||
		!strings.Contains(string(run.WorkflowSnapshot), "default-build") {
		t.Fatalf("run = %+v, %v", run, err)
	}
	steps, _ := f.a.Store.ListStepRuns(t.Context(), run.ID)
	if len(steps) != 1 || steps[0].ID.String() != req.StepRunID || steps[0].StepID != RevertStepID {
		t.Errorf("steps = %+v", steps)
	}
	events, _ := f.a.Store.ListRunEvents(t.Context(), run.ID, 0, 100)
	var said domain.Intervention
	for _, e := range events {
		if e.Type == domain.EventIntervention {
			_ = json.Unmarshal(e.Payload, &said)
		}
	}
	if said.Action != domain.InterventionRevert || said.By != "mihai" || said.Text != " search broke the catalogue " {
		t.Errorf("intervention = %+v", said)
	}

	again := f.start(t, " search broke the catalogue ")
	if again.RunID != out.RunID || again.Request.StepRunID != req.StepRunID {
		t.Errorf("retry = %+v", again)
	}
	is, _ := f.a.Store.GetIssue(t.Context(), f.issue.ID)
	if is.Status != domain.IssueMerged {
		t.Errorf("issue %s, want it to keep its status", is.Status)
	}
}

// D228: a revert that cannot be made is refused before any run is recorded.
func TestStartRevertRefused(t *testing.T) {
	f := newMergedIssueFixture(t)
	if out := f.start(t, ""); out.RunID != "" || !strings.Contains(out.Refused, "say why") {
		t.Fatalf("no reason: %+v", out)
	}
	busy, err := f.a.Store.CreateRun(t.Context(), store.NewRun{IssueID: f.issue.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "x",
		TemporalWorkflowID: "other", TemporalRunID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if out := f.start(t, "x"); out.RunID != "" || !strings.Contains(out.Refused, "has a run going") {
		t.Fatalf("busy: %+v", out)
	}
	if _, err := f.a.Store.TransitionRun(t.Context(), busy.ID, domain.ExecPending, domain.ExecCanceled); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Store.RecordChangeRequestReverted(t.Context(), f.cr.ID); err != nil {
		t.Fatal(err)
	}
	if out := f.start(t, "again"); out.RunID != "" || !strings.Contains(out.Refused, "reverted already") {
		t.Fatalf("reverted: %+v", out)
	}
	runs, _ := f.a.Store.ListIssueRuns(t.Context(), f.issue.ID)
	if len(runs) != 2 {
		t.Errorf("runs = %d, want only the merged one and the other", len(runs))
	}
}

// D228: once the revert merged, the change request it took out reads
// reverted and the run succeeded; one that did not merge fails the run with
// why and leaves the change request merged. A retry changes nothing.
func TestFinishRevert(t *testing.T) {
	for _, ok := range []bool{true, false} {
		f := newMergedIssueFixture(t)
		out := f.start(t, "broke search")
		fin := RevertFinish{RunID: out.RunID, StepRunID: out.Request.StepRunID, ChangeRequestID: f.cr.ID.String(), Succeeded: ok, Reason: "the revert's change request #202 red"}
		for range 2 {
			if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishRevert, fin); err != nil {
				t.Fatalf("FinishRevert: %v", err)
			}
		}
		run, _ := f.a.Store.GetRun(t.Context(), uuid.MustParse(out.RunID))
		step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(out.Request.StepRunID))
		crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.issue.ID)
		want, status := domain.ExecSucceeded, string(domain.ChangeRequestReverted)
		if !ok {
			want, status = domain.ExecFailed, string(domain.ChangeRequestMerged)
		}
		if run.Status != want || step.Status != want || crs[0].Status != status {
			t.Errorf("succeeded %v: run %s, step %s, change request %s", ok, run.Status, step.Status, crs[0].Status)
		}
		is, _ := f.a.Store.GetIssue(t.Context(), f.issue.ID)
		if is.Status != domain.IssueMerged {
			t.Errorf("issue %s", is.Status)
		}
	}
}

// M20 (D244): a gate that selects suites hands the revert's queue every
// queue-phase suite, none checked: nothing of Frankie's has seen the revert.
func TestStartRevertHandsTheQueueSuites(t *testing.T) {
	const snap = `{"workflow":{"name":"default-build","version":3,"steps":[
 {"id":"code","agent":{"role":"coder"}},
 {"id":"checks","gate":{"type":"command","suites":{"phase":"run"}}}]},
 "suites":[{"Name":"test","Run":["mise run test"]},{"Name":"slow","Run":["mise run slow"],"Phases":["queue"]},{"Name":"run-only","Run":["x"],"Phases":["run"]}],
 "mergeMethod":"merge"}`
	f := newMergedIssueFixtureWith(t, snap)
	out := f.start(t, "broke search")
	if out.Refused != "" || len(out.Request.Gates) != 1 {
		t.Fatalf("started = %+v", out)
	}
	var got []string
	for _, s := range out.Request.Gates[0].Suites {
		got = append(got, s.Name+"@"+s.Repo+"="+s.CheckedSHA)
	}
	if want := []string{"test@acme/app=", "slow@acme/app="}; !slices.Equal(got, want) {
		t.Errorf("queue suites = %v, want test and slow, unchecked", got)
	}
}
