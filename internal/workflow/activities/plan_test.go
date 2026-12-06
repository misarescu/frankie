package activities

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

const breakdownJSON = `{"summary":"two steps","items":[
  {"id":"s1","type":"story","title":"Search","body":"Find books."},
  {"id":"t1","type":"task","title":"Index titles","body":"Index.","parent":"s1"}]}`

func epicToPlan(t *testing.T) (*store.Store, IssueRunInput) {
	t.Helper()
	st, in := draftIssue(t)
	if _, err := st.Pool().Exec(t.Context(), `UPDATE issues SET type = 'epic' WHERE key = $1`, in.IssueKey); err != nil {
		t.Fatal(err)
	}
	return st, in
}

func startPlan(t *testing.T, a *Activities, in IssueRunInput) StartRunResult {
	t.Helper()
	snap := snapshot.Snapshot{Source: "built-in", BaseSHA: "abc"}
	snap.Workflow.Name, snap.Workflow.Version = snapshot.PlanName, 1
	v, err := activityEnv(a).ExecuteActivity(a.StartPlan, in, snap)
	if err != nil {
		t.Fatal(err)
	}
	var run StartRunResult
	_ = v.Get(&run)
	return run
}

func finishPlan(t *testing.T, a *Activities, out PlanOutcome) string {
	t.Helper()
	v, err := activityEnv(a).ExecuteActivity(a.FinishPlan, out)
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	_ = v.Get(&reason)
	return reason
}

// D178: planning runs as a run of the epic, which keeps its status, and a valid
// breakdown waits on the epic for a person's decision.
func TestPlanSucceeds(t *testing.T) {
	st, in := epicToPlan(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startPlan(t, a, in)
	r, err := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
	if err != nil || r.WorkflowVersion != "plan@1" || r.Status != domain.ExecRunning {
		t.Fatalf("run = %+v, %v", r, err)
	}
	if is, _ := st.GetIssueByKey(t.Context(), in.IssueKey); is.Status != domain.IssueDraft {
		t.Fatalf("epic = %s, want draft: planning does not move it", is.Status)
	}

	if reason := finishPlan(t, a, PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Result: breakdownJSON}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.Status != domain.IssueDraft || is.PlanProposal == nil || is.PlanProposal.State != domain.PlanProposed || len(is.PlanProposal.Items) != 2 || is.PlanProposal.Summary != "two steps" {
		t.Fatalf("epic = %s, plan %+v", is.Status, is.PlanProposal)
	}
	if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", r.Status)
	}
}

const splitJSON = `{"summary":"api then mobile","items":[
  {"id":"a","type":"task","title":"API","body":"Serve it.","repository":"acme/app","contract":"GET /x"},
  {"id":"m","type":"task","title":"Mobile","body":"Show it.","repository":"ACME/Mobile","contract":"GET /x"}],
 "edges":[{"from":"a","to":"m","mode":"released"}]}`

// storyAcrossRepos is a story of a project that links acme/app and acme/mobile.
func storyAcrossRepos(t *testing.T) (*store.Store, IssueRunInput) {
	t.Helper()
	st := storetest.New(t)
	ctx := t.Context()
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	app, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatal(err)
	}
	mobile, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/mobile", ProjectName: "scratch", ProjectKeyPrefix: "mob"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `DELETE FROM project_repositories WHERE repository_id = $1`, mobile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkRepositoryToProject(ctx, app.Projects[0].ID, mobile.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	story, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: app.Projects[0].ID, Type: domain.IssueStory, Title: "Show it", Status: domain.IssueDraft, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return st, IssueRunInput{IssueID: story.ID.String(), IssueKey: story.Key, Title: story.Title, Repo: "acme/app", BaseBranch: "main"}
}

