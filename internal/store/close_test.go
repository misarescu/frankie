package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// walk moves an issue along the lifecycle, from draft.
func walk(t *testing.T, s *Store, is domain.Issue, path ...domain.IssueStatus) domain.Issue {
	t.Helper()
	from := domain.IssueDraft
	for _, to := range path {
		var err error
		if is, err = s.TransitionIssue(t.Context(), is.ID, from, to); err != nil {
			t.Fatalf("%s %s -> %s: %v", is.Key, from, to, err)
		}
		from = to
	}
	return is
}

var (
	toMerged   = []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged}
	toAwaiting = []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman}
)

// D70: a person completes a parent once everything under it is finished, and
// cancels an unfinished issue with a reason; both record who and when.
func TestCompleteAndCancel(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	epic := mustTyped(t, s, p.ID, domain.IssueEpic, nil)
	story := mustTyped(t, s, p.ID, domain.IssueStory, &epic)
	task := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), toMerged...)
	bug := walk(t, s, mustTyped(t, s, p.ID, domain.IssueBug, &epic), toAwaiting...)

	if _, err := s.CompleteIssue(ctx, epic.ID, "ana"); !errors.Is(err, domain.ErrCannotClose) || !strings.Contains(err.Error(), story.Key) {
		t.Fatalf("completing the epic with open sub-issues = %v, want ErrCannotClose naming %s", err, story.Key)
	}
	if _, err := s.CompleteIssue(ctx, task.ID, "ana"); !errors.Is(err, domain.ErrCannotClose) {
		t.Fatalf("completing a leaf = %v, want ErrCannotClose", err)
	}
	got, err := s.CompleteIssue(ctx, story.ID, "ana")
	if err != nil || got.Status != domain.IssueMerged || got.ClosedBy != "ana" || got.ClosedAt == nil || got.CloseReason != "" {
		t.Fatalf("CompleteIssue(story) = %+v, %v", got, err)
	}

	// The bug's change request was closed without merging (like gc-1): cancel it.
	canceled, err := s.CancelIssue(ctx, bug.ID, "ana", "  its change request was closed  ")
	if err != nil || len(canceled) != 1 || canceled[0].Status != domain.IssueCanceled || canceled[0].CloseReason != "its change request was closed" {
		t.Fatalf("CancelIssue(bug) = %+v, %v", canceled, err)
	}
	if got, err := s.CompleteIssue(ctx, epic.ID, "bo"); err != nil || got.Status != domain.IssueMerged || got.ClosedBy != "bo" {
		t.Fatalf("CompleteIssue(epic) once all is finished = %+v, %v", got, err)
	}
	if _, err := s.CompleteIssue(ctx, epic.ID, "bo"); !errors.Is(err, domain.ErrCannotClose) {
		t.Fatalf("completing twice = %v, want ErrCannotClose", err)
	}
	if _, err := s.CancelIssue(ctx, epic.ID, "bo", "x"); !errors.Is(err, domain.ErrCannotClose) {
		t.Fatalf("canceling a merged issue = %v, want ErrCannotClose", err)
	}

	// Each close is in the event stream.
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'state_change' AND payload->>'entity' = 'issue'
		AND payload->>'id' = $1 AND payload->>'to' = 'merged'`, epic.ID.String()).Scan(&n); err != nil || n != 1 {
		t.Errorf("state change events for completing the epic = %d, %v; want 1", n, err)
	}
}

// D70: canceling a parent cancels everything unfinished under it; finished
// issues keep their status.
func TestCancelSubtree(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	epic := mustTyped(t, s, p.ID, domain.IssueEpic, nil)
	story := mustTyped(t, s, p.ID, domain.IssueStory, &epic)
	ready := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), domain.IssueReady)
	merged := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), toMerged...)
	failed := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &epic), domain.IssueReady, domain.IssueFailed)
	other := mustTyped(t, s, p.ID, domain.IssueTask, nil)

	got, err := s.CancelIssue(ctx, epic.ID, "ana", "out of scope")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, is := range got {
		keys = append(keys, is.Key)
		if is.Status != domain.IssueCanceled || is.ClosedBy != "ana" || is.CloseReason != "out of scope" {
			t.Errorf("%s = %+v", is.Key, is)
		}
	}
	if want := []string{epic.Key, story.Key, failed.Key, ready.Key}; !slices.Equal(keys, want) {
		t.Errorf("canceled %v, want %v (root first, then by depth)", keys, want)
	}
	for _, c := range []struct {
		is   domain.Issue
		want domain.IssueStatus
	}{{merged, domain.IssueMerged}, {other, domain.IssueDraft}} {
		if is, _ := s.GetIssue(ctx, c.is.ID); is.Status != c.want || is.ClosedAt != nil {
			t.Errorf("%s = %s (closed %v), want untouched %s", is.Key, is.Status, is.ClosedAt, c.want)
		}
	}
}

// D70: nothing is canceled while a run under it is in progress, or without a reason.
func TestCancelRefusals(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	story := mustTyped(t, s, p.ID, domain.IssueStory, nil)
	busy := walk(t, s, mustTyped(t, s, p.ID, domain.IssueTask, &story), domain.IssueReady, domain.IssueRunning)
	run := mustRun(t, s, busy.ID)

	_, err := s.CancelIssue(ctx, story.ID, "ana", "stop")
	if !errors.Is(err, domain.ErrCannotClose) || !strings.Contains(err.Error(), busy.Key) || !strings.Contains(err.Error(), run.ID.String()) {
		t.Fatalf("cancel with a run in progress = %v, want ErrCannotClose naming %s and its run", err, busy.Key)
	}
	for _, id := range []domain.Issue{story, busy} {
		if is, _ := s.GetIssue(ctx, id.ID); is.Status == domain.IssueCanceled {
			t.Errorf("%s was canceled although the cancel was refused", is.Key)
		}
	}
	if _, err := s.CancelIssue(ctx, story.ID, "ana", " "); !errors.Is(err, domain.ErrCannotClose) {
		t.Errorf("cancel without a reason = %v, want ErrCannotClose", err)
	}
	if _, err := s.CancelIssue(ctx, story.ID, "", "x"); err == nil {
		t.Error("a cancel without a closer was accepted")
	}
}

// D71: what a person closed is closed at the source once; issues without a
// source, and leaves merged by their change request, are not listed.
func TestIssuesToCloseAtSource(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	mk := func(typ domain.IssueType, ref string, parent *domain.Issue) domain.Issue {
		t.Helper()
		in := NewIssue{ProjectID: p.ID, Type: typ, Title: "t", CreatedBy: "t", SourceRef: ref}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	story := mk(domain.IssueStory, "https://github.com/o/r/issues/1", nil)
	walk(t, s, mk(domain.IssueTask, "https://github.com/o/r/issues/2", &story), toMerged...) // merged by its change request
	native := mk(domain.IssueTask, "", nil)
	dropped := mk(domain.IssueBug, "https://github.com/o/r/issues/3", nil)
	if _, err := s.CompleteIssue(ctx, story.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.Issue{native, dropped} {
		if _, err := s.CancelIssue(ctx, id.ID, "ana", "no"); err != nil {
			t.Fatal(err)
		}
	}
	keys := func() []string {
		t.Helper()
		got, err := s.ListIssuesToCloseAtSource(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, is := range got {
			out = append(out, is.Key)
		}
		return out
	}
	if got := keys(); !slices.Equal(got, []string{story.Key, dropped.Key}) {
		t.Fatalf("to close = %v, want %s then %s", got, story.Key, dropped.Key)
	}
	if err := s.MarkSourceClosed(ctx, story.ID); err != nil {
		t.Fatal(err)
	}
	if got := keys(); !slices.Equal(got, []string{dropped.Key}) {
		t.Errorf("after marking %s: %v", story.Key, got)
	}
	if is, _ := s.GetIssue(ctx, story.ID); is.SourceClosedAt == nil {
		t.Error("SourceClosedAt not set")
	}
}

// D176: a draft whose provider issue closed is canceled on its own, with who
// and why, and is not left for the write-back; any other status is left alone.
func TestCancelDraftClosedAtSource(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	mk := func(ref string) domain.Issue {
		t.Helper()
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	reported := mk("https://github.com/o/r/issues/1")
	closed := mk("https://github.com/o/r/issues/2")
	running := walk(t, s, mk("https://github.com/o/r/issues/3"), domain.IssueReady, domain.IssueRunning)
	mk("") // no source ref: never listed

	got, err := s.ListDraftsOutsideSource(ctx, p.ID, []string{reported.SourceRef})
	if err != nil || len(got) != 1 || got[0].ID != closed.ID {
		t.Fatalf("drafts outside the source = %v, %v; want only %s", got, err, closed.Key)
	}

	if ok, err := s.CancelDraftClosedAtSource(ctx, closed.ID, "frankie-intake", "closed on github"); err != nil || !ok {
		t.Fatalf("cancel = %v, %v", ok, err)
	}
	is, _ := s.GetIssue(ctx, closed.ID)
	if is.Status != domain.IssueCanceled || is.ClosedBy != "frankie-intake" || is.CloseReason != "closed on github" || is.ClosedAt == nil || is.SourceClosedAt == nil {
		t.Errorf("canceled issue = %+v", is)
	}
	if due, _ := s.ListIssuesToCloseAtSource(ctx, 10); len(due) != 0 {
		t.Errorf("the write-back still has %d to close", len(due))
	}
	// Idempotent: a second cancel changes nothing.
	if ok, err := s.CancelDraftClosedAtSource(ctx, closed.ID, "frankie-intake", "again"); err != nil || ok {
		t.Errorf("second cancel = %v, %v", ok, err)
	}
	// Only drafts.
	if ok, err := s.CancelDraftClosedAtSource(ctx, running.ID, "frankie-intake", "closed on github"); err != nil || ok {
		t.Errorf("cancel of a running issue = %v, %v", ok, err)
	}
	if is, _ := s.GetIssue(ctx, running.ID); is.Status != domain.IssueRunning {
		t.Errorf("running issue is %s", is.Status)
	}
	if got, _ := s.ListDraftsOutsideSource(ctx, p.ID, nil); len(got) != 1 || got[0].ID != reported.ID {
		t.Errorf("drafts left = %v", got)
	}
}

// D195: an issue that merged or was released in a repository other than the
// project's primary has a change request without "Closes #n", so it is listed
// to close at the source; one that ran in the primary is not, and a listed one
// leaves the list once marked.
func TestIssuesToCloseAtSourceMergedInMemberRepository(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	n := 0
	mk := func(spec string, to ...domain.IssueStatus) domain.Issue {
		t.Helper()
		n++
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "t", Spec: spec, CreatedBy: "t",
			SourceRef: "https://github.com/acme/app/issues/" + string(rune('0'+n))})
		if err != nil {
			t.Fatal(err)
		}
		return walk(t, s, is, to...)
	}
	member := mk("Repo: acme/mobile", toMerged...)
	released := mk("Repo: acme/mobile", append(slices.Clone(toMerged), domain.IssueReleased)...)
	running := mk("Repo: acme/mobile", domain.IssueReady, domain.IssueRunning)
	primaryNamed := mk("Repo: acme/app", toMerged...)
	unnamed := mk("no repository", toMerged...)

	keys := func() []string {
		t.Helper()
		got, err := s.ListIssuesToCloseAtSource(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, is := range got {
			out = append(out, is.Key)
		}
		return out
	}
	if got := keys(); !slices.Equal(got, []string{member.Key, released.Key}) {
		t.Fatalf("to close = %v, want %s and %s (not %s, %s, %s)", got, member.Key, released.Key, running.Key, primaryNamed.Key, unnamed.Key)
	}
	if err := s.MarkSourceClosed(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	if got := keys(); !slices.Equal(got, []string{released.Key}) {
		t.Errorf("after marking %s: %v", member.Key, got)
	}
}

// D203: a story Frankie split across repositories is completed by `frankie`
// once its sub-issues are finished, with no person asking.
func TestCompleteSplitStories(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.web, "ana"); err != nil {
		t.Fatal(err)
	}
	mk := func(typ domain.IssueType, parent *domain.Issue, spec string) domain.Issue {
		t.Helper()
		in := NewIssue{ProjectID: f.project.ID, Type: typ, Title: string(typ), Spec: spec, CreatedBy: "t"}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	complete := func() []domain.Issue {
		t.Helper()
		got, err := s.CompleteSplitStories(ctx, f.project.ID, "frankie")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	split := mk(domain.IssueStory, nil, "")
	walk(t, s, mk(domain.IssueTask, &split, "Repo: acme/app"), toMerged...)
	b := mk(domain.IssueTask, &split, "Repo: acme/web")
	// Not split-shaped: one repository twice; and a story with a plan waiting.
	plain := mk(domain.IssueStory, nil, "")
	walk(t, s, mk(domain.IssueTask, &plain, "Repo: acme/app"), toMerged...)
	walk(t, s, mk(domain.IssueTask, &plain, "Repo: acme/app"), toMerged...)
	planned := mk(domain.IssueStory, nil, "")
	walk(t, s, mk(domain.IssueTask, &planned, "Repo: acme/app"), toMerged...)
	walk(t, s, mk(domain.IssueTask, &planned, "Repo: acme/web"), toMerged...)
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET plan_proposal = '{"state":"approving","items":[]}' WHERE id = $1`, planned.ID); err != nil {
		t.Fatal(err)
	}

	if got := complete(); len(got) != 0 {
		t.Fatalf("completed %v while %s is unfinished", got, b.Key)
	}
	walk(t, s, b, toMerged...)
	got := complete()
	if len(got) != 1 || got[0].ID != split.ID || got[0].Status != domain.IssueMerged || got[0].ClosedBy != "frankie" || got[0].ClosedAt == nil {
		t.Fatalf("completed = %+v, want only %s merged by frankie", got, split.Key)
	}
	if got := complete(); len(got) != 0 {
		t.Errorf("second pass completed %v, want nothing (idempotent)", got)
	}
	// The provider issue closes through the outbox of D71.
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET source_ref = 'https://github.com/acme/app/issues/90' WHERE id = $1`, split.ID); err != nil {
		t.Fatal(err)
	}
	due, err := s.ListIssuesToCloseAtSource(ctx, 10)
	if err != nil || len(due) != 1 || due[0].ID != split.ID {
		t.Errorf("to close at the source = %v, %v; want %s", due, err, split.Key)
	}
}

// D203, D214: the type label does not decide which parent is completed: a
// generic issue and an epic split across repositories are completed like a story.
func TestCompleteSplitParentsOfAnyType(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.web, "ana"); err != nil {
		t.Fatal(err)
	}
	var parents []domain.Issue
	for _, typ := range []domain.IssueType{domain.IssueGeneric, domain.IssueEpic, domain.IssueTask} {
		parent, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: typ, Title: string(typ), CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		for _, repo := range []string{"acme/app", "acme/web"} {
			kid, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueGeneric, Title: "part", Spec: "Repo: " + repo, CreatedBy: "t", ParentID: &parent.ID})
			if err != nil {
				t.Fatal(err)
			}
			walk(t, s, kid, toMerged...)
		}
		parents = append(parents, parent)
	}
	got, err := s.CompleteSplitStories(ctx, f.project.ID, "frankie")
	if err != nil || len(got) != len(parents) {
		t.Fatalf("completed %d parents, %v; want %d", len(got), err, len(parents))
	}
	for _, g := range got {
		if g.Status != domain.IssueMerged || g.ClosedBy != "frankie" {
			t.Errorf("%s = %s by %q", g.Key, g.Status, g.ClosedBy)
		}
	}
}

// D233: in a project that takes its issues from a tracker connection every
// merged or released issue is still to close, since no change request closes
// it; one that never started is not yet to start, one that runs is.
func TestIssuesToWriteBackInTrackerProject(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	lin := mustTracker(t, s, "linear", "linear")
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL"}, "ana"); err != nil {
		t.Fatal(err)
	}
	mk := func(ref string, number int) domain.Issue {
		t.Helper()
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: p.ID, Type: domain.IssueGeneric, Title: "t", CreatedBy: "t", SourceRef: ref, Number: number})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	merged := walk(t, s, mk("linear:a", 1), toMerged...)
	running := walk(t, s, mk("linear:b", 2), domain.IssueReady, domain.IssueRunning)
	ready := mk("linear:c", 3)
	keys := func(list func() ([]domain.Issue, error)) []string {
		t.Helper()
		got, err := list()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, is := range got {
			out = append(out, is.Key)
		}
		return out
	}
	toClose := func() []string {
		return keys(func() ([]domain.Issue, error) { return s.ListIssuesToCloseAtSource(ctx, 10) })
	}
	toStart := func() []string {
		return keys(func() ([]domain.Issue, error) { return s.ListIssuesToStartAtSource(ctx, 10) })
	}
	if got := toClose(); !slices.Equal(got, []string{merged.Key}) {
		t.Errorf("to close = %v, want %s", got, merged.Key)
	}
	if got := toStart(); !slices.Equal(got, []string{running.Key}) {
		t.Errorf("to start = %v, want %s (not %s, which waits)", got, running.Key, ready.Key)
	}
	if err := s.MarkSourceStarted(ctx, running.ID); err != nil {
		t.Fatal(err)
	}
	if got := toStart(); len(got) != 0 {
		t.Errorf("after marking: to start = %v, want none", got)
	}
	if is, _ := s.GetIssue(ctx, running.ID); is.SourceClosedAt != nil {
		t.Error("starting must not close")
	}
	if err := s.MarkSourceClosed(ctx, merged.ID); err != nil {
		t.Fatal(err)
	}
	if got := toClose(); len(got) != 0 {
		t.Errorf("after closing: to close = %v, want none", got)
	}
}

// D233: in a git host project a merged issue in the primary repository is
// closed by its change request (D71), so it is not to close, but its start is
// still to mark.
func TestMergedIssueInGitHostProjectIsNotToClose(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is, err := s.CreateIssue(ctx, NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: "https://github.com/o/r/issues/1"})
	if err != nil {
		t.Fatal(err)
	}
	walk(t, s, is, domain.IssueReady, domain.IssueRunning)
	if got, err := s.ListIssuesToStartAtSource(ctx, 10); err != nil || len(got) != 1 {
		t.Fatalf("to start = %v, %v; want the running issue", got, err)
	}
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueRunning, domain.IssueAwaitingHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueAwaitingHuman, domain.IssueMerged); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListIssuesToCloseAtSource(ctx, 10); err != nil || len(got) != 0 {
		t.Errorf("to close = %v, %v; want none", got, err)
	}
	if got, err := s.ListIssuesToStartAtSource(ctx, 10); err != nil || len(got) != 0 {
		t.Errorf("to start after merge = %v, %v; want none", got, err)
	}
}

// M21 (D274): an issue that ran the delegate workflow went running -> ready with
// the sub-issues its lead wrote; it completes by itself when they merge, and not
// while its plan is still being written.
func TestCompleteDelegatedParent(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	parent, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "too large", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	walk(t, s, parent, domain.IssueReady, domain.IssueRunning, domain.IssueReady) // the delegating run ended
	for range 2 {
		kid, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, ParentID: &parent.ID, Type: domain.IssueTask, Title: "part", CreatedBy: "agent:planner"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE issues SET planned = true WHERE id = $1`, kid.ID); err != nil {
			t.Fatal(err)
		}
		walk(t, s, kid, toMerged...)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET plan_proposal = '{"state":"approving"}' WHERE id = $1`, parent.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.CompleteSplitStories(ctx, f.project.ID, "frankie"); err != nil || len(got) != 0 {
		t.Fatalf("completed %v, %v while the plan is being written", got, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET plan_proposal = NULL WHERE id = $1`, parent.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.CompleteSplitStories(ctx, f.project.ID, "frankie")
	if err != nil || len(got) != 1 || got[0].ID != parent.ID || got[0].Status != domain.IssueMerged {
		t.Fatalf("completed = %+v, %v; want the delegated parent merged", got, err)
	}
}

