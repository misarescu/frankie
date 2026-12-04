package intake

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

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
	src := &fakeSource{getter: w, issues: []domain.ExternalIssue{{Number: 6, Title: "t", Open: true, Ref: ref(6), Scope: "o/r", Author: "mi", Labels: []string{"factory"}}}}
	in := &Intake{Store: s, Trackers: src.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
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
	in := &Intake{Store: s, Trackers: (&fakeSource{getter: w}).resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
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

// D203: a split story whose sub-issues were merged is completed by `frankie`
// on the poll, and a sub-issue that lost its parent while closed on the
// provider gets it back first (the state gc-99 and gc-100 were in).
func TestPollCompletesASplitStory(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	ref := func(n int) string { return fmt.Sprintf("https://github.com/o/r/issues/%d", n) }
	story, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueStory, Title: "story", CreatedBy: "t", SourceRef: ref(1)})
	if err != nil {
		t.Fatal(err)
	}
	repos := make([]uuid.UUID, 2)
	conn := uuid.New()
	if _, err := s.Pool().Exec(ctx, `INSERT INTO git_connections (id, name, provider, auth_type, base_url, encrypted_credential)
		VALUES ($1, 'c', 'github', 'token', 'https://github.com', '\x00')`, conn); err != nil {
		t.Fatal(err)
	}
	for i := range repos {
		repos[i] = uuid.New()
		if _, err := s.Pool().Exec(ctx, `INSERT INTO repositories (id, connection_id, full_name, clone_url) VALUES ($1, $2, $3, 'https://x')`,
			repos[i], conn, fmt.Sprintf("o/r%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for n := 2; n <= 3; n++ {
		parent := &story.ID
		if n == 2 {
			parent = nil // the earlier sync took it away
		}
		is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", SourceRef: ref(n), ParentID: parent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool().Exec(ctx, `UPDATE issues SET repository_id = $2 WHERE id = $1`, is.ID, repos[n-2]); err != nil {
			t.Fatal(err)
		}
		from := domain.IssueDraft
		for _, to := range []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueAwaitingHuman, domain.IssueMerged} {
			if _, err := s.TransitionIssue(ctx, is.ID, from, to); err != nil {
				t.Fatal(err)
			}
			from = to
		}
	}
	e := func(n int, open bool) domain.ExternalIssue {
		x := ext(n, "factory")
		x.Open = open
		return x
	}
	st := e(1, true)
	st.SubIssues = 2
	src := &fakeSource{issues: []domain.ExternalIssue{st}, subs: map[int][]domain.ExternalIssue{1: {e(2, false), e(3, false)}}}
	in := &Intake{Store: s, Trackers: src.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main"}}}
	for range 2 { // the second poll changes nothing
		if err := in.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetIssue(ctx, story.ID)
	if err != nil || got.Status != domain.IssueMerged || got.ClosedBy != "frankie" {
		t.Fatalf("story = %s by %q, %v; want merged by frankie", got.Status, got.ClosedBy, err)
	}
	if two, _ := s.GetIssueBySourceRef(ctx, p.ID, ref(2)); two.ParentID == nil || *two.ParentID != story.ID {
		t.Errorf("sub-issue #2 parent = %v, want the story restored", two.ParentID)
	}
}
