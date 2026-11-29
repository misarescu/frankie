package store

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// atFull puts a flag at full since a time, which no store method does yet.
func atFull(t *testing.T, s *Store, id uuid.UUID, since time.Time) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), `UPDATE flags SET state = 'full', at_full_since = $2 WHERE id = $1`, id, since); err != nil {
		t.Fatal(err)
	}
}

// D154, D163: a flag is due its cleanup issue once it has been at full for the
// project's days, and only while it has none.
func TestListFlagsDueCleanup(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	mk := func(key domain.FlagKey) domain.Flag {
		f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: key, IssueID: is.ID})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	old, edge, young := mk("old"), mk("edge"), mk("young")
	mk("never-rolled")
	atFull(t, s, old.ID, now.AddDate(0, 0, -30))
	atFull(t, s, edge.ID, now.AddDate(0, 0, -14))
	atFull(t, s, young.ID, now.AddDate(0, 0, -13))

	keys := func(fs []domain.Flag) []string {
		out := []string{}
		for _, f := range fs {
			out = append(out, string(f.Key))
		}
		return out
	}
	due, err := s.ListFlagsDueCleanup(ctx, p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(due); len(got) != 2 || got[0] != "old" || got[1] != "edge" {
		t.Fatalf("due at the default 14 days = %v, want [old edge] (exactly 14 days counts, a flag not at full does not)", got)
	}

	if _, err := s.SetFlagCleanupDays(ctx, p.ID, 0, "test"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.ListFlagsDueCleanup(ctx, p.ID, now); len(keys(due)) != 3 {
		t.Errorf("due with 0 days = %v, want the three flags at full", keys(due))
	}
	if _, err := s.SetFlagCleanupDays(ctx, p.ID, 20, "test"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.ListFlagsDueCleanup(ctx, p.ID, now); len(keys(due)) != 1 || keys(due)[0] != "old" {
		t.Errorf("due with 20 days = %v, want [old]", keys(due))
	}
	other := mustProject(t, s)
	if due, _ = s.ListFlagsDueCleanup(ctx, other.ID, now); len(due) != 0 {
		t.Errorf("another project's due flags = %v", keys(due))
	}

	// A recorded reference ends the wait, before the issue exists in the factory.
	if _, err := s.SetFlagCleanupRef(ctx, old.ID, "https://github.com/acme/app/issues/7"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.ListFlagsDueCleanup(ctx, p.ID, now); len(due) != 0 {
		t.Errorf("due after recording the reference = %v", keys(due))
	}
}

// D163: the reference is recorded once; intake's issue is linked once.
func TestSetFlagCleanupRefAndIssue(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID})
	if err != nil {
		t.Fatal(err)
	}

	if waiting, _ := s.ListFlagsAwaitingCleanupIssue(ctx, p.ID); len(waiting) != 0 {
		t.Fatalf("awaiting before any reference = %v", waiting)
	}
	if _, err := s.SetFlagCleanupRef(ctx, f.ID, "  "); err == nil {
		t.Error("an empty reference was accepted")
	}
	got, err := s.SetFlagCleanupRef(ctx, f.ID, "ref-1")
	if err != nil || got.CleanupIssueRef != "ref-1" || got.CleanupIssueID != nil {
		t.Fatalf("SetFlagCleanupRef = %+v, %v", got, err)
	}
	if got, err = s.SetFlagCleanupRef(ctx, f.ID, "ref-2"); err != nil || got.CleanupIssueRef != "ref-1" {
		t.Fatalf("recording another reference = %+v, %v; the first stays", got, err)
	}
	if _, err := s.SetFlagCleanupRef(ctx, domain.NewID(), "x"); err == nil {
		t.Error("recording on an unknown flag succeeded")
	}
	if waiting, _ := s.ListFlagsAwaitingCleanupIssue(ctx, p.ID); len(waiting) != 1 || waiting[0].ID != f.ID {
		t.Fatalf("awaiting after the reference = %v", waiting)
	}

	cleanup := mustIssue(t, s, p.ID, domain.IssueDraft)
	if got, err = s.SetFlagCleanupIssue(ctx, f.ID, cleanup.ID); err != nil || got.CleanupIssueID == nil || *got.CleanupIssueID != cleanup.ID {
		t.Fatalf("SetFlagCleanupIssue = %+v, %v", got, err)
	}
	other := mustIssue(t, s, p.ID, domain.IssueDraft)
	if got, _ = s.SetFlagCleanupIssue(ctx, f.ID, other.ID); got.CleanupIssueID == nil || *got.CleanupIssueID != cleanup.ID {
		t.Errorf("linking a second issue changed the first: %+v", got)
	}
	if waiting, _ := s.ListFlagsAwaitingCleanupIssue(ctx, p.ID); len(waiting) != 0 {
		t.Errorf("awaiting after the link = %v", waiting)
	}

	// The flags list shows the cleanup issue's key.
	rows, err := s.ListProjectFlags(ctx, p.ID)
	if err != nil || len(rows) != 1 || rows[0].CleanupIssueKey != cleanup.Key {
		t.Fatalf("ListProjectFlags = %+v, %v; want cleanup key %q", rows, err, cleanup.Key)
	}
}