// M21 (D274): the scheduler sees a plan that waits, so the delegated issue is not
// started again.
func TestSchedulingStateSeesAWaitingPlan(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	is, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "too large", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	waiting := func() bool {
		t.Helper()
		issues, _, err := s.SchedulingState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range issues {
			if x.ID == is.ID {
				return x.PlanWaiting
			}
		}
		t.Fatal("issue not listed")
		return false
	}
	if waiting() {
		t.Fatal("an issue without a plan waits for one")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET plan_proposal = '{"state":"proposed"}' WHERE id = $1`, is.ID); err != nil {
		t.Fatal(err)
	}
	if !waiting() {
		t.Error("a plan waits and the scheduler does not see it")
	}
}

// M21 (D273): a parent whose sub-issues a planner wrote completes by itself
// once they are all finished, and a hierarchy built by hand stays manual.
func TestCompletePlanWrittenParents(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	mk := func(parent *domain.Issue, planned bool) domain.Issue {
		t.Helper()
		in := NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "part", CreatedBy: "t"}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if planned {
			if _, err := s.pool.Exec(ctx, `UPDATE issues SET planned = true WHERE id = $1`, is.ID); err != nil {
				t.Fatal(err)
			}
		}
		return is
	}
	complete := func() []domain.Issue {
		t.Helper()
		got, err := s.CompleteSplitStories(ctx, f.project.ID, "frankie")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	done := mk(nil, false)
	walk(t, s, mk(&done, true), toMerged...)
	walk(t, s, mk(&done, true), toMerged...)
	running := mk(nil, false)
	walk(t, s, mk(&running, true), toMerged...)
	walk(t, s, mk(&running, true), toAwaiting...)
	byHand := mk(nil, false)
	walk(t, s, mk(&byHand, false), toMerged...)
	walk(t, s, mk(&byHand, true), toMerged...)
	allCanceled := mk(nil, false)
	for range 2 {
		kid := mk(&allCanceled, true)
		if _, err := s.CancelIssue(ctx, kid.ID, "t", "no"); err != nil {
			t.Fatal(err)
		}
	}

	got := complete()
	if len(got) != 1 || got[0].ID != done.ID || got[0].Status != domain.IssueMerged || got[0].ClosedBy != "frankie" {
		t.Fatalf("completed = %+v, want only %s merged by frankie (not %s with a running child, %s built by hand, %s with everything canceled)",
			got, done.Key, running.Key, byHand.Key, allCanceled.Key)
	}
	if again := complete(); len(again) != 0 {
		t.Errorf("second pass completed %v, want nothing", again)
	}
}

// D280: canceling an issue whose triage pick waits for a person ends that
// wait. The pick leaves the inbox, keeps what triage picked and why, and can
// no longer be confirmed. A triage that already ended is left as it was.
func TestCancelEndsAWaitingTriage(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	if _, err := s.RecordTriagePick(ctx, is.ID, r.ID, domain.TriagePick{Workflow: "refactor", Reason: "restructures"}, true); err != nil {
		t.Fatal(err)
	}
	decided, dr := triagingIssue(t, s)
	if _, err := s.RecordTriagePick(ctx, decided.ID, dr.ID, domain.TriagePick{Workflow: "feature", Reason: "builds"}, false); err != nil {
		t.Fatal(err)
	}

	for _, id := range []domain.Issue{is, decided} {
		if _, err := s.CancelIssue(ctx, id.ID, "ana", "a throwaway"); err != nil {
			t.Fatalf("CancelIssue(%s) = %v", id.Key, err)
		}
	}

	waiting, err := s.ListAwaitingTriage(ctx)
	if err != nil || len(waiting) != 0 {
		t.Fatalf("awaiting after cancel = %+v, %v; want none", waiting, err)
	}
	got, _ := s.GetIssue(ctx, is.ID)
	if got.Triage == nil || got.Triage.State != domain.TriageCanceled || got.Triage.Picked != "refactor" || got.Triage.Reason != "restructures" || got.Triage.Workflow != "" {
		t.Fatalf("triage of the canceled issue = %+v", got.Triage)
	}
	if _, err := s.DecideTriage(ctx, is.ID, "refactor", "ana", time.Now()); !errors.Is(err, ErrTriageDecided) {
		t.Errorf("confirming the pick of a canceled issue = %v, want ErrTriageDecided", err)
	}
	if got, _ := s.GetIssue(ctx, decided.ID); got.Triage == nil || got.Triage.State != domain.TriagePicked || got.Triage.Workflow != "feature" {
		t.Errorf("an ended triage changed on cancel: %+v", got.Triage)
	}
}
