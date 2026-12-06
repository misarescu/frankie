package store

import (
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D177: an issue written for an agent's request is found again by the request,
// counted against the step, and the issue page can say where it came from.
func TestAgentIssueIsRecordedWithItsRequest(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	run, from, step := runningAgentStep(t, s)

	if _, ok, err := s.AgentIssue(ctx, step.ID, "r1"); err != nil || ok {
		t.Fatalf("AgentIssue before = %v, %v", ok, err)
	}
	if n, err := s.CountAgentIssues(ctx, step.ID); err != nil || n != 0 {
		t.Fatalf("count before = %d, %v", n, err)
	}
	origin := &AgentOrigin{StepRunID: step.ID, RunID: run.ID, RequestID: "r1"}
	w := WrittenIssue{NewIssue: NewIssue{ProjectID: from.ProjectID, Type: domain.IssueTask, Title: "Retry flake",
		SourceRef: ghIssues + "40", Labels: []string{"factory", domain.AgentProposedLabel}, CreatedBy: "coder"}, Origin: origin}
	written, created, err := s.RecordWrittenIssue(ctx, w)
	if err != nil || !created || written.Status != domain.IssueDraft {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v", written, created, err)
	}

	got, ok, err := s.AgentIssue(ctx, step.ID, "r1")
	if err != nil || !ok || got.ID != written.ID {
		t.Fatalf("AgentIssue = %+v, %v, %v; want the written issue", got, ok, err)
	}
	if _, ok, _ := s.AgentIssue(ctx, step.ID, "r2"); ok {
		t.Error("another request found the issue")
	}
	if n, err := s.CountAgentIssues(ctx, step.ID); err != nil || n != 1 {
		t.Errorf("count = %d, %v; want 1", n, err)
	}
	o, ok, err := s.GetAgentIssueOrigin(ctx, written.ID)
	if err != nil || !ok || o.RunID != run.ID || o.StepRunID != step.ID || o.StepID != "implement" || o.SourceIssueKey != from.Key {
		t.Errorf("origin = %+v, %v, %v", o, ok, err)
	}
	if _, ok, err := s.GetAgentIssueOrigin(ctx, from.ID); err != nil || ok {
		t.Errorf("origin of an issue no agent opened = %v, %v", ok, err)
	}
}

// A sync that read the issue before the write still gives the request its issue,
// and recording the request again changes nothing.
func TestAgentIssueAfterSyncAndAgain(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	run, from, step := runningAgentStep(t, s)
	p, err := s.GetProject(ctx, from.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	synced := mustSync(t, s, p, src("41", domain.IssueTask, ""))
	existing := synced.Issues[ghIssues+"41"]

	w := WrittenIssue{NewIssue: NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "issue 41", SourceRef: ghIssues + "41", CreatedBy: "coder"},
		Origin: &AgentOrigin{StepRunID: step.ID, RunID: run.ID, RequestID: "r1"}}
	for i := 0; i < 2; i++ {
		if got, _, err := s.RecordWrittenIssue(ctx, w); err != nil || got.ID != existing.ID {
			t.Fatalf("record %d = %+v, %v; want the synced issue", i, got, err)
		}
	}
	if n, err := s.CountAgentIssues(ctx, step.ID); err != nil || n != 1 {
		t.Errorf("count = %d, %v; want 1", n, err)
	}
	if got, ok, err := s.AgentIssue(ctx, step.ID, "r1"); err != nil || !ok || got.ID != existing.ID {
		t.Errorf("AgentIssue = %+v, %v, %v", got, ok, err)
	}
}

// D268: an open agent-proposed issue is found by its folded title in its
// project; a plain issue of that title, a canceled proposal and another
// project's proposal are not.
func TestOpenAgentProposal(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, from, _ := runningAgentStep(t, s)
	mk := func(title string, labels []string) domain.Issue {
		t.Helper()
		is, _, err := s.RecordWrittenIssue(ctx, WrittenIssue{NewIssue: NewIssue{ProjectID: from.ProjectID, Type: domain.IssueTask, Title: title,
			SourceRef: ghIssues + title, Labels: labels, CreatedBy: "coder"}})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	mk("Plain title", []string{"factory"})
	if _, ok, err := s.OpenAgentProposal(ctx, from.ProjectID, "plain title"); err != nil || ok {
		t.Errorf("a human's issue matched: %v, %v", ok, err)
	}
	p := mk("Show  the Count.", []string{"factory", domain.AgentProposedLabel})
	got, ok, err := s.OpenAgentProposal(ctx, from.ProjectID, "show the count!")
	if err != nil || !ok || got.ID != p.ID {
		t.Fatalf("OpenAgentProposal = %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := s.OpenAgentProposal(ctx, uuid.New(), "show the count"); ok {
		t.Error("another project matched")
	}
	if _, err := s.CancelIssue(ctx, p.ID, "test", "no"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.OpenAgentProposal(ctx, from.ProjectID, "show the count"); ok {
		t.Error("a canceled proposal matched")
	}
}
