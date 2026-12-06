package activities

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
)

var triageTestCandidates = []domain.TriageCandidate{
	{Name: "feature", Description: "Build a change."}, {Name: "refactor", Description: "Restructure."}, {Name: "investigate", Description: "Report."},
}

// readyIssue is a ready issue to triage in a project with the given triage
// mode, and the run input for it, with the candidates.
func triageReadyIssue(t *testing.T, mode string) (*store.Store, IssueRunInput) {
	t.Helper()
	st, in := draftIssue(t)
	id := uuid.MustParse(in.IssueID)
	if _, err := st.TransitionIssue(t.Context(), id, domain.IssueDraft, domain.IssueReady); err != nil {
		t.Fatal(err)
	}
	is, _ := st.GetIssue(t.Context(), id)
	if err := st.SetProjectTriageMode(t.Context(), is.ProjectID, mode); err != nil {
		t.Fatal(err)
	}
	in.TriageCandidates = triageTestCandidates
	return st, in
}

func startTriage(t *testing.T, a *Activities, in IssueRunInput) StartRunResult {
	t.Helper()
	snap := snapshot.Snapshot{Source: "built-in", BaseSHA: "abc"}
	snap.Workflow.Name, snap.Workflow.Version = snapshot.TriageName, 1
	v, err := activityEnv(a).ExecuteActivity(a.StartTriage, in, snap)
	if err != nil {
		t.Fatal(err)
	}
	var run StartRunResult
	_ = v.Get(&run)
	return run
}

func finishTriage(t *testing.T, a *Activities, out TriageOutcome) string {
	t.Helper()
	v, err := activityEnv(a).ExecuteActivity(a.FinishTriage, out)
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	_ = v.Get(&reason)
	return reason
}

