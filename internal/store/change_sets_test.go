package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// setFixture is a queued issue whose run opened a change request in two
// repositories.
type setFixture struct {
	s          *Store
	project    domain.Project
	issue      domain.Issue
	run        domain.Run
	api, web   domain.ChangeRequest
	changeSet  domain.ChangeSet
	newRequest func(repo string, number int) NewChangeRequest
}

func newSetFixture(t *testing.T) *setFixture {
	t.Helper()
	s := newTestStore(t)
	p := mustProject(t, s)
	is := mustIssue(t, s, p.ID, domain.IssueQueued)
	run := mustRun(t, s, is.ID)
	f := &setFixture{s: s, project: p, issue: is, run: run}
	f.newRequest = func(repo string, number int) NewChangeRequest {
		return NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: repo, Number: number,
			ProviderRef: "https://github.com/" + repo + "/pull/1", Branch: "agent/p-1/x", HeadSHA: "aaa"}
	}
	var err error
	if f.api, err = s.UpsertChangeRequest(t.Context(), f.newRequest("misarescu/api", 7)); err != nil {
		t.Fatal(err)
	}
	if f.web, err = s.UpsertChangeRequest(t.Context(), f.newRequest("misarescu/web", 3)); err != nil {
		t.Fatal(err)
	}
	if f.changeSet, err = s.UpsertChangeSet(t.Context(), NewChangeSet{ID: uuid.New(), ProjectID: p.ID, IssueID: is.ID, RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	for _, cr := range []domain.ChangeRequest{f.api, f.web} {
		if err := s.SetChangeRequestChangeSet(t.Context(), cr.ID, f.changeSet.ID); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// M15 (D179): a change set is recorded once and starts pending; its change
// requests carry its ID.
func TestUpsertChangeSet(t *testing.T) {
	f := newSetFixture(t)
	if f.changeSet.Status != domain.ChangeSetPending || f.changeSet.IssueID != f.issue.ID || f.changeSet.RunID != f.run.ID || f.changeSet.ProjectID != f.project.ID {
		t.Fatalf("set = %+v", f.changeSet)
	}
	again, err := f.s.UpsertChangeSet(t.Context(), NewChangeSet{ID: f.changeSet.ID, ProjectID: f.project.ID, IssueID: f.issue.ID, RunID: f.run.ID})
	if err != nil || again.ID != f.changeSet.ID || again.Status != domain.ChangeSetPending {
		t.Fatalf("again = %+v, %v", again, err)
	}
	if _, err := f.s.TransitionChangeSet(t.Context(), f.changeSet.ID, domain.ChangeSetAdmitted, ""); err != nil {
		t.Fatal(err)
	}
	if kept, _ := f.s.UpsertChangeSet(t.Context(), NewChangeSet{ID: f.changeSet.ID, ProjectID: f.project.ID, IssueID: f.issue.ID, RunID: f.run.ID}); kept.Status != domain.ChangeSetAdmitted {
		t.Errorf("recording a set again reset it to %s", kept.Status)
	}
	crs, err := f.s.ListChangeRequestsForIssue(t.Context(), f.issue.ID)
	if err != nil || len(crs) != 2 {
		t.Fatalf("list = %v, %v", crs, err)
	}
	for _, cr := range crs {
		if cr.ChangeSetID == nil || *cr.ChangeSetID != f.changeSet.ID || cr.RevertOf != nil {
			t.Errorf("change request %+v", cr)
		}
	}
	if _, err := f.s.GetChangeSet(t.Context(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown set: %v", err)
	}
}

// A set moves along its statuses with a reason, and once it ended it stays as it
// ended, so a retried Activity does not undo it.
func TestTransitionChangeSet(t *testing.T) {
	f := newSetFixture(t)
	for _, status := range []domain.ChangeSetStatus{domain.ChangeSetAdmitted, domain.ChangeSetReady, domain.ChangeSetMerging} {
		set, err := f.s.TransitionChangeSet(t.Context(), f.changeSet.ID, status, "")
		if err != nil || set.Status != status {
			t.Fatalf("to %s: %+v, %v", status, set, err)
		}
	}
	set, err := f.s.TransitionChangeSet(t.Context(), f.changeSet.ID, domain.ChangeSetReverted, "web refused the merge")
	if err != nil || set.Status != domain.ChangeSetReverted || set.Reason != "web refused the merge" || !set.Status.Ended() {
		t.Fatalf("reverted: %+v, %v", set, err)
	}
	late, err := f.s.TransitionChangeSet(t.Context(), f.changeSet.ID, domain.ChangeSetMerging, "")
	if err != nil || late.Status != domain.ChangeSetReverted || late.Reason != "web refused the merge" {
		t.Errorf("an ended set went to %+v, %v", late, err)
	}
}

// M15 (D179): a revert change request is its own row, belongs to the set and
// names the change request it takes out; recording it again updates it.
func TestUpsertRevertChangeRequest(t *testing.T) {
	f := newSetFixture(t)
	in := NewRevertChangeRequest{NewChangeRequest: f.newRequest("misarescu/api", 8), ChangeSetID: f.changeSet.ID, RevertOf: f.api.ID}
	in.Branch = "agent/p-1/revert-x-1"
	first, err := f.s.UpsertRevertChangeRequest(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if first.RevertOf == nil || *first.RevertOf != f.api.ID || first.ChangeSetID == nil || *first.ChangeSetID != f.changeSet.ID || first.Status != "open" || first.Branch != in.Branch {
		t.Fatalf("revert = %+v", first)
	}
	in.HeadSHA = "bbb"
	second, err := f.s.UpsertRevertChangeRequest(t.Context(), in)
	if err != nil || second.ID != first.ID || second.HeadSHA != "bbb" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if _, err := f.s.UpsertRevertChangeRequest(t.Context(), NewRevertChangeRequest{ChangeSetID: f.changeSet.ID}); err == nil {
		t.Error("an incomplete revert change request was accepted")
	}
}

// D228: a revert a person asks for belongs to no change set.
func TestUpsertRevertChangeRequestOfAPerson(t *testing.T) {
	f := newSetFixture(t)
	in := NewRevertChangeRequest{NewChangeRequest: f.newRequest("misarescu/api", 9), RevertOf: f.api.ID}
	in.Branch = "agent/p-1/revert-x-2"
	cr, err := f.s.UpsertRevertChangeRequest(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if cr.ChangeSetID != nil || cr.RevertOf == nil || *cr.RevertOf != f.api.ID {
		t.Fatalf("revert = %+v", cr)
	}
}

// A merged change request that a revert took back out is marked reverted, once;
// one that never merged cannot be.
func TestRecordChangeRequestReverted(t *testing.T) {
	f := newSetFixture(t)
	if err := f.s.RecordChangeRequestReverted(t.Context(), f.api.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("reverting an open change request: %v, want a conflict", err)
	}
	if _, err := f.s.RecordChangeRequestMerged(t.Context(), f.api.ID, "m1"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.s.RecordChangeRequestReverted(t.Context(), f.api.ID); err != nil {
			t.Fatalf("RecordChangeRequestReverted: %v", err)
		}
	}
	got, err := f.s.GetChangeRequest(t.Context(), f.api.ID)
	if err != nil || got.Status != string(domain.ChangeRequestReverted) || got.MergeSHA != "m1" {
		t.Fatalf("change request = %+v, %v", got, err)
	}
}

// M15 (D179): a revert change request merging is no merge of the issue: the
// issue is merged by its own change requests, and a reverted one no longer
// counts as its repository's merge.
func TestRevertChangeRequestsDoNotMergeTheIssue(t *testing.T) {
	f := newSetFixture(t)
	revert, err := f.s.UpsertRevertChangeRequest(t.Context(), NewRevertChangeRequest{
		NewChangeRequest: func() NewChangeRequest {
			n := f.newRequest("misarescu/api", 8)
			n.Branch = "agent/p-1/revert-x-1"
			return n
		}(),
		ChangeSetID: f.changeSet.ID, RevertOf: f.api.ID})
	if err != nil {
		t.Fatal(err)
	}
	// The api merged, the web did not; the api is reverted and the revert merges.
	if _, err := f.s.RecordChangeRequestMerged(t.Context(), f.api.ID, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordChangeRequestReverted(t.Context(), f.api.ID); err != nil {
		t.Fatal(err)
	}
	issue, err := f.s.RecordChangeRequestMerged(t.Context(), revert.ID, "m2")
	if err != nil || issue.Status != domain.IssueQueued {
		t.Fatalf("after the revert merged: %s, %v; want the issue still queued", issue.Status, err)
	}
	// The set merges on the next pass: both repositories need a merged change request of their own.
	api2, err := f.s.UpsertChangeRequest(t.Context(), f.newRequest("misarescu/api", 9))
	if err != nil {
		t.Fatal(err)
	}
	if issue, _ := f.s.RecordChangeRequestMerged(t.Context(), api2.ID, "m3"); issue.Status != domain.IssueQueued {
		t.Fatalf("with the web still open the issue is %s", issue.Status)
	}
	if issue, err := f.s.RecordChangeRequestMerged(t.Context(), f.web.ID, "m4"); err != nil || issue.Status != domain.IssueMerged {
		t.Fatalf("with every repository merged the issue is %s, %v", issue.Status, err)
	}
}
