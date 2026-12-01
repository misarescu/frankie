package store

import (
	"errors"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

var planBreakdown = domain.IssueBreakdown{Summary: "two parts", Items: []domain.PlanItem{
	{ID: "s1", Type: domain.IssueStory, Title: "Search", Body: "A search box."},
	{ID: "t1", Type: domain.IssueTask, Title: "Index", Body: "Index titles.", Parent: "s1"},
	{ID: "t2", Type: domain.IssueTask, Title: "Box", Body: "The box.", Parent: "s1", BlockedBy: []string{"t1"}},
}}

// planningEpic is an epic whose planner is running.
func planningEpic(t *testing.T, s *Store) (domain.Issue, domain.Run) {
	t.Helper()
	epic, err := s.CreateIssue(t.Context(), NewIssue{ProjectID: mustProject(t, s).ID, Type: domain.IssueEpic, Title: "Search", Status: domain.IssueDraft, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	r := mustRun(t, s, epic.ID)
	if _, err := s.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	return epic, r
}

func planOf(t *testing.T, s *Store, epic domain.Issue) *domain.PlanProposal {
	t.Helper()
	got, err := s.GetIssue(t.Context(), epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got.PlanProposal
}

// D178: the planner's breakdown waits on the epic, which keeps its status; a
// retried Activity records it again.
func TestRecordPlan(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epic, r := planningEpic(t, s)

	for range 2 {
		if err := s.RecordPlan(ctx, epic.ID, r.ID, planBreakdown); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetIssue(ctx, epic.ID)
	p := got.PlanProposal
	if got.Status != domain.IssueDraft || p == nil || p.State != domain.PlanProposed || len(p.Items) != 3 || p.Summary != "two parts" || p.RunID != r.ID.String() {
		t.Fatalf("epic = %s, plan %+v", got.Status, p)
	}
	if run, _ := s.GetRun(ctx, r.ID); run.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", run.Status)
	}

	// Another planning run cannot replace a proposal a person has yet to decide on.
	r2 := mustRun(t, s, epic.ID)
	if err := s.RecordPlan(ctx, epic.ID, r2.ID, planBreakdown); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second proposal = %v, want ErrConflict", err)
	}

	// A proposal that was sent back is replaced by the next run's.
	if _, err := s.RejectPlan(ctx, epic.ID, "split the search box"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionRun(ctx, r2.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordPlan(ctx, epic.ID, r2.ID, domain.IssueBreakdown{Items: planBreakdown.Items[:1]}); err != nil {
		t.Fatal(err)
	}
	if p := planOf(t, s, epic); p.State != domain.PlanProposed || len(p.Items) != 1 || p.Feedback != "" || p.RunID != r2.ID.String() {
		t.Errorf("replaced plan = %+v", p)
	}
}

func TestFailPlan(t *testing.T) {
	s := newTestStore(t)
	epic, r := planningEpic(t, s)
	if err := s.FailPlan(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	if run, _ := s.GetRun(t.Context(), r.ID); run.Status != domain.ExecFailed {
		t.Errorf("run = %s, want failed", run.Status)
	}
	if p := planOf(t, s, epic); p != nil {
		t.Errorf("a failed plan left %+v", p)
	}
}

// D178: a person edits the items before deciding; invalid edits and edits with
// no proposal are refused.
func TestEditPlan(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epic, r := planningEpic(t, s)
	if _, err := s.EditPlan(ctx, epic.ID, planBreakdown.Items, "ana"); !errors.Is(err, ErrConflict) {
		t.Fatalf("edit with no proposal = %v, want ErrConflict", err)
	}
	if err := s.RecordPlan(ctx, epic.ID, r.ID, planBreakdown); err != nil {
		t.Fatal(err)
	}

	edited := []domain.PlanItem{planBreakdown.Items[0], {ID: "t1", Type: domain.IssueTask, Title: "Index titles", Body: "Changed.", Parent: "s1"}}
	got, err := s.EditPlan(ctx, epic.ID, edited, "ana")
	if err != nil || got.EditedBy != "ana" || len(got.Items) != 2 || got.Items[1].Title != "Index titles" {
		t.Fatalf("EditPlan = %+v, %v", got, err)
	}
	if p := planOf(t, s, epic); p.EditedBy != "ana" || len(p.Items) != 2 || p.Summary != "two parts" {
		t.Errorf("stored = %+v", p)
	}
	if _, err := s.EditPlan(ctx, epic.ID, []domain.PlanItem{{ID: "t1", Type: domain.IssueTask, Title: "", Body: ""}}, "ana"); err == nil {
		t.Error("an item with no title was saved")
	}
	if _, err := s.EditPlan(ctx, epic.ID, edited, " "); err == nil {
		t.Error("an edit with no editor was saved")
	}
}

// D178: sending a proposal back keeps its items and the reason; a proposal
// that is not waiting cannot be sent back.
func TestRejectPlan(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epic, r := planningEpic(t, s)
	if _, err := s.RejectPlan(ctx, epic.ID, "no"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reject with no proposal = %v, want ErrConflict", err)
	}
	if err := s.RecordPlan(ctx, epic.ID, r.ID, planBreakdown); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RejectPlan(ctx, epic.ID, "  "); err == nil {
		t.Error("a rejection with no feedback was saved")
	}
	got, err := s.RejectPlan(ctx, epic.ID, "too coarse")
	if err != nil || got.State != domain.PlanRejected || got.Feedback != "too coarse" || len(got.Items) != 3 {
		t.Fatalf("RejectPlan = %+v, %v", got, err)
	}
	if list, _ := s.ListPlanProposals(ctx); len(list) != 0 {
		t.Errorf("a rejected plan is listed for the inbox: %d", len(list))
	}
	if _, err := s.RejectPlan(ctx, epic.ID, "again"); !errors.Is(err, ErrConflict) {
		t.Errorf("rejecting twice = %v, want ErrConflict", err)
	}
}

// D178: an approval claims the proposal, so two approvers do not both write it;
// a stopped approval waits again and a retry continues it.
func TestPlanApprovalClaims(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epic, r := planningEpic(t, s)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if _, _, err := s.ClaimPlanApproval(ctx, epic.ID, "ana", now); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim with no proposal = %v, want ErrConflict", err)
	}
	if err := s.RecordPlan(ctx, epic.ID, r.ID, planBreakdown); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListPlanProposals(ctx); len(list) != 1 || list[0].ID != epic.ID {
		t.Fatalf("inbox plans = %+v", list)
	}

	got, p, err := s.ClaimPlanApproval(ctx, epic.ID, "ana", now)
	if err != nil || got.ID != epic.ID || p.State != domain.PlanApproving || p.ApprovedBy != "ana" {
		t.Fatalf("claim = %+v, %+v, %v", got, p, err)
	}
	if _, err := s.EditPlan(ctx, epic.ID, planBreakdown.Items, "bo"); !errors.Is(err, ErrConflict) {
		t.Errorf("editing while it is written = %v, want ErrConflict", err)
	}
	if _, _, err := s.ClaimPlanApproval(ctx, epic.ID, "bo", now.Add(time.Minute)); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second claim inside the lease = %v, want ErrConflict", err)
	}
	// A claim older than the lease (the approver's request died) is taken over.
	if _, p, err := s.ClaimPlanApproval(ctx, epic.ID, "bo", now.Add(domain.ApprovalLease+time.Second)); err != nil || p.ApprovedBy != "bo" {
		t.Fatalf("takeover = %+v, %v", p, err)
	}

	if err := s.StopPlanApproval(ctx, epic.ID, "the host is down"); err != nil {
		t.Fatal(err)
	}
	if p := planOf(t, s, epic); p.State != domain.PlanProposed || p.WriteError != "the host is down" || p.ApprovedBy != "" {
		t.Errorf("stopped = %+v", p)
	}
	if _, p, err := s.ClaimPlanApproval(ctx, epic.ID, "ana", now.Add(time.Hour)); err != nil || p.WriteError != "" {
		t.Fatalf("retry claim = %+v, %v", p, err)
	}
	if err := s.FinishPlanApproval(ctx, epic.ID); err != nil {
		t.Fatal(err)
	}
	if p := planOf(t, s, epic); p != nil {
		t.Errorf("a finished approval left %+v", p)
	}
	if err := s.FinishPlanApproval(ctx, epic.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("finishing twice = %v, want ErrConflict", err)
	}
}

// D178: an issue written for an item is recorded on the plan in the same
// transaction, once; written items cannot change or be sent back.
func TestPlanTagsWrittenIssues(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epic, r := planningEpic(t, s)
	if err := s.RecordPlan(ctx, epic.ID, r.ID, planBreakdown); err != nil {
		t.Fatal(err)
	}
	write := func(ref string) WrittenIssue {
		return WrittenIssue{NewIssue: NewIssue{ProjectID: epic.ProjectID, ParentID: &epic.ID, Type: domain.IssueStory, Title: "Search", SourceRef: ref, CreatedBy: "ana"},
			Plan: &PlanTag{EpicID: epic.ID, ItemID: "s1"}}
	}
	if _, _, err := s.RecordWrittenIssue(ctx, write("https://github.com/o/r/issues/9")); !errors.Is(err, ErrConflict) {
		t.Fatalf("recording before the approval = %v, want ErrConflict", err)
	}
	if _, _, err := s.ClaimPlanApproval(ctx, epic.ID, "ana", time.Now()); err != nil {
		t.Fatal(err)
	}
	is, created, err := s.RecordWrittenIssue(ctx, write("https://github.com/o/r/issues/9"))
	if err != nil || !created {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v", is, created, err)
	}
	// The same ref again (a retry, or a sync first) returns the issue and does not tag twice.
	if again, created, err := s.RecordWrittenIssue(ctx, write("https://github.com/o/r/issues/9")); err != nil || created || again.ID != is.ID {
		t.Fatalf("again = %+v, %v, %v", again, created, err)
	}
	p := planOf(t, s, epic)
	if len(p.Written) != 1 || p.Written[0].ID != "s1" || p.Written[0].IssueID != is.ID || p.Written[0].Key != is.Key {
		t.Fatalf("written = %+v", p.Written)
	}

	if err := s.StopPlanApproval(ctx, epic.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RejectPlan(ctx, epic.ID, "no"); !errors.Is(err, ErrPlanWritten) {
		t.Errorf("rejecting a partly written plan = %v, want ErrPlanWritten", err)
	}
	// Unwritten items can change and go; the written one cannot.
	items := []domain.PlanItem{planBreakdown.Items[0], {ID: "t9", Type: domain.IssueTask, Title: "New", Body: "b", Parent: "s1"}}
	if got, err := s.EditPlan(ctx, epic.ID, items, "ana"); err != nil || len(got.Items) != 2 || len(got.Written) != 1 {
		t.Fatalf("editing the unwritten = %+v, %v", got, err)
	}
	for name, bad := range map[string][]domain.PlanItem{
		"removing the written item": {{ID: "s2", Type: domain.IssueStory, Title: "Other", Body: "b"}},
		"retitling the written one": {{ID: "s1", Type: domain.IssueStory, Title: "Other", Body: "A search box."}},
	} {
		if _, err := s.EditPlan(ctx, epic.ID, bad, "ana"); !errors.Is(err, ErrPlanWritten) {
			t.Errorf("%s = %v, want ErrPlanWritten", name, err)
		}
	}
}
