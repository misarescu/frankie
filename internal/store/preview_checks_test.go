package store

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func newPreviewCheck(t *testing.T, s *Store, number int, head string) domain.PreviewCheck {
	t.Helper()
	c, err := s.UpsertPreviewCheck(t.Context(), NewPreviewCheck{Repo: "o/r", Number: number, ChangeRequestURL: "https://github.com/o/r/pull/7",
		Title: "Add shelves", Branch: "feature/shelves", BaseBranch: "main", HeadSHA: head, TemporalWorkflowID: "preview-check-o-r-7-" + head})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// M12 (D158): one check per head of a change request; recording a head again
// gives the check recorded, and an incomplete check is refused.
func TestUpsertPreviewCheckIsIdempotentPerHead(t *testing.T) {
	s := newTestStore(t)
	first := newPreviewCheck(t, s, 7, "aaa")
	if first.Status != domain.PreviewCheckRunning || first.Number != 7 || first.Title != "Add shelves" {
		t.Errorf("check = %+v", first)
	}
	if again := newPreviewCheck(t, s, 7, "aaa"); again.ID != first.ID {
		t.Errorf("same head: %s, want %s", again.ID, first.ID)
	}
	if newer := newPreviewCheck(t, s, 7, "bbb"); newer.ID == first.ID {
		t.Error("a new head shares the old check")
	}
	if _, err := s.UpsertPreviewCheck(t.Context(), NewPreviewCheck{Repo: "o/r", Number: 7}); err == nil {
		t.Error("an incomplete check was recorded")
	}
	got, err := s.GetPreviewCheck(t.Context(), first.ID)
	if err != nil || got.HeadSHA != "aaa" {
		t.Errorf("get = %+v, %v", got, err)
	}
	if _, err := s.GetPreviewCheck(t.Context(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown check: %v", err)
	}
}

// A check's outcome is the first one recorded: a retried Activity repeats it,
// a later one does not overwrite it, and an unknown status is refused.
func TestSetPreviewCheckStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	c := newPreviewCheck(t, s, 7, "aaa")
	newer := newPreviewCheck(t, s, 7, "bbb")
	if active, err := s.ListActivePreviewChecksForChangeRequest(ctx, "o/r", 7); err != nil || len(active) != 2 || active[0].ID != c.ID {
		t.Fatalf("active = %+v, %v", active, err)
	}
	waiting, err := s.SetPreviewCheckStatus(ctx, c.ID, domain.PreviewCheckWaiting, "waiting for a person", "")
	if err != nil || waiting.Status != domain.PreviewCheckWaiting || waiting.FinishedAt != nil {
		t.Fatalf("waiting = %+v, %v", waiting, err)
	}
	done, err := s.SetPreviewCheckStatus(ctx, c.ID, domain.PreviewCheckPassed, "12 tests passed", "https://preview/pr-7")
	if err != nil || done.Status != domain.PreviewCheckPassed || done.Summary != "12 tests passed" || done.PreviewURL != "https://preview/pr-7" || done.FinishedAt == nil {
		t.Fatalf("passed = %+v, %v", done, err)
	}
	if again, err := s.SetPreviewCheckStatus(ctx, c.ID, domain.PreviewCheckPassed, "", ""); err != nil || again.Summary != "12 tests passed" {
		t.Errorf("repeat = %+v, %v; want what was recorded", again, err)
	}
	if late, err := s.SetPreviewCheckStatus(ctx, c.ID, domain.PreviewCheckCanceled, "superseded", ""); err != nil || late.Status != domain.PreviewCheckPassed {
		t.Errorf("late = %+v, %v; want the first outcome", late, err)
	}
	if _, err := s.SetPreviewCheckStatus(ctx, c.ID, "bogus", "", ""); err == nil {
		t.Error("an unknown status was accepted")
	}
	if active, err := s.ListActivePreviewChecksForChangeRequest(ctx, "o/r", 7); err != nil || len(active) != 1 || active[0].ID != newer.ID {
		t.Errorf("active after the first ended = %+v, %v", active, err)
	}
	all, err := s.ListPreviewChecksForRepo(ctx, "o/r", 10)
	if err != nil || len(all) != 2 || all[0].ID != newer.ID {
		t.Errorf("checks of the repo = %+v, %v; want newest first", all, err)
	}
	if other, err := s.ListPreviewChecksForRepo(ctx, "o/other", 10); err != nil || len(other) != 0 {
		t.Errorf("checks of another repo = %+v, %v", other, err)
	}
}

// A check's run is created once however many Activities ask, and it is
// neither an issue's nor a release's: a run has exactly one subject.
func TestPreviewCheckRunCreatedOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	c := newPreviewCheck(t, s, 7, "aaa")
	in := NewRun{PreviewCheckID: c.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "preview-check", TemporalWorkflowID: c.TemporalWorkflowID}
	ids := make([]uuid.UUID, 16)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			run, err := s.PreviewCheckRun(ctx, in)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = run.ID
		})
	}
	wg.Wait()
	for _, id := range ids[1:] {
		if id != ids[0] {
			t.Fatalf("runs = %v; want one", ids)
		}
	}
	run, err := s.GetRun(ctx, ids[0])
	if err != nil || run.PreviewCheckID != c.ID || run.IssueID != uuid.Nil || run.ReleaseID != uuid.Nil {
		t.Fatalf("run = %+v, %v", run, err)
	}

	// The run list names the change request, with no issue or release.
	recent, err := s.ListRecentRuns(ctx, 10)
	if err != nil || len(recent) != 1 || recent[0].PreviewCheckID == nil || recent[0].PreviewCheckRepo != "o/r" || recent[0].PreviewCheckNumber != 7 ||
		recent[0].PreviewCheckTitle != "Add shelves" || recent[0].IssueKey != "" || recent[0].ReleaseID != nil {
		t.Fatalf("recent runs = %+v, %v", recent, err)
	}
	one, err := s.GetRunSummary(ctx, run.ID)
	if err != nil || one.PreviewCheckNumber != 7 || one.PreviewCheckURL != c.ChangeRequestURL {
		t.Errorf("run summary = %+v, %v", one, err)
	}

	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	rel := mustRelease(t, s, is.ProjectID, "r1")
	for name, bad := range map[string]NewRun{
		"an issue too":   {IssueID: is.ID, PreviewCheckID: c.ID},
		"a release too":  {ReleaseID: rel.ID, PreviewCheckID: c.ID},
		"no check named": {},
	} {
		bad.WorkflowSnapshot, bad.WorkflowVersion, bad.TemporalWorkflowID = json.RawMessage(`{}`), "1", "wf"
		if _, err := s.CreateRun(ctx, bad); err == nil {
			t.Errorf("a run of %s was created", name)
		}
		if _, err := s.PreviewCheckRun(ctx, bad); err == nil && bad.PreviewCheckID != uuid.Nil {
			t.Errorf("a preview check run with %s was created", name)
		}
	}
	if _, err := s.PreviewCheckRun(ctx, NewRun{PreviewCheckID: uuid.New(), WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "preview-check",
		TemporalWorkflowID: "wf"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown check: %v; want ErrNotFound", err)
	}
}

