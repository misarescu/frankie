package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func TestRequestIssueStart(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	a := mustIssue(t, s, p.ID, domain.IssueReady)
	b := mustIssue(t, s, p.ID, domain.IssueDraft)

	got, err := s.RequestIssueStart(ctx, []uuid.UUID{a.ID, b.ID}, "ana")
	if err != nil || len(got) != 2 || got[0].StartRequestedAt == nil || got[0].StartRequestedBy != "ana" {
		t.Fatalf("RequestIssueStart = %+v, %v", got, err)
	}
	first := *got[0].StartRequestedAt
	again, err := s.RequestIssueStart(ctx, []uuid.UUID{a.ID}, "bo")
	if err != nil || !again[0].StartRequestedAt.Equal(first) || again[0].StartRequestedBy != "ana" {
		t.Fatalf("second request = %+v, %v; want the first request kept", again[0], err)
	}

	canceled := mustIssue(t, s, p.ID, domain.IssueReady)
	if _, err := s.TransitionIssue(ctx, canceled.ID, domain.IssueReady, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{a.ID, canceled.ID}, "ana"); !errors.Is(err, ErrConflict) {
		t.Fatalf("starting a canceled issue = %v, want ErrConflict", err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{uuid.New()}, "ana"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("starting an unknown issue = %v, want ErrNotFound", err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{a.ID}, ""); err == nil {
		t.Fatal("a request without a requester was accepted")
	}
}

// M5.1: the requester of an issue is its own, or its nearest requested ancestor's.
func TestStartRequester(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	mk := func(typ domain.IssueType, parent *domain.Issue) domain.Issue {
		in := NewIssue{ProjectID: p.ID, Type: typ, Title: string(typ), Status: domain.IssueReady, CreatedBy: "t"}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	epic := mk(domain.IssueEpic, nil)
	story := mk(domain.IssueStory, &epic)
	task := mk(domain.IssueTask, &story)
	other := mk(domain.IssueTask, &story)
	alone := mk(domain.IssueTask, nil)
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{other.ID}, "bo"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id      uuid.UUID
		by, via string
	}{
		{task.ID, "ana", epic.Key},  // through two parents
		{other.ID, "bo", other.Key}, // its own request comes first
		{epic.ID, "ana", epic.Key},
		{alone.ID, "", ""}, // nobody asked
	} {
		is, err := s.GetIssue(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		by, via, err := s.StartRequester(ctx, is)
		if err != nil || by != c.by || via != c.via {
			t.Errorf("%s: StartRequester = %q, %q, %v; want %q, %q", is.Key, by, via, err, c.by, c.via)
		}
	}
}

// D62: the scheduler sees requests, parents, dependencies and busy slots.
func TestSchedulingState(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	epic := mustTyped(t, s, p.ID, domain.IssueEpic, nil)
	a := mustTyped(t, s, p.ID, domain.IssueTask, &epic)
	b := mustTyped(t, s, p.ID, domain.IssueTask, &epic)
	running := mustIssue(t, s, p.ID, domain.IssueRunning)
	scheduled := mustIssue(t, s, p.ID, domain.IssueReady)
	idle := mustIssue(t, s, p.ID, domain.IssueReady) // ready, never scheduled
	// Scheduled, and its run already came and went (a refinement before approval, D66).
	done := mustIssue(t, s, p.ID, domain.IssueReady)
	if err := s.AddIssueDependency(ctx, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	mustRun(t, s, running.ID) // pending: an active run
	if err := s.MarkIssueScheduled(ctx, scheduled.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkIssueScheduled(ctx, done.ID); err != nil {
		t.Fatal(err)
	}
	doneRun := mustRun(t, s, done.ID)
	if _, err := s.TransitionRun(ctx, doneRun.ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}

	issues, deps, err := s.SchedulingState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[uuid.UUID]domain.SchedIssue{}
	for _, is := range issues {
		by[is.ID] = is
	}
	if !by[epic.ID].Requested || by[a.ID].Requested {
		t.Errorf("requested: epic %v, a %v; want only the epic itself", by[epic.ID].Requested, by[a.ID].Requested)
	}
	if by[a.ID].ParentID == nil || *by[a.ID].ParentID != epic.ID || by[a.ID].Type != domain.IssueTask || by[a.ID].Key != a.Key {
		t.Errorf("a = %+v", by[a.ID])
	}
	if by[done.ID].Busy {
		t.Error("an issue whose scheduled run already ended still holds a slot")
	}
	if !by[running.ID].Busy || !by[scheduled.ID].Busy || by[a.ID].Busy || by[idle.ID].Busy {
		t.Errorf("busy: running %v, scheduled %v, a %v, idle %v", by[running.ID].Busy, by[scheduled.ID].Busy, by[a.ID].Busy, by[idle.ID].Busy)
	}
	if len(deps) != 1 || deps[0] != (domain.Dependency{IssueID: b.ID, DependsOnID: a.ID, Mode: domain.DependencyBlocks}) {
		t.Errorf("deps = %v", deps)
	}
}

func TestRetryIssue(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	failed := mustIssue(t, s, p.ID, domain.IssueReady)
	if _, err := s.TransitionIssue(t.Context(), failed.ID, domain.IssueReady, domain.IssueFailed); err != nil {
		t.Fatal(err)
	}
	got, err := s.RetryIssue(t.Context(), failed.ID, "ana")
	if err != nil || got.Status != domain.IssueReady || got.StartRequestedAt == nil {
		t.Fatalf("RetryIssue = %+v, %v; want ready and requested", got, err)
	}
	if _, err := s.RetryIssue(t.Context(), mustIssue(t, s, p.ID, domain.IssueDraft).ID, "ana"); !errors.Is(err, domain.ErrInvalidTransition) && !errors.Is(err, ErrConflict) {
		t.Fatalf("retrying a draft = %v, want a refused transition", err)
	}
}

// D159: on a project with flags on, starting a story or task without a flag is
// refused with why, unless it is labelled no-flag; a bug and a parent that only
// groups its children are not refused, but the leaves under an epic are.
func TestRequestIssueStartNeedsFlag(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	mk := func(typ domain.IssueType, parent *domain.Issue, flag string, labels ...string) domain.Issue {
		in := NewIssue{ProjectID: p.ID, Type: typ, Title: string(typ), Status: domain.IssueReady, CreatedBy: "t", FlagName: flag, Labels: labels}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	unflagged := mk(domain.IssueTask, nil, "")

	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{unflagged.ID}, "ana"); err != nil {
		t.Fatalf("starting without a flag while the project has flags off = %v", err)
	}
	if err := s.SetProjectFlagsEnabled(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}

	later := mk(domain.IssueTask, nil, "")
	_, err := s.RequestIssueStart(ctx, []uuid.UUID{later.ID}, "ana")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), later.Key+" needs a flag") || !strings.Contains(err.Error(), "Flag: <key>") || !strings.Contains(err.Error(), "no-flag") {
		t.Fatalf("starting a task without a flag = %v, want ErrConflict saying it needs one", err)
	}
	if got, _ := s.GetIssue(ctx, later.ID); got.StartRequestedAt != nil {
		t.Error("a refused start was recorded")
	}

	// D214: a generic issue and a leaf epic need a flag like a task.
	for _, typ := range []domain.IssueType{domain.IssueGeneric, domain.IssueEpic} {
		bare := mk(typ, nil, "")
		if _, err := s.RequestIssueStart(ctx, []uuid.UUID{bare.ID}, "ana"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), bare.Key+" needs a flag") {
			t.Errorf("starting a %s without a flag = %v, want ErrConflict saying it needs one", typ, err)
		}
	}
	for name, is := range map[string]domain.Issue{
		"a flagged task":  mk(domain.IssueTask, nil, "new-ui"),
		"a no-flag task":  mk(domain.IssueTask, nil, "", "no-flag"),
		"a bug":           mk(domain.IssueBug, nil, ""),
		"a flagged story": mk(domain.IssueStory, nil, "shelf"),
		"a flagged issue": mk(domain.IssueGeneric, nil, "shelf"),
	} {
		if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); err != nil {
			t.Errorf("starting %s = %v", name, err)
		}
	}

	epic := mk(domain.IssueEpic, nil, "")
	story := mk(domain.IssueStory, &epic, "")
	flagged := mk(domain.IssueTask, &story, "new-ui")
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Errorf("starting an epic whose only leaf has a flag = %v (the epic and the story only group)", err)
	}
	bare := mk(domain.IssueTask, &story, "")
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), bare.Key) || strings.Contains(err.Error(), flagged.Key) {
		t.Errorf("starting an epic with an unflagged task under it = %v, want ErrConflict naming only %s", err, bare.Key)
	}

	// A refused start leaves the whole request undone.
	other := mk(domain.IssueTask, nil, "new-ui")
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{other.ID, later.ID}, "ana"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a batch with an unflagged task = %v", err)
	}
	if got, _ := s.GetIssue(ctx, other.ID); got.StartRequestedAt != nil {
		t.Error("the flagged half of a refused batch was started")
	}
}