// D198, D214: planning with the split input is the split of an issue across
// repositories, whatever its type label: a valid split waits on the issue, its repositories checked against the ones the project
// links, and the story keeps its status.
func TestPlanSplitsAStory(t *testing.T) {
	st, in := storyAcrossRepos(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startPlan(t, a, in)

	if reason := finishPlan(t, a, PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Split: true, Result: splitJSON}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	p := is.PlanProposal
	if is.Status != domain.IssueDraft || p == nil || p.Kind != domain.PlanSplit || p.State != domain.PlanProposed || len(p.Items) != 2 || len(p.Edges) != 1 || p.Edges[0].Mode != domain.DependencyReleased {
		t.Fatalf("story = %s, plan %+v", is.Status, p)
	}

	for name, result := range map[string]string{
		"a breakdown":             breakdownJSON,
		"a repository not linked": strings.Replace(splitJSON, "acme/app", "acme/web", 1),
		"one sub-issue":           `{"items":[{"id":"a","type":"task","title":"API","body":"","repository":"acme/app"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			st, in := storyAcrossRepos(t)
			a := &Activities{Store: st, Log: quietLog()}
			run := startPlan(t, a, in)
			reason := finishPlan(t, a, PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Split: true, Result: result})
			if !strings.Contains(reason, "not a split of the issue") {
				t.Errorf("reason = %q", reason)
			}
			if is, _ := st.GetIssueByKey(t.Context(), in.IssueKey); is.PlanProposal != nil {
				t.Errorf("a bad split left %+v", is.PlanProposal)
			}
		})
	}
}

// D198: the planner is told to split a story, and which repositories it may use.
func TestStepPromptForASplit(t *testing.T) {
	in := IssueRunInput{IssueKey: "app-1", Title: "Show it", Spec: "Add a field.", BaseBranch: "main", SplitRepos: []string{"acme/app", "acme/mobile"},
		PlanFeedback: "Put the library first.", PlanPrevious: `{"items":[]}`}
	p := StepPrompt(in, "agent/app-1/x", false, AgentStep{StepID: "plan", Contract: "issue-breakdown", Inputs: []string{"spec"}}, nil)
	for _, want := range []string{"It is an issue whose work spans several", "- acme/app\n- acme/mobile\n", "one sub-issue per repository", "`contract`", "\"mode\": \"together\" or \"released\"",
		"An earlier split of this issue was sent back", "Put the library first.", "The split that was sent back"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if plain := StepPrompt(IssueRunInput{IssueKey: "gc-1", Title: "Search", BaseBranch: "main"}, "b", false, AgentStep{StepID: "plan", Contract: "issue-breakdown"}, nil); strings.Contains(plain, "split") {
		t.Errorf("the plan of an epic mentions a split:\n%s", plain)
	}
}

// D178: a result outside the contract, or a failed session, fails the run and
// leaves the epic as it was.
func TestPlanFails(t *testing.T) {
	for name, out := range map[string]PlanOutcome{
		"not a breakdown": {Succeeded: true, Result: `{"items":[]}`},
		"unknown field":   {Succeeded: true, Result: `{"items":[{"id":"t1","type":"task","title":"T","body":"","cost":1}]}`},
		"session failed":  {Succeeded: false, Reason: "agent session failed: stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			st, in := epicToPlan(t)
			a := &Activities{Store: st, Log: quietLog()}
			run := startPlan(t, a, in)
			out.IssueID, out.RunID = in.IssueID, run.RunID
			reason := finishPlan(t, a, out)
			if reason == "" {
				t.Fatal("no reason")
			}
			if !out.Succeeded && !strings.Contains(reason, "stopped") {
				t.Errorf("reason = %q", reason)
			}
			is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
			if is.Status != domain.IssueDraft || is.PlanProposal != nil {
				t.Errorf("epic = %s, plan %+v", is.Status, is.PlanProposal)
			}
			if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecFailed {
				t.Errorf("run = %s, want failed", r.Status)
			}
			events, _ := st.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 100)
			if len(events) == 0 {
				t.Error("the transcript does not say why the planning ended")
			}
		})
	}
}

// D178: the planner's task names what the epic has, and what a person said
// about the breakdown it replaces.
func TestStepPromptForThePlanner(t *testing.T) {
	in := IssueRunInput{IssueKey: "gc-1", Title: "Search", Spec: "Let readers search.", BaseBranch: "main",
		Children:     []ExistingIssue{{Key: "gc-2", Type: "task", Title: "Index titles", Status: "awaiting_human"}},
		PlanFeedback: "Split the search box from the results.", PlanPrevious: `{"items":[]}`}
	p := StepPrompt(in, "agent/gc-1/search", false, AgentStep{StepID: "plan", Contract: "issue-breakdown", Inputs: []string{"spec"}}, nil)
	for _, want := range []string{"Let readers search.", "- gc-2 (task, awaiting human): Index titles", "An earlier breakdown of this issue was sent back",
		"Split the search box from the results.", `{"items":[]}`, "only the JSON result"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	plain := StepPrompt(IssueRunInput{IssueKey: "gc-1", Title: "Search", BaseBranch: "main"}, "b", false, AgentStep{StepID: "plan", Contract: "issue-breakdown"}, nil)
	if strings.Contains(plain, "already has") || strings.Contains(plain, "sent back") {
		t.Errorf("a first plan of a new epic mentions earlier work:\n%s", plain)
	}
}

// D214: an issue of any type label is planned into a breakdown when it is a leaf;
// the type does not decide, so a generic issue is planned like an epic.
func TestPlanBreakdownOfAGenericIssue(t *testing.T) {
	st, in := draftIssue(t)
	if _, err := st.Pool().Exec(t.Context(), `UPDATE issues SET type = 'issue' WHERE key = $1`, in.IssueKey); err != nil {
		t.Fatal(err)
	}
	a := &Activities{Store: st, Log: quietLog()}
	run := startPlan(t, a, in)
	if reason := finishPlan(t, a, PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Result: breakdownJSON}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if p := is.PlanProposal; p == nil || p.Kind != domain.PlanBreakdown || p.State != domain.PlanProposed {
		t.Fatalf("plan = %+v", p)
	}
}

// fakePlanWriter writes each unwritten item of a plan as a draft recorded with
// its item, as issuewrite.Writer.WritePlan does, and counts its calls.
type fakePlanWriter struct {
	st      *store.Store
	calls   int
	failOn  int // the item (1-based) the writer stops at; 0 never
	written int
	by      string
}

func (f *fakePlanWriter) WritePlan(ctx context.Context, _ issuewrite.IssueReader, epic domain.Issue, p domain.PlanProposal, by string) ([]string, error) {
	f.calls++
	f.by = by
	order, err := domain.OrderPlanItems(p.Items)
	if err != nil {
		return nil, err
	}
	for _, it := range order {
		if _, done := p.WrittenKey(it.ID); done {
			continue
		}
		if f.failOn > 0 && f.written+1 == f.failOn {
			f.failOn = 0
			return nil, errors.New("the host is down")
		}
		f.written++
		if _, _, err := f.st.RecordWrittenIssue(ctx, store.WrittenIssue{NewIssue: store.NewIssue{ProjectID: epic.ProjectID, ParentID: &epic.ID, Type: it.Type, Title: it.Title,
			SourceRef: fmt.Sprintf("https://github.com/o/r/issues/%d", 100+f.written), CreatedBy: by}, Plan: &store.PlanTag{EpicID: epic.ID, ItemID: it.ID}}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func setAutoPlans(t *testing.T, st *store.Store, in IssueRunInput) {
	t.Helper()
	is, err := st.GetIssueByKey(t.Context(), in.IssueKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectPlanApproval(t.Context(), is.ProjectID, "auto"); err != nil {
		t.Fatal(err)
	}
}

// M21 (D273): with planApproval: auto the planner's breakdown is written at
// once, as agent:planner, and nothing waits in the inbox.
func TestPlanAutoWritesAtOnce(t *testing.T) {
	st, in := epicToPlan(t)
	setAutoPlans(t, st, in)
	w := &fakePlanWriter{st: st}
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: w}
	run := startPlan(t, a, in)
	out := PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Result: breakdownJSON}
	if reason := finishPlan(t, a, out); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.PlanProposal != nil || w.calls != 1 || w.written != 2 || w.by != "agent:planner" {
		t.Fatalf("plan %+v, calls %d, written %d, by %q", is.PlanProposal, w.calls, w.written, w.by)
	}
	kids, _ := st.ListIssueChildren(t.Context(), is.ID)
	if len(kids) != 2 || !kids[0].Planned || kids[0].CreatedBy != "agent:planner" {
		t.Errorf("children = %+v", kids)
	}
	if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", r.Status)
	}
	// A retried activity writes nothing twice.
	if reason := finishPlan(t, a, out); reason != "" {
		t.Fatalf("retry reason = %q", reason)
	}
	if kids, _ := st.ListIssueChildren(t.Context(), is.ID); len(kids) != 2 || w.written != 2 {
		t.Errorf("after a retry: %d children, %d written", len(kids), w.written)
	}
}

// M21 (D273): a host that stops half way leaves the plan waiting with what was
// written, and the activity's retry continues after it.
func TestPlanAutoContinuesAfterAStop(t *testing.T) {
	st, in := epicToPlan(t)
	setAutoPlans(t, st, in)
	w := &fakePlanWriter{st: st, failOn: 2}
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: w}
	run := startPlan(t, a, in)
	out := PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Result: breakdownJSON}
	if _, err := activityEnv(a).ExecuteActivity(a.FinishPlan, out); err == nil {
		t.Fatal("a stopped write did not fail the activity")
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if p := is.PlanProposal; p == nil || p.State != domain.PlanProposed || len(p.Written) != 1 || p.WriteError == "" {
		t.Fatalf("plan after the stop = %+v", p)
	}
	if reason := finishPlan(t, a, out); reason != "" {
		t.Fatalf("retry reason = %q", reason)
	}
	is, _ = st.GetIssueByKey(t.Context(), in.IssueKey)
	if kids, _ := st.ListIssueChildren(t.Context(), is.ID); is.PlanProposal != nil || len(kids) != 2 || w.written != 2 {
		t.Errorf("after the retry: plan %+v, %d children, %d written", is.PlanProposal, len(kids), w.written)
	}
}

// M21 (D273): planApproval: required (the default) still waits for a person,
// even where a writer exists.
func TestPlanRequiredStillWaits(t *testing.T) {
	st, in := epicToPlan(t)
	w := &fakePlanWriter{st: st}
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: w}
	run := startPlan(t, a, in)
	if reason := finishPlan(t, a, PlanOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Result: breakdownJSON}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.PlanProposal == nil || is.PlanProposal.State != domain.PlanProposed || w.calls != 0 {
		t.Fatalf("plan %+v, writer calls %d", is.PlanProposal, w.calls)
	}
}
