package store

import (
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// M20.1 (D262): the reconciler groups the open change requests of one run into
// one preview; a change request no run opened, a closed one and another
// repository's are not in the run map.
func TestListOpenChangeRequestRuns(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	is := mustIssue(t, s, proj.ID, domain.IssueRunning)
	run := mustRun(t, s, is.ID)
	for _, cr := range []NewChangeRequest{
		{Repo: "o/web", Number: 3, ProviderRef: "https://x/3", Branch: "agent/a", HeadSHA: "aaa"},
		{Repo: "o/web", Number: 4, ProviderRef: "https://x/4", Branch: "agent/b", HeadSHA: "bbb"},
		{Repo: "o/api", Number: 3, ProviderRef: "https://y/3", Branch: "agent/c", HeadSHA: "ccc"},
	} {
		cr.IssueID, cr.RunID = is.ID, run.ID
		if _, err := s.UpsertChangeRequest(t.Context(), cr); err != nil {
			t.Fatal(err)
		}
	}
	cr4, err := s.ListChangeRequestsForIssue(t.Context(), is.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cr4 {
		if c.Repo == "o/web" && c.Number == 4 {
			if err := s.RecordChangeRequestClosed(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := s.ListOpenChangeRequestRuns(t.Context(), "o/web")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[3] != run.ID {
		t.Errorf("runs = %v, want only #3 of run %s", got, run.ID)
	}
}

// M20.1 (D262): the driver's state is kept as soon as it is known, whatever
// the preview's status, and not for a preview that is gone.
func TestSetPreviewDriverState(t *testing.T) {
	s := newTestStore(t)
	proj := mustProject(t, s)
	p := mustPreview(t, s, previewInput(proj.ID, 5, "aaa"))
	p, err := s.SetPreviewDriverState(t.Context(), p.ID, []byte(`{"commit":"c1"}`))
	if err != nil || string(p.DriverState) != `{"commit": "c1"}` || p.Status != domain.PreviewQueued {
		t.Fatalf("SetPreviewDriverState = %+v, %v", p, err)
	}
	if _, err := s.SetPreviewDriverState(t.Context(), p.ID, []byte(`not json`)); err == nil {
		t.Error("state that is not JSON was kept")
	}
	if _, err := s.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewRemoved, PreviewUpdate{RemoveReason: domain.PreviewRemovedClosed}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPreviewDriverState(t.Context(), p.ID, []byte(`{}`)); !errors.Is(err, ErrConflict) {
		t.Errorf("a removed preview: err = %v, want ErrConflict", err)
	}
}
