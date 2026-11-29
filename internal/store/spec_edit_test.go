package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// D153 (1): a draft's edit lands with the provider's updated_at, so the next
// sync, which reads the same body back, changes nothing and does not undo it.
func TestEditDraftSourceSurvivesSync(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	in := src("1", domain.IssueTask, "")
	in.UpdatedAt = t0
	is := mustSync(t, s, p, in).Issues[in.Ref]
	if got, _ := s.GetIssue(ctx, is.ID); got.SourceUpdatedAt == nil || !got.SourceUpdatedAt.Equal(t0) {
		t.Fatalf("source_updated_at after sync = %v, want %v", got.SourceUpdatedAt, t0)
	}

	t1 := t0.Add(time.Minute)
	body := "Search `web/src/Search.tsx` by title."
	got, err := s.EditDraftSource(ctx, is.ID, body, t1, "ana")
	if err != nil || got.Spec != body || got.SourceUpdatedAt == nil || !got.SourceUpdatedAt.Equal(t1) ||
		len(got.FileHints) != 1 || got.FileHints[0] != "web/src/Search.tsx" {
		t.Fatalf("EditDraftSource = %+v, %v", got, err)
	}

	// The provider now reports the edited body at t1: nothing to change.
	in.Spec, in.UpdatedAt, in.FileHints = body, t1, []string{"web/src/Search.tsx"}
	mustSync(t, s, p, in)
	if got, _ := s.GetIssue(ctx, is.ID); got.Spec != body {
		t.Errorf("spec after sync = %q, want the edit kept", got.Spec)
	}

	// A provider-side change that is not the body only moves the precondition.
	t2 := t1.Add(time.Hour)
	in.UpdatedAt = t2
	mustSync(t, s, p, in)
	if got, _ := s.GetIssue(ctx, is.ID); got.Spec != body || got.SourceUpdatedAt == nil || !got.SourceUpdatedAt.Equal(t2) {
		t.Errorf("after a comment-only change: spec %q, source_updated_at %v", got.Spec, got.SourceUpdatedAt)
	}

	edits, err := s.ListSpecEdits(ctx, is.ID)
	if err != nil || len(edits) != 1 || edits[0].Kind != domain.SpecEditSource || edits[0].EditedBy != "ana" {
		t.Fatalf("edits = %+v, %v", edits, err)
	}

	// Only a draft follows its source.
	ready := mustIssue(t, s, p.ID, domain.IssueReady)
	if _, err := s.EditDraftSource(ctx, ready.ID, body, t1, "ana"); !errors.Is(err, ErrConflict) {
		t.Errorf("EditDraftSource of a ready issue = %v, want ErrConflict", err)
	}
	for name, c := range map[string]struct{ spec, by string }{"empty spec": {" ", "ana"}, "no editor": {body, " "},
		"too long": {strings.Repeat("x", MaxSpecBytes+1), "ana"}} {
		if _, err := s.EditDraftSource(ctx, is.ID, c.spec, t1, c.by); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// D153 (2) and (3): while the refiner runs the spec is locked; once its
// proposal waits, a person can edit it, and the proposal says so.
func TestEditSpecProposal(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := refiningIssue(t, s)

	if _, err := s.EditSpecProposal(ctx, is.ID, "mine", "ana"); !errors.Is(err, ErrConflict) {
		t.Fatalf("editing while the refiner runs = %v, want ErrConflict", err)
	}
	if _, _, err := s.EditSpecCopy(ctx, is.ID, "mine", "ana"); !errors.Is(err, ErrConflict) {
		t.Fatalf("editing the copy of a refining issue = %v, want ErrConflict", err)
	}
	if err := s.RecordRefinement(ctx, is.ID, r.ID, refined); err != nil {
		t.Fatal(err)
	}

	got, err := s.EditSpecProposal(ctx, is.ID, "Add a search box that filters by title.", "ana")
	p := got.SpecProposal
	if err != nil || p == nil || p.Spec != "Add a search box that filters by title." || p.EditedBy != "ana" ||
		p.Summary != refined.Summary || len(p.AcceptanceCriteria) != 1 {
		t.Fatalf("EditSpecProposal = %+v, %v", p, err)
	}
	if edits, _ := s.ListSpecEdits(ctx, is.ID); len(edits) != 1 || edits[0].Kind != domain.SpecEditProposal {
		t.Errorf("edits = %+v", edits)
	}

	got, err = s.ApproveSpec(ctx, is.ID, "bo")
	if err != nil || got.Spec != "Add a search box that filters by title." || got.Status != domain.IssueReady {
		t.Fatalf("approving the edited proposal = %+v, %v", got, err)
	}
}

// D153 (4): a ready issue's copy changes; a native draft's too; a draft that
// follows its source, and an issue with an active run, do not.
func TestEditSpecCopy(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()

	ready := mustIssue(t, s, p.ID, domain.IssueReady)
	got, editID, err := s.EditSpecCopy(ctx, ready.ID, "New text `internal/a/b.go`", "ana")
	if err != nil || got.Spec != "New text `internal/a/b.go`" || got.Status != domain.IssueReady || len(got.FileHints) != 1 {
		t.Fatalf("EditSpecCopy = %+v, %v", got, err)
	}
	if err := s.NoteSpecEdit(ctx, editID, "provider comment failed"); err != nil {
		t.Fatal(err)
	}
	edits, _ := s.ListSpecEdits(ctx, ready.ID)
	if len(edits) != 1 || edits[0].Kind != domain.SpecEditCopy || edits[0].Note != "provider comment failed" {
		t.Errorf("edits = %+v", edits)
	}

	native := mustIssue(t, s, p.ID, domain.IssueDraft)
	if _, _, err := s.EditSpecCopy(ctx, native.ID, "native text", "ana"); err != nil {
		t.Errorf("editing a native draft: %v", err)
	}

	sourced := mustSync(t, s, p, src("7", domain.IssueTask, "")).Issues[ghIssues+"7"]
	if _, _, err := s.EditSpecCopy(ctx, sourced.ID, "x", "ana"); !errors.Is(err, ErrConflict) {
		t.Errorf("editing the copy of a draft that follows its source = %v, want ErrConflict", err)
	}

	// A build run in progress blocks the edit, whatever the issue's status says.
	busy := mustIssue(t, s, p.ID, domain.IssueReady)
	run := mustRun(t, s, busy.ID)
	if _, _, err := s.EditSpecCopy(ctx, busy.ID, "x", "ana"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "active") {
		t.Errorf("editing with a pending run = %v, want ErrConflict saying a run is active", err)
	}
	if _, err := s.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionRun(ctx, run.ID, domain.ExecRunning, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EditSpecCopy(ctx, busy.ID, "after the run", "ana"); err != nil {
		t.Errorf("editing after the run ended: %v", err)
	}
}

// D159: an edit of a draft's source text moves its flag with the text; an edit
// of Frankie's copy keeps the flag unless the new text names one.
func TestEditSpecFollowsFlagLine(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	in := src("1", domain.IssueTask, "")
	in.UpdatedAt = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	draft := mustSync(t, s, p, in).Issues[in.Ref]
	got, err := s.EditDraftSource(ctx, draft.ID, "Flag: new-ui\nbody", in.UpdatedAt.Add(time.Minute), "ana")
	if err != nil || got.FlagName != "new-ui" {
		t.Fatalf("EditDraftSource = %q, %v; want flag new-ui", got.FlagName, err)
	}
	if got, err = s.EditDraftSource(ctx, draft.ID, "body without a flag", in.UpdatedAt.Add(2*time.Minute), "ana"); err != nil || got.FlagName != "" {
		t.Fatalf("EditDraftSource without the line = %q, %v; want none", got.FlagName, err)
	}

	ready, err := s.CreateIssue(ctx, NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t", FlagName: "kept"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err = s.EditSpecCopy(ctx, ready.ID, "reworded, no flag line", "ana"); err != nil || got.FlagName != "kept" {
		t.Errorf("EditSpecCopy without the line = %q, %v; want the flag kept", got.FlagName, err)
	}
	if got, _, err = s.EditSpecCopy(ctx, ready.ID, "Flag: renamed\nreworded", "ana"); err != nil || got.FlagName != "renamed" {
		t.Errorf("EditSpecCopy with the line = %q, %v; want renamed", got.FlagName, err)
	}
}
