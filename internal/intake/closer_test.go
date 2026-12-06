package intake

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeWriter is a source whose issues are open unless listed; it records calls.
type fakeWriter struct {
	trackertest.Base
	closed map[string]bool
	gone   map[string]bool
	fail   map[string]bool // UpdateStatus fails for these refs
	calls  []string
	// kind is what Kind reports, github when empty.
	kind tracker.Kind
}

func (f *fakeWriter) Kind() tracker.Kind {
	if f.kind == "" {
		return tracker.KindGitHub
	}
	return f.kind
}

func (f *fakeWriter) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	f.calls = append(f.calls, "get "+ref)
	if f.gone[ref] {
		return domain.ExternalIssue{}, fmt.Errorf("%w: %s", domain.ErrExternalIssueGone, ref)
	}
	return domain.ExternalIssue{Ref: ref, Open: !f.closed[ref]}, nil
}

func (f *fakeWriter) UpdateStatus(_ context.Context, ref string, s domain.IssueStatus) error {
	f.calls = append(f.calls, fmt.Sprintf("status %s %s", ref, s))
	if f.fail[ref] {
		return errors.New("403 resource not accessible")
	}
	f.closed[ref] = true
	return nil
}

func (f *fakeWriter) Comment(_ context.Context, ref, body string) error {
	f.calls = append(f.calls, fmt.Sprintf("comment %s %s", ref, body))
	return nil
}

// D71: what a person closed in Frankie is closed at the source with a comment
// naming who and why; already-closed and vanished source issues are left alone;
// a failure is retried on the next pass.
func TestCloserPoll(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	ref := func(n int) string { return fmt.Sprintf("https://github.com/o/r/issues/%d", n) }
	mk := func(typ domain.IssueType, n int, parent *domain.Issue, status domain.IssueStatus) domain.Issue {
		t.Helper()
		in := store.NewIssue{ProjectID: p.ID, Type: typ, Title: "t", CreatedBy: "t", SourceRef: ref(n), Status: status}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	epic := mk(domain.IssueEpic, 1, nil, domain.IssueDraft)
	task := mk(domain.IssueTask, 2, &epic, domain.IssueAwaitingHuman)
	if _, err := s.TransitionIssue(ctx, task.ID, domain.IssueAwaitingHuman, domain.IssueMerged); err != nil {
		t.Fatal(err)
	}
	stuck := mk(domain.IssueTask, 3, nil, domain.IssueAwaitingHuman)
	already := mk(domain.IssueTask, 4, nil, domain.IssueReady)
	gone := mk(domain.IssueBug, 5, nil, domain.IssueDraft)
	if _, err := s.CompleteIssue(ctx, epic.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	for _, is := range []domain.Issue{stuck, already, gone} {
		if _, err := s.CancelIssue(ctx, is.ID, "bo", "its change request was closed"); err != nil {
			t.Fatal(err)
		}
	}

	src := &fakeWriter{closed: map[string]bool{ref(4): true}, gone: map[string]bool{ref(5): true}, fail: map[string]bool{ref(3): true}}
	c := &Closer{Store: s, Trackers: trackertest.Resolver{Tracker: src}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := c.Poll(ctx)
	if err == nil || !strings.Contains(err.Error(), stuck.Key) {
		t.Fatalf("Poll = %v, want the failure for %s", err, stuck.Key)
	}
	want := []string{
		"get " + ref(1),
		"comment " + ref(1) + " Completed in Frankie by ana (" + epic.Key + "): all its sub-issues are finished.",
		"status " + ref(1) + " merged",
		"get " + ref(3),
		"comment " + ref(3) + " Canceled in Frankie by bo (" + stuck.Key + "): its change request was closed",
		"status " + ref(3) + " canceled",
		"get " + ref(4), // closed already: no comment
		"get " + ref(5), // gone
	}
	if !slices.Equal(src.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(src.calls, "\n"), strings.Join(want, "\n"))
	}

	// The failed close is retried; the rest are done.
	src.calls, src.fail = nil, nil
	if err := c.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if len(src.calls) != 3 || src.calls[0] != "get "+ref(3) || !strings.HasPrefix(src.calls[2], "status "+ref(3)) {
		t.Errorf("retry calls = %v, want only %s again", src.calls, stuck.Key)
	}
	src.calls = nil
	if err := c.Poll(ctx); err != nil || len(src.calls) != 0 {
		t.Errorf("third pass = %v, %v; want nothing left to do", src.calls, err)
	}
}

// D195: an issue that merged in a repository other than the project's primary
// is closed at the source by Frankie, with a comment that says it merged and
// where, once, because its change request carries no "Closes #n".
func TestCloserClosesIssueMergedInMemberRepository(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	conn, err := s.CreateGitConnection(ctx, store.NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatal(err)
	}
	primary, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatal(err)
	}
	mobile, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/mobile", ProjectName: "mobile", ProjectKeyPrefix: "mob"})
	if err != nil {
		t.Fatal(err)
	}
	project := primary.Projects[0].ID
	if _, err := s.LinkRepositoryToProject(ctx, project, mobile.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	ref := "https://github.com/acme/app/issues/7"
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: project, Type: domain.IssueTask, Title: "t", Spec: "Repo: acme/mobile", CreatedBy: "t", SourceRef: ref})
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged} {
		if _, err := s.TransitionIssue(ctx, is.ID, is.Status, to); err != nil {
			t.Fatal(err)
		}
		is.Status = to
	}

	src := &fakeWriter{closed: map[string]bool{}}
	c := &Closer{Store: s, Trackers: trackertest.Resolver{Tracker: src}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for range 2 {
		if err := c.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"get " + ref,
		"comment " + ref + " Merged in Frankie (" + is.Key + "): its change was merged in acme/mobile.",
		"status " + ref + " merged",
	}
	if !slices.Equal(src.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(src.calls, "\n"), strings.Join(want, "\n"))
	}
}

