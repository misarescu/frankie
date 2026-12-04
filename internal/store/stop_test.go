package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D226: stopping a running issue marks its run for cancellation and the issue
// stopped; the scheduler leaves it until someone starts it again, which lifts
// the stop on it and everything under it.
func TestStopIssues(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	story := mustTyped(t, s, p.ID, domain.IssueStory, nil)
	busy := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), domain.IssueReady, domain.IssueRunning)
	run := mustRun(t, s, busy.ID)
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{busy.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	waiting := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), toAwaiting...)

	got, err := s.StopIssues(ctx, []uuid.UUID{busy.ID, waiting.ID}, "bo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Run == nil || got[0].Run.ID != run.ID || got[1].Run != nil {
		t.Fatalf("stopped = %+v", got)
	}
	if r := got[0].Run; r.StopRequestedBy != "bo" || r.StopRequestedAt == nil || r.Status != domain.ExecPending {
		t.Errorf("run = %+v, want a stop requested by bo and still pending", r)
	}
	// The running issue stays running until its run finishes; the one without
	// a run is ready at once.
	if is := got[0].Issue; is.Status != domain.IssueRunning || is.StoppedBy != "bo" || is.StartRequestedAt != nil {
		t.Errorf("busy = %s stopped by %q, start requested %v", is.Status, is.StoppedBy, is.StartRequestedAt)
	}
	if is := got[1].Issue; is.Status != domain.IssueReady || is.StoppedAt == nil {
		t.Errorf("waiting = %s stopped at %v", is.Status, is.StoppedAt)
	}

	issues, _, err := s.SchedulingState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if want := is.ID == busy.ID || is.ID == waiting.ID; is.Stopped != want {
			t.Errorf("%s stopped = %v, want %v", is.Key, is.Stopped, want)
		}
	}

	// Starting the story again lifts the stop under it.
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{story.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{busy.ID, waiting.ID} {
		if is, _ := s.GetIssue(ctx, id); is.StoppedAt != nil || is.StoppedBy != "" {
			t.Errorf("%s is still stopped after a start", is.Key)
		}
	}
}

// D226: only a running issue is stopped, and a refusal stops none.
func TestStopIssuesRefusals(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	busy := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, nil), domain.IssueReady, domain.IssueRunning)
	mustRun(t, s, busy.ID)
	ready := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, nil), domain.IssueReady)

	if _, err := s.StopIssues(ctx, []uuid.UUID{busy.ID, ready.ID}, "bo"); !errors.Is(err, domain.ErrCannotStop) {
		t.Fatalf("stop of a ready issue = %v, want ErrCannotStop", err)
	}
	if is, _ := s.GetIssue(ctx, busy.ID); is.StoppedAt != nil {
		t.Error("the running issue was stopped although the stop was refused")
	}
	if _, err := s.StopIssues(ctx, []uuid.UUID{busy.ID}, ""); err == nil {
		t.Error("a stop without a person was accepted")
	}
}
