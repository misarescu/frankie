package activities

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func TestFinishRun(t *testing.T) {
	for _, succeeded := range []bool{true, false} {
		t.Run(map[bool]string{true: "succeeded", false: "failed"}[succeeded], func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			stepID := uuid.MustParse(run.StepRunID)
			if _, err := st.TransitionStepRun(t.Context(), stepID, domain.ExecPending, domain.ExecRunning); err != nil {
				t.Fatal(err)
			}

			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, StepRunID: run.StepRunID, Succeeded: succeeded, Reason: "agent session made no changes"}
			if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
				t.Fatalf("retried FinishRun: %v", err)
			}

			wantExec, wantIssue := domain.ExecFailed, domain.IssueFailed
			if succeeded {
				wantExec, wantIssue = domain.ExecSucceeded, domain.IssueAwaitingHuman
			}
			issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
			r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
			step, _ := st.GetStepRun(t.Context(), stepID)
			if issue.Status != wantIssue || r.Status != wantExec || step.Status != wantExec {
				t.Errorf("issue %s run %s step %s; want %s/%s/%s", issue.Status, r.Status, step.Status, wantIssue, wantExec, wantExec)
			}

			events, _ := st.ListRunEvents(t.Context(), r.ID, 0, 100)
			var reasons []string
			for _, e := range events {
				if e.Type == domain.EventError {
					var p map[string]string
					_ = json.Unmarshal(e.Payload, &p)
					reasons = append(reasons, p["detail"])
				}
			}
			if succeeded && len(reasons) != 0 || !succeeded && (len(reasons) == 0 || reasons[0] != finish.Reason) {
				t.Errorf("error events = %v", reasons)
			}
		})
	}
}

// A run whose gate failed is failed, but its agent step did its job.
func TestFinishRunAfterAFailedGateKeepsTheAgentStepSucceeded(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	env := activityEnv(a)
	var run StartRunResult
	v, err := env.ExecuteActivity(a.StartRun, in)
	if err != nil {
		t.Fatal(err)
	}
	_ = v.Get(&run)
	stepID := uuid.MustParse(run.StepRunID)
	if _, err := st.TransitionStepRun(t.Context(), stepID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, StepRunID: run.StepRunID,
		Reason: "command gate failed: mise run test exited 1", AgentSucceeded: true}
	if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
		t.Fatal(err)
	}
	r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
	step, _ := st.GetStepRun(t.Context(), stepID)
	if r.Status != domain.ExecFailed || step.Status != domain.ExecSucceeded {
		t.Errorf("run %s, agent step %s; want failed and succeeded", r.Status, step.Status)
	}
}

// Interpret ends its own steps and finishes the run without a StepRunID; the
// reason still reaches the run's transcript.
func TestFinishRunWithoutAStep(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startedRun(t, a, in)
	finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, Reason: "step checks: gate failed: mise run test exited 1"}
	if _, err := activityEnv(a).ExecuteActivity(a.FinishRun, finish); err != nil {
		t.Fatal(err)
	}
	r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
	issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
	if r.Status != domain.ExecFailed || issue.Status != domain.IssueFailed {
		t.Errorf("run %s, issue %s", r.Status, issue.Status)
	}
	events, _ := st.ListRunEvents(t.Context(), r.ID, 0, 100)
	found := false
	for _, e := range events {
		if e.Type == domain.EventError && e.StepRunID == nil {
			found = true
		}
	}
	if !found {
		t.Error("no run-level error event")
	}
}

// M6 (D88): a run that enqueued ends from queued: merged when the queue
// merged, failed otherwise.
func TestFinishRunFromTheQueue(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(map[bool]string{true: "merged", false: "not merged"}[merged], func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			if _, err := st.TransitionIssue(t.Context(), uuid.MustParse(in.IssueID), domain.IssueRunning, domain.IssueQueued); err != nil {
				t.Fatal(err)
			}
			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: merged, Merged: merged, Reason: "step merge: merge queue: conflict: x"}
			if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			want := map[bool]domain.IssueStatus{true: domain.IssueMerged, false: domain.IssueFailed}[merged]
			if issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey); issue.Status != want {
				t.Errorf("issue %s, want %s", issue.Status, want)
			}
		})
	}
}

// M7 (D121): the queue's merge moved the issue to merged already, and its
// release may have finished before the run ends; the run ends without
// moving the issue back.
func TestFinishRunAfterTheQueuesMerge(t *testing.T) {
	for _, status := range []domain.IssueStatus{domain.IssueMerged, domain.IssueReleased} {
		t.Run(string(status), func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			path := []domain.IssueStatus{domain.IssueRunning, domain.IssueQueued, domain.IssueMerged, domain.IssueReleased}
			for i := 1; i < len(path) && path[i-1] != status; i++ {
				if _, err := st.TransitionIssue(t.Context(), uuid.MustParse(in.IssueID), path[i-1], path[i]); err != nil {
					t.Fatal(err)
				}
			}
			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: true, Merged: true}
			if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			if issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey); issue.Status != status {
				t.Errorf("issue %s, want %s", issue.Status, status)
			}
			if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != domain.ExecSucceeded {
				t.Errorf("run %s, want succeeded", r.Status)
			}
		})
	}
}