// M21 (D270): triage runs as a run of the ready issue, which keeps its status,
// and the issue records that it runs with the candidates it chooses among.
func TestStartTriage(t *testing.T) {
	st, in := triageReadyIssue(t, domain.TriageAuto)
	a := &Activities{Store: st, Log: quietLog()}
	run := startTriage(t, a, in)
	r, err := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
	if err != nil || r.WorkflowVersion != "triage@1" || r.Status != domain.ExecRunning {
		t.Fatalf("run = %+v, %v", r, err)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.Status != domain.IssueReady || is.Triage == nil || is.Triage.State != domain.TriageRunning || len(is.Triage.Candidates) != 3 ||
		is.Triage.RunID == nil || is.Triage.RunID.String() != run.RunID {
		t.Fatalf("issue = %s, triage %+v", is.Status, is.Triage)
	}
	if again := startTriage(t, a, in); again.RunID != run.RunID {
		t.Errorf("a retried StartTriage made run %s, want %s", again.RunID, run.RunID)
	}
}

// M21 (D270): an issue that was triaged is not triaged again, and the run the
// attempt made does not hold the issue's slot.
func TestStartTriageOfATriagedIssueFailsItsRun(t *testing.T) {
	st, in := triageReadyIssue(t, domain.TriageAuto)
	a := &Activities{Store: st, Log: quietLog()}
	// An earlier triage, under another Temporal run, already picked.
	ctx, issueID := t.Context(), uuid.MustParse(in.IssueID)
	earlier, err := st.CreateRun(ctx, store.NewRun{IssueID: issueID, WorkflowSnapshot: []byte("{}"), WorkflowVersion: "triage@1",
		TemporalWorkflowID: "triage-" + in.IssueKey, TemporalRunID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(ctx, earlier.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BeginTriage(ctx, issueID, earlier.ID, triageTestCandidates); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordTriagePick(ctx, issueID, earlier.ID, domain.TriagePick{Workflow: "refactor", Reason: "restructures"}, false); err != nil {
		t.Fatal(err)
	}

	snap := snapshot.Snapshot{Source: "built-in", BaseSHA: "abc"}
	snap.Workflow.Name, snap.Workflow.Version = snapshot.TriageName, 1
	if _, err := activityEnv(a).ExecuteActivity(a.StartTriage, in, snap); err == nil || !strings.Contains(err.Error(), "triaged already") {
		t.Fatalf("second triage: err = %v", err)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if is.Triage.State != domain.TriagePicked || is.Triage.Workflow != "refactor" {
		t.Errorf("the decision changed: %+v", is.Triage)
	}
	if _, err := st.GetActiveRunForIssue(t.Context(), is.ID); err == nil {
		t.Error("the refused triage left an active run")
	}
}

// M21 (D270): with `triage: auto` the pick is the issue's workflow at once.
func TestFinishTriageAutoPicks(t *testing.T) {
	st, in := triageReadyIssue(t, domain.TriageAuto)
	a := &Activities{Store: st, Log: quietLog()}
	run := startTriage(t, a, in)
	if reason := finishTriage(t, a, TriageOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Fallback: "feature",
		Result: `{"workflow":"refactor","reason":"it restructures the parser"}`}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	d := is.Triage
	if d.State != domain.TriagePicked || d.Workflow != "refactor" || d.Picked != "refactor" || d.Reason != "it restructures the parser" {
		t.Fatalf("triage = %+v", d)
	}
	if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", r.Status)
	}
}

// M21 (D270): with `triage: confirm` the pick waits for a person.
func TestFinishTriageConfirmWaits(t *testing.T) {
	st, in := triageReadyIssue(t, domain.TriageConfirm)
	a := &Activities{Store: st, Log: quietLog()}
	run := startTriage(t, a, in)
	if reason := finishTriage(t, a, TriageOutcome{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Fallback: "feature",
		Result: `{"workflow":"investigate","reason":"the issue asks a question"}`}); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if d := is.Triage; d.State != domain.TriageAwaiting || d.Workflow != "" || d.Picked != "investigate" {
		t.Fatalf("triage = %+v", d)
	}
}

// M21 (D270): whatever goes wrong, the issue is left able to run: the failed
// session, a result outside the contract and a workflow that is no candidate
// all record the fallback and the reason, and never hold the issue back.
func TestFinishTriageFailureFallsBack(t *testing.T) {
	for name, out := range map[string]TriageOutcome{
		"the session failed":      {Succeeded: false, Reason: "agent session failed: stopped"},
		"not json":                {Succeeded: true, Result: "I would pick refactor"},
		"no reason":               {Succeeded: true, Result: `{"workflow":"refactor"}`},
		"a workflow no candidate": {Succeeded: true, Result: `{"workflow":"perf","reason":"it is slow"}`},
		"nothing came back":       {Succeeded: false},
	} {
		t.Run(name, func(t *testing.T) {
			st, in := triageReadyIssue(t, domain.TriageConfirm)
			a := &Activities{Store: st, Log: quietLog()}
			run := startTriage(t, a, in)
			out.IssueID, out.RunID, out.Fallback = in.IssueID, run.RunID, "bug-fix"
			reason := finishTriage(t, a, out)
			if reason == "" {
				t.Fatal("a failed triage reported no reason")
			}
			is, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
			d := is.Triage
			if d.State != domain.TriageFailed || d.Workflow != "bug-fix" || d.Error != reason || d.Picked != "" {
				t.Fatalf("triage = %+v, reason %q", d, reason)
			}
			if is.Status != domain.IssueReady {
				t.Errorf("issue = %s; triage must not move it", is.Status)
			}
			if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecFailed {
				t.Errorf("run = %s, want failed", r.Status)
			}
			events, _ := st.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 50)
			var told bool
			for _, e := range events {
				told = told || (e.Type == domain.EventError && strings.Contains(string(e.Payload), "bug-fix"))
			}
			if !told {
				t.Error("the transcript does not say the issue runs the fallback")
			}
		})
	}
}

// M21 (D270): the triage prompt lists every candidate with its description,
// and only a triage run has such a list.
func TestStepPromptListsTriageCandidates(t *testing.T) {
	in := IssueRunInput{IssueKey: "gc-1", Title: "Tidy the parser", Spec: "Split parse.go in two.", BaseBranch: "main", TriageCandidates: []domain.TriageCandidate{
		{Name: "feature", Description: "Build a change."}, {Name: "refactor", Description: "Restructure\nwithout changing behavior."}}}
	got := StepPrompt(in, "agent/gc-1/tidy", false, AgentStep{Inputs: []string{"spec"}, Contract: "triage-pick"}, nil)
	for _, want := range []string{"- feature: Build a change.\n", "- refactor: Restructure without changing behavior.\n", "Split parse.go in two."} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q:\n%s", want, got)
		}
	}
	in.TriageCandidates = nil
	if got := StepPrompt(in, "agent/gc-1/tidy", false, AgentStep{Inputs: []string{"spec"}}, nil); strings.Contains(got, "candidates") {
		t.Errorf("a run without candidates lists them:\n%s", got)
	}
}
