package activities

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
)

// delegating starts the delegate workflow's run on a ready issue and creates the
// plan.propose step's run, as Interpret does.
func delegating(t *testing.T, a *Activities, in IssueRunInput) (run StartRunResult, stepRunID string) {
	t.Helper()
	snap := snapshot.Snapshot{Source: "built-in", BaseSHA: "abc"}
	snap.Workflow.Name, snap.Workflow.Version = "delegate", 1
	v, err := activityEnv(a).ExecuteActivity(a.StartWorkflowRun, in, snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Get(&run); err != nil {
		t.Fatal(err)
	}
	v, err = activityEnv(a).ExecuteActivity(a.StartStep, StepStart{RunID: run.RunID, StepID: "delegate", Kind: domain.StepAction, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Get(&stepRunID); err != nil {
		t.Fatal(err)
	}
	return run, stepRunID
}

func propose(t *testing.T, a *Activities, req ProposeRequest) string {
	t.Helper()
	v, err := activityEnv(a).ExecuteActivity(a.ProposePlan, req)
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	_ = v.Get(&reason)
	return reason
}

func finishDelegated(t *testing.T, a *Activities, in IssueRunInput, run StartRunResult) {
	t.Helper()
	if _, err := activityEnv(a).ExecuteActivity(a.FinishRun, FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Delegated: true}); err != nil {
		t.Fatal(err)
	}
}

// M21 (D274): with planApproval: auto a delegating run writes the lead's
// breakdown at once, the run ends and the issue goes back to ready as a parent
// waiting for its sub-issues; a retried activity writes nothing twice.
func TestProposePlanAutoWritesAndTheIssueReturnsToReady(t *testing.T) {
	st, in := readyIssue(t)
	setAutoPlans(t, st, in)
	w := &fakePlanWriter{st: st}
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: w}
	run, stepRunID := delegating(t, a, in)
	req := ProposeRequest{IssueID: in.IssueID, RunID: run.RunID, StepRunID: stepRunID, Result: breakdownJSON}

	if reason := propose(t, a, req); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.PlanProposal != nil || w.calls != 1 || w.written != 2 || w.by != "agent:planner" {
		t.Fatalf("plan %+v, calls %d, written %d, by %q", is.PlanProposal, w.calls, w.written, w.by)
	}
	if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecRunning {
		t.Errorf("run = %s: the run ends on its own, after the proposal", r.Status)
	}
	if kids, _ := st.ListIssueChildren(t.Context(), is.ID); len(kids) != 2 || !kids[0].Planned {
		t.Errorf("children = %+v", kids)
	}

	// A retry, even one that finds the proposal cleared, writes nothing twice.
	if reason := propose(t, a, req); reason != "" {
		t.Fatalf("retry reason = %q", reason)
	}
	if kids, _ := st.ListIssueChildren(t.Context(), is.ID); len(kids) != 2 || w.written != 2 || w.calls != 1 {
		t.Errorf("after a retry: %d children, %d written, %d calls", len(kids), w.written, w.calls)
	}

	finishDelegated(t, a, in, run)
	is, _ = st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.Status != domain.IssueReady {
		t.Errorf("issue = %s, want ready: a parent waiting for its sub-issues", is.Status)
	}
	if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", r.Status)
	}
	// The run's end, retried, changes nothing.
	finishDelegated(t, a, in, run)
	if is, _ = st.GetIssueByKey(t.Context(), in.IssueKey); is.Status != domain.IssueReady {
		t.Errorf("issue after a retried finish = %s", is.Status)
	}
}

// M21 (D274): the sub-issues of a delegated issue merge and it completes itself.
func TestDelegatedIssueCompletesWhenItsSubIssuesMerge(t *testing.T) {
	st, in := readyIssue(t)
	setAutoPlans(t, st, in)
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: &fakePlanWriter{st: st}}
	run, stepRunID := delegating(t, a, in)
	if reason := propose(t, a, ProposeRequest{IssueID: in.IssueID, RunID: run.RunID, StepRunID: stepRunID, Result: breakdownJSON}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	finishDelegated(t, a, in, run)
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	complete := func() []domain.Issue {
		t.Helper()
		got, err := st.CompleteSplitStories(t.Context(), is.ProjectID, "frankie")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	kids, _ := st.ListIssueChildren(t.Context(), is.ID)
	if got := complete(); len(got) != 0 {
		t.Fatalf("completed %v before its sub-issues merged", got)
	}
	for _, k := range kids {
		for _, to := range []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged} {
			from := k.Status
			if _, err := st.TransitionIssue(t.Context(), k.ID, from, to); err != nil {
				t.Fatal(err)
			}
			k.Status = to
		}
	}
	if got := complete(); len(got) != 1 || got[0].ID != is.ID || got[0].Status != domain.IssueMerged {
		t.Fatalf("completed = %+v, want the delegated issue merged", got)
	}
}

