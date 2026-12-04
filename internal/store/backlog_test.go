package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D227: Mark ready approves each draft's spec as written and makes it ready;
// a draft among issues that are not refuses them all.
func TestMarkDraftsReady(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	a := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	b := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	ready := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, nil), domain.IssueReady)

	if _, err := s.MarkDraftsReady(ctx, []uuid.UUID{a.ID, ready.ID}, "ana"); !errors.Is(err, domain.ErrNotADraft) {
		t.Fatalf("with a ready issue = %v, want ErrNotADraft", err)
	}
	if is, _ := s.GetIssue(ctx, a.ID); is.Status != domain.IssueDraft {
		t.Fatalf("%s is %s after a refused mark ready", is.Key, is.Status)
	}
	got, err := s.MarkDraftsReady(ctx, []uuid.UUID{a.ID, b.ID}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range got {
		if is.Status != domain.IssueReady || is.SpecApprovedBy != "ana" {
			t.Errorf("%s is %s approved by %q", is.Key, is.Status, is.SpecApprovedBy)
		}
	}
}

// D227: Archive cancels drafts with the archive reason; only drafts.
func TestArchiveDrafts(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	a := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	ready := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, nil), domain.IssueReady)

	if _, err := s.ArchiveDrafts(ctx, []uuid.UUID{a.ID, ready.ID}, "ana"); !errors.Is(err, domain.ErrNotADraft) {
		t.Fatalf("with a ready issue = %v, want ErrNotADraft", err)
	}
	got, err := s.ArchiveDrafts(ctx, []uuid.UUID{a.ID}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != domain.IssueCanceled || got[0].CloseReason != domain.ArchiveReason || got[0].ClosedBy != "ana" {
		t.Fatalf("archived = %+v", got)
	}
}

// D227: merging duplicates keeps the oldest draft and cancels the others,
// each with a reason naming the one kept.
func TestMergeDuplicates(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	first := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	second := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	third := mustTyped(t, s, p.ID, domain.IssueTask, nil)

	kept, dups, err := s.MergeDuplicates(ctx, []uuid.UUID{third.ID, first.ID, second.ID}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ID != first.ID || len(dups) != 2 {
		t.Fatalf("kept %s, %d duplicates", kept.Key, len(dups))
	}
	if is, _ := s.GetIssue(ctx, first.ID); is.Status != domain.IssueDraft {
		t.Errorf("the kept draft is %s", is.Status)
	}
	for _, id := range []uuid.UUID{second.ID, third.ID} {
		is, _ := s.GetIssue(ctx, id)
		if is.Status != domain.IssueCanceled || is.CloseReason != domain.DuplicateReason(kept) {
			t.Errorf("%s is %s with reason %q", is.Key, is.Status, is.CloseReason)
		}
	}
	if _, _, err := s.MergeDuplicates(ctx, []uuid.UUID{first.ID}, "ana"); !errors.Is(err, domain.ErrNotADraft) {
		t.Errorf("one draft = %v, want ErrNotADraft", err)
	}
}