// D199: a person merged the issue's change request by hand while its run was
// still going; the run then ends, failed or not merged, without trying to move
// a merged issue to failed, which the state machine refuses.
func TestFinishRunOfAnIssueMergedByHand(t *testing.T) {
	for _, succeeded := range []bool{true, false} {
		t.Run(map[bool]string{true: "succeeded unmerged", false: "failed"}[succeeded], func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			for _, to := range []domain.IssueStatus{domain.IssueQueued, domain.IssueMerged} {
				from := domain.IssueRunning
				if to == domain.IssueMerged {
					from = domain.IssueQueued
				}
				if _, err := st.TransitionIssue(t.Context(), uuid.MustParse(in.IssueID), from, to); err != nil {
					t.Fatal(err)
				}
			}
			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: succeeded, Reason: "step merge: the change set gave no outcome"}
			if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			if issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey); issue.Status != domain.IssueMerged {
				t.Errorf("issue %s, want merged", issue.Status)
			}
			want := map[bool]domain.ExecStatus{true: domain.ExecSucceeded, false: domain.ExecFailed}[succeeded]
			if r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID)); r.Status != want {
				t.Errorf("run %s, want %s", r.Status, want)
			}
		})
	}
}

// D226: a run a person stopped ends canceled, its step too, and its issue goes
// back to ready, whether it was running or waiting for a person; the
// transcript says who stopped it.
func TestFinishRunOfAStoppedRun(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "awaiting_human"}[waiting], func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			stepID := uuid.MustParse(run.StepRunID)
			if _, err := st.TransitionStepRun(t.Context(), stepID, domain.ExecPending, domain.ExecRunning); err != nil {
				t.Fatal(err)
			}
			issueID := uuid.MustParse(in.IssueID)
			if waiting {
				if _, err := st.TransitionIssue(t.Context(), issueID, domain.IssueRunning, domain.IssueAwaitingHuman); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.StopIssues(t.Context(), []uuid.UUID{issueID}, "bo"); err != nil {
				t.Fatal(err)
			}

			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, StepRunID: run.StepRunID, Reason: "canceled"}
			for range 2 { // a retry finds it done
				if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
					t.Fatalf("FinishRun: %v", err)
				}
			}
			issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey)
			r, _ := st.GetRun(t.Context(), uuid.MustParse(run.RunID))
			step, _ := st.GetStepRun(t.Context(), stepID)
			if issue.Status != domain.IssueReady || r.Status != domain.ExecCanceled || step.Status != domain.ExecCanceled {
				t.Errorf("issue %s run %s step %s; want ready/canceled/canceled", issue.Status, r.Status, step.Status)
			}
			events, _ := st.ListRunEvents(t.Context(), r.ID, 0, 100)
			var stops []domain.Intervention
			for _, e := range events {
				if e.Type == domain.EventError {
					t.Errorf("a stopped run recorded an error: %s", e.Payload)
				}
				if e.Type == domain.EventIntervention {
					var p domain.Intervention
					_ = json.Unmarshal(e.Payload, &p)
					stops = append(stops, p)
				}
			}
			if len(stops) != 1 || stops[0].Action != domain.InterventionStop || stops[0].By != "bo" {
				t.Errorf("interventions = %+v, want a stop by bo", stops)
			}
		})
	}
}

// M21 (D271): a run that ended with its report on the issue and no change
// request leaves the issue done, and a retry of the finish leaves it there. A
// run that failed, or whose issue is waiting for a person, does not.
func TestFinishRunDoneWithoutAChangeRequest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		succeeded bool
		from      domain.IssueStatus
		want      domain.IssueStatus
	}{
		{"succeeded", true, domain.IssueRunning, domain.IssueDone},
		{"failed after the report", false, domain.IssueRunning, domain.IssueFailed},
		{"waiting for a person", true, domain.IssueAwaitingHuman, domain.IssueAwaitingHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, in := readyIssue(t)
			a := &Activities{Store: st, Log: quietLog()}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			if tc.from == domain.IssueAwaitingHuman {
				if _, err := st.TransitionIssue(t.Context(), uuid.MustParse(in.IssueID), domain.IssueRunning, tc.from); err != nil {
					t.Fatal(err)
				}
			}
			finish := FinishInput{IssueID: in.IssueID, RunID: run.RunID, Succeeded: tc.succeeded, Done: true, Reason: "x"}
			for range 2 { // a retried finish
				if _, err := env.ExecuteActivity(a.FinishRun, finish); err != nil {
					t.Fatalf("FinishRun: %v", err)
				}
			}
			if issue, _ := st.GetIssueByKey(t.Context(), in.IssueKey); issue.Status != tc.want {
				t.Errorf("issue %s, want %s", issue.Status, tc.want)
			}
		})
	}
}