// M21 (D274): with planApproval: required the breakdown waits in the inbox, the
// run still ends and the issue returns to ready, held there by its plan.
func TestProposePlanRequiredWaitsInTheInbox(t *testing.T) {
	st, in := readyIssue(t)
	w := &fakePlanWriter{st: st}
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: w}
	run, stepRunID := delegating(t, a, in)
	req := ProposeRequest{IssueID: in.IssueID, RunID: run.RunID, StepRunID: stepRunID, Result: breakdownJSON}
	for range 2 { // and a retry changes nothing
		if reason := propose(t, a, req); reason != "" {
			t.Fatalf("reason = %q", reason)
		}
	}
	finishDelegated(t, a, in, run)
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.Status != domain.IssueReady || is.PlanProposal == nil || is.PlanProposal.State != domain.PlanProposed || len(is.PlanProposal.Items) != 2 || w.calls != 0 {
		t.Fatalf("issue %s, plan %+v, writer calls %d", is.Status, is.PlanProposal, w.calls)
	}
	if kids, _ := st.ListIssueChildren(t.Context(), is.ID); len(kids) != 0 {
		t.Errorf("sub-issues written without approval: %+v", kids)
	}
	listed, err := st.ListPlanProposals(t.Context())
	if err != nil || len(listed) != 1 || listed[0].Key != in.IssueKey {
		t.Errorf("inbox = %+v, %v", listed, err)
	}
}

// M21 (D274): a lead whose result is not a breakdown fails the run's step with
// the reason and records nothing.
func TestProposePlanRefusesAResultThatIsNotABreakdown(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog(), PlanWriter: &fakePlanWriter{st: st}}
	run, stepRunID := delegating(t, a, in)
	reason := propose(t, a, ProposeRequest{IssueID: in.IssueID, RunID: run.RunID, StepRunID: stepRunID, Result: `{"items":[]}`})
	if !strings.Contains(reason, "not an issue breakdown") {
		t.Errorf("reason = %q", reason)
	}
	if is, _ := st.GetIssueByKey(t.Context(), in.IssueKey); is.PlanProposal != nil {
		t.Errorf("a bad result left %+v", is.PlanProposal)
	}
}

// M21 (D274): a delegating run that failed is a failed issue, not a waiting parent.
func TestFinishRunDelegatedButFailedFailsTheIssue(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	run, _ := delegating(t, a, in)
	if _, err := activityEnv(a).ExecuteActivity(a.FinishRun, FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: false, Reason: "boom", Delegated: true}); err != nil {
		t.Fatal(err)
	}
	if is, _ := st.GetIssueByKey(t.Context(), in.IssueKey); is.Status != domain.IssueFailed {
		t.Errorf("issue = %s, want failed", is.Status)
	}
}

// delegatableIssue is an issue of a GitHub project on its tracker.
func delegatableIssue(t *testing.T, provider domain.GitProviderKind, typ domain.IssueType, sourceRef string) (*store.Store, IssueRunInput) {
	t.Helper()
	st, in := storyAcrossRepos(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `UPDATE git_connections SET provider = $1`, string(provider)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE issues SET type = $1, source_ref = $2 WHERE key = $3`, string(typ), sourceRef, in.IssueKey); err != nil {
		t.Fatal(err)
	}
	return st, in
}

// M21 (D274): the lead is refused where the planner API is: a bug, an issue not
// on its tracker, a git host that keeps no relations; anything else may be
// delegated.
func TestCheckDelegation(t *testing.T) {
	const ref = "https://github.com/acme/app/issues/7"
	for _, tc := range []struct {
		name     string
		provider domain.GitProviderKind
		typ      domain.IssueType
		ref      string
		want     string // a substring of the refusal, "" when allowed
	}{
		{"a task on GitHub", domain.GitProviderGitHub, domain.IssueTask, ref, ""},
		{"a bug", domain.GitProviderGitHub, domain.IssueBug, ref, "a bug is not delegated"},
		{"no tracker issue", domain.GitProviderGitHub, domain.IssueTask, "", "not on its tracker"},
		{"a host without relations", domain.GitProviderGitLab, domain.IssueTask, ref, domain.NoRelationsMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, in := delegatableIssue(t, tc.provider, tc.typ, tc.ref)
			a := &Activities{Store: st, Log: quietLog()}
			v, err := activityEnv(a).ExecuteActivity(a.CheckDelegation, in)
			if err != nil {
				t.Fatal(err)
			}
			var reason string
			_ = v.Get(&reason)
			if tc.want == "" && reason != "" || !strings.Contains(reason, tc.want) {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}
