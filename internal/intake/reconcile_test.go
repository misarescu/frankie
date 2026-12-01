package intake

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// D176: a draft whose provider issue closed or was deleted is canceled with a
// reason and nothing is written to the provider; a draft whose issue is open
// (unlabelled) and every other status stay as they are; a second poll changes
// nothing.
func TestPollCancelsDraftsWhoseSourceClosed(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	ref := func(n int) string { return fmt.Sprintf("https://github.com/o/r/issues/%d", n) }
	mk := func(n int, status domain.IssueStatus) domain.Issue {
		t.Helper()
		is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: ref(n), Status: status})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	closed := mk(1, domain.IssueDraft)
	gone := mk(2, domain.IssueDraft)
	unlabelled := mk(3, domain.IssueDraft)
	running := mk(4, domain.IssueRunning)
	refining := mk(5, domain.IssueRefining)
	labelled := mk(6, domain.IssueDraft)

	w := &fakeWriter{closed: map[string]bool{ref(1): true, ref(4): true, ref(5): true}, gone: map[string]bool{ref(2): true}}
	src := &fakeSource{issues: []domain.ExternalIssue{{Number: 6, Title: "t", Open: true, Ref: ref(6), Repo: "o/r", Author: "mi", Labels: []string{"factory"}}}}
	in := &Intake{Store: s, Source: src, Getter: w, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main", Provider: domain.GitProviderGitHub}}}

	for range 2 {
		if err := in.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reload := func(is domain.Issue) domain.Issue {
		t.Helper()
		got, err := s.GetIssue(ctx, is.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := reload(closed); got.Status != domain.IssueCanceled || got.CloseReason != "closed on github" || got.SourceClosedAt == nil {
		t.Errorf("closed draft = %s %q source_closed_at %v", got.Status, got.CloseReason, got.SourceClosedAt)
	}
	if got := reload(gone); got.Status != domain.IssueCanceled || got.CloseReason != "deleted on github" {
		t.Errorf("deleted draft = %s %q", got.Status, got.CloseReason)
	}
	for name, c := range map[string]struct {
		is   domain.Issue
		want domain.IssueStatus
	}{
		"unlabelled": {unlabelled, domain.IssueDraft},
		"running":    {running, domain.IssueRunning},
		"refining":   {refining, domain.IssueRefining},
		"labelled":   {labelled, domain.IssueDraft},
	} {
		if got := reload(c.is); got.Status != c.want {
			t.Errorf("%s issue is %s, want %s", name, got.Status, c.want)
		}
	}
	for _, c := range w.calls {
		if !strings.HasPrefix(c, "get ") {
			t.Errorf("a write reached the provider: %s", c)
		}
	}
	// Nothing is left for the write-back: both are already closed at the source.
	if due, _ := s.ListIssuesToCloseAtSource(ctx, 10); len(due) != 0 {
		t.Errorf("%d issues left for the closer", len(due))
	}
}

// D176: at most closeBatch provider reads a pass, resuming where the last stopped.
func TestPollBoundsClosedDraftChecks(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	w := &fakeWriter{closed: map[string]bool{}}
	for n := 1; n <= closeBatch+5; n++ {
		r := fmt.Sprintf("https://github.com/o/r/issues/%d", n)
		w.closed[r] = true
		if _, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: r}); err != nil {
			t.Fatal(err)
		}
	}
	in := &Intake{Store: s, Source: &fakeSource{}, Getter: w, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main"}}}
	if err := in.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.calls) != closeBatch {
		t.Fatalf("first pass read %d, want %d", len(w.calls), closeBatch)
	}
	if err := in.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListDraftsOutsideSource(ctx, p.ID, nil); len(got) != 0 {
		t.Errorf("%d drafts left after two passes", len(got))
	}
}