// The approvals inbox names a preview check's gate after its change request,
// and the API can find the workflow to signal.
func TestPreviewCheckApproval(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	c := newPreviewCheck(t, s, 7, "aaa")
	run, err := s.PreviewCheckRun(ctx, NewRun{PreviewCheckID: c.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "preview-check",
		TemporalWorkflowID: c.TemporalWorkflowID, TemporalRunID: "exec-1"})
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "approve", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenApproval(ctx, NewApproval{StepRunID: step.ID, Reason: "check it?", CommitSHA: "aaa", ChangeRequestURL: c.ChangeRequestURL,
		ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.ListPendingApprovals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	p := pending[0]
	if p.IssueKey != "preview-7" || p.IssueTitle != "o/r#7 Add shelves" || p.TemporalWorkflowID != c.TemporalWorkflowID || p.TemporalRunID != "exec-1" || p.ChangeRequestURL != c.ChangeRequestURL {
		t.Errorf("pending = %+v", p)
	}
	if one, err := s.GetPendingApproval(ctx, step.ID); err != nil || one.IssueKey != "preview-7" {
		t.Errorf("get pending = %+v, %v", one, err)
	}
}

// The poller leaves a change request an issue's run opened to that run's own
// preview gate, whatever state it is in.
func TestChangeRequestRecorded(t *testing.T) {
	s := newTestStore(t)
	if ok, err := s.ChangeRequestRecorded(t.Context(), "misarescu/toy", 7); err != nil || ok {
		t.Fatalf("before: %v, %v", ok, err)
	}
	is := mustIssue(t, s, mustProject(t, s).ID, "running")
	r := mustRun(t, s, is.ID)
	if _, err := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is.ID, RunID: r.ID, Repo: "misarescu/toy", Number: 7,
		ProviderRef: "https://github.com/misarescu/toy/pull/7", Branch: "agent/p-1/x", HeadSHA: "aaa"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ChangeRequestRecorded(t.Context(), "misarescu/toy", 7); err != nil || !ok {
		t.Errorf("after: %v, %v", ok, err)
	}
	if ok, err := s.ChangeRequestRecorded(t.Context(), "misarescu/toy", 8); err != nil || ok {
		t.Errorf("another number: %v, %v", ok, err)
	}
}