// D233: on a git host a start writes nothing, but the issue is marked started
// once, so the loop does not come back to it.
func TestCloserStartsGitHostIssueOnce(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	ref := "https://github.com/o/r/issues/1"
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: ref})
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range []domain.IssueStatus{domain.IssueReady, domain.IssueRunning} {
		if _, err := s.TransitionIssue(ctx, is.ID, is.Status, to); err != nil {
			t.Fatal(err)
		}
		is.Status = to
	}
	src := &fakeWriter{closed: map[string]bool{}}
	c := &Closer{Store: s, Trackers: trackertest.Resolver{Tracker: src}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for range 2 {
		if err := c.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"status " + ref + " running"}; !slices.Equal(src.calls, want) {
		t.Errorf("calls = %v, want %v", src.calls, want)
	}
	if got, _ := s.GetIssue(ctx, is.ID); got.SourceClosedAt != nil {
		t.Error("a start closed the source issue")
	}
}

// D233: in a project that takes its issues from a tracker connection a start
// moves the issue once, an issue closed there by a person is left alone, a
// failed write is retried, and a merged issue is completed without a comment
// (no change request closes it) while one a person closed keeps D71's comment.
func TestCloserWritesBackToATracker(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "frankie-linear", "fl")
	conn, err := s.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "lin", Kind: "linear", AuthType: "token", SealedCredential: []byte("x"), CreatedBy: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &conn.ID, Scope: "FL"}, "ana"); err != nil {
		t.Fatal(err)
	}
	var mkUnder func(n int, parent *domain.Issue, path ...domain.IssueStatus) domain.Issue
	mk := func(n int, path ...domain.IssueStatus) domain.Issue {
		t.Helper()
		return mkUnder(n, nil, path...)
	}
	mkUnder = func(n int, parent *domain.Issue, path ...domain.IssueStatus) domain.Issue {
		t.Helper()
		in := store.NewIssue{ProjectID: p.ID, Type: domain.IssueGeneric, Title: "t", CreatedBy: "t", Number: n, SourceRef: fmt.Sprintf("linear:%d", n)}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		for _, to := range path {
			if is, err = s.TransitionIssue(ctx, is.ID, is.Status, to); err != nil {
				t.Fatal(err)
			}
		}
		return is
	}
	running := mk(1, domain.IssueReady, domain.IssueRunning)
	closedThere := mk(2, domain.IssueReady, domain.IssueRunning)
	failing := mk(3, domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman)
	merged := mk(4, domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged)
	parent := mk(5)
	mkUnder(6, &parent, domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged)
	if _, err := s.CompleteIssue(ctx, parent.ID, "ana"); err != nil {
		t.Fatal(err)
	}

	src := &fakeWriter{kind: tracker.KindLinear, closed: map[string]bool{"linear:2": true}, fail: map[string]bool{"linear:3": true}}
	c := &Closer{Store: s, Trackers: trackertest.Resolver{Tracker: src}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err = c.Poll(ctx)
	if err == nil || !strings.Contains(err.Error(), failing.Key) || strings.Contains(err.Error(), merged.Key) {
		t.Fatalf("Poll = %v, want only the failure for %s", err, failing.Key)
	}
	want := []string{
		"get linear:1", "status linear:1 running",
		"get linear:2", // closed there: not moved back
		"get linear:3", "status linear:3 running",
		"get linear:4", "status linear:4 merged", // no comment: nobody closed it, no change request does
		"get linear:6", "status linear:6 merged",
		"get linear:5", "comment linear:5 Completed in Frankie by ana (" + parent.Key + "): all its sub-issues are finished.", "status linear:5 merged",
	}
	if !slices.Equal(src.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(src.calls, "\n"), strings.Join(want, "\n"))
	}
	for _, is := range []domain.Issue{running, closedThere} {
		if got, _ := s.GetIssue(ctx, is.ID); got.SourceClosedAt != nil {
			t.Errorf("%s was closed by its start", is.Key)
		}
	}

	// The failed start is retried alone; then nothing is left.
	src.calls, src.fail = nil, nil
	if err := c.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"get linear:3", "status linear:3 running"}; !slices.Equal(src.calls, want) {
		t.Errorf("retry calls = %v, want %v", src.calls, want)
	}
	src.calls = nil
	if err := c.Poll(ctx); err != nil || len(src.calls) != 0 {
		t.Errorf("third pass = %v, %v; want nothing left", src.calls, err)
	}
}

// M21 (D271): an issue done with its report posted is closed at the source as
// completed, in the project's primary repository too, and with no comment of
// its own: the report is the comment. A pass finds it once.
func TestCloserClosesAnIssueDoneWithoutAChange(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	ref := "https://github.com/o/r/issues/7"
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: ref, Status: domain.IssueRunning})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueRunning, domain.IssueDone); err != nil {
		t.Fatal(err)
	}
	src := &fakeWriter{closed: map[string]bool{}}
	c := &Closer{Store: s, Trackers: trackertest.Resolver{Tracker: src}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"get " + ref, "status " + ref + " merged"}; !slices.Equal(src.calls, want) {
		t.Errorf("calls = %v, want %v", src.calls, want)
	}
	src.calls = nil
	if err := c.Poll(ctx); err != nil || len(src.calls) != 0 {
		t.Errorf("second pass = %v, %v; want nothing left to do", src.calls, err)
	}
}
