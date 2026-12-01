package activities

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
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
	for _, want := range []string{"Let readers search.", "- gc-2 (task, awaiting human): Index titles", "An earlier breakdown of this epic was sent back",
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
