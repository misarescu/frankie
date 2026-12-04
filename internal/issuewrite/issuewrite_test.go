package issuewrite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

const gh = "https://github.com/o/r/issues/"

// fakeSource is a git host: it numbers the issues it is given and echoes them back.
type fakeSource struct {
	trackertest.Base
	got  []domain.NewExternalIssue
	fail error
	next int
}

func (f *fakeSource) CreateIssue(_ context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	f.got = append(f.got, in)
	f.next++
	out := domain.ExternalIssue{Ref: fmt.Sprintf("%s%d", gh, 100+f.next), Scope: f.Scope(), Number: 100 + f.next, Title: in.Title, Body: in.Body, Open: true,
		Labels: in.WithTypeLabel()}
	if f.fail != nil {
		return out, &domain.PartialIssueError{Issue: out, Err: f.fail}
	}
	return out, nil
}

// Get reads an issue of the host: the ones under gh are in its scope.
func (f *fakeSource) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	if strings.HasPrefix(ref, gh) {
		return domain.ExternalIssue{Ref: ref, Scope: f.Scope(), Open: true}, nil
	}
	return domain.ExternalIssue{Ref: ref, Scope: "other/r", Open: true}, nil
}

// newSource is a fake host whose scope is "o/r".
func newSourceFailing(err error) *fakeSource {
	f := newSource()
	f.fail = err
	return f
}

func newSource() *fakeSource { return &fakeSource{Base: trackertest.Base{ScopeName: "o/r"}} }

func testStore(t *testing.T) (*store.Store, domain.Project) {
	t.Helper()
	st, err := store.Open(t.Context(), storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := store.Migrate(t.Context(), st.Pool()); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(t.Context(), "o/r", "or"+uuid.NewString()[:4])
	if err != nil {
		t.Fatal(err)
	}
	return st, p
}

func synced(t *testing.T, st *store.Store, p domain.Project, n int, typ domain.IssueType) domain.Issue {
	t.Helper()
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: typ, Title: "existing", SourceRef: fmt.Sprintf("%s%d", gh, n), CreatedBy: "github:mi"})
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// D174: the issue goes to the host with its type, intake label, parent and
// blockers, and is in the store at once as a draft by the person's name.
func TestWrite(t *testing.T) {
	st, p := testStore(t)
	epic, blocker := synced(t, st, p, 1, domain.IssueEpic), synced(t, st, p, 2, domain.IssueTask)
	src := newSource()
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st, Label: "factory"}
	res, err := w.Write(t.Context(), Request{ProjectID: p.ID, Type: domain.IssueStory, Title: " Add search ", Body: "Touches `web/search.ts`.",
		Parent: &epic, BlockedBy: []domain.Issue{blocker, blocker}, CreatedBy: "Mihai"})
	if err != nil {
		t.Fatal(err)
	}
	in := src.got[0]
	if in.Title != "Add search" || in.Type != domain.IssueStory || in.ParentRef != gh+"1" || len(in.BlockedBy) != 1 || in.BlockedBy[0] != gh+"2" ||
		len(in.Labels) != 1 || in.Labels[0] != "factory" {
		t.Errorf("written to the host: %+v", in)
	}
	is := res.Issue
	if is.Status != domain.IssueDraft || is.SourceRef != gh+"101" || is.CreatedBy != "Mihai" || is.Type != domain.IssueStory ||
		is.ParentID == nil || *is.ParentID != epic.ID || is.Key == "" || res.Warning != "" {
		t.Errorf("recorded issue = %+v, warning %q", is, res.Warning)
	}
	if deps, err := st.ListIssueDependencies(t.Context(), is.ID); err != nil || len(deps) != 1 || deps[0].ID != blocker.ID {
		t.Errorf("deps = %v, %v", deps, err)
	}
	if len(is.FileHints) != 1 || is.FileHints[0] != "web/search.ts" {
		t.Errorf("file hints = %v", is.FileHints)
	}
}

// M15.1, D189: an issue written for a repository carries the `Repo:` line the
// project reads back, once, and one written for none carries none.
func TestWriteNamesTheRepository(t *testing.T) {
	st, p := testStore(t)
	src := newSource()
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}
	if _, err := w.Write(t.Context(), Request{ProjectID: p.ID, Repository: "o/mobile", Type: domain.IssueTask, Title: "a", Body: "Build it.", CreatedBy: "Mihai"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(t.Context(), Request{ProjectID: p.ID, Repository: "o/mobile", Type: domain.IssueTask, Title: "b", Body: "Build it.\nRepo: o/mobile", CreatedBy: "Mihai"}); err != nil {
		t.Fatal(err)
	}
	res, err := w.Write(t.Context(), Request{ProjectID: p.ID, Type: domain.IssueTask, Title: "c", Body: "Build it.", CreatedBy: "Mihai"})
	if err != nil {
		t.Fatal(err)
	}
	if got := src.got[0].Body; got != "Build it.\n\nRepo: o/mobile\n" {
		t.Errorf("body written for a repository = %q", got)
	}
	if got := src.got[1].Body; got != "Build it.\nRepo: o/mobile" {
		t.Errorf("body that names it already = %q", got)
	}
	if got := src.got[2].Body; got != "Build it." || res.Issue.Spec != "Build it." {
		t.Errorf("body written for none = %q, recorded %q", got, res.Issue.Spec)
	}
}

// D174: a relation the host refuses after the issue exists keeps the issue
// without it, as the host has it, and says so.
func TestWritePartial(t *testing.T) {
	st, p := testStore(t)
	epic := synced(t, st, p, 1, domain.IssueEpic)
	src := newSourceFailing(errors.New("sub-issues are off"))
	res, err := (&Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st, Label: "factory"}).Write(t.Context(), Request{ProjectID: p.ID,
		Type: domain.IssueTask, Title: "t", Parent: &epic, CreatedBy: "Mihai"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Warning == "" || res.Issue.ParentID != nil || res.Issue.SourceRef != gh+"101" {
		t.Errorf("result = %+v", res)
	}
}

// D214: the hierarchy has no levels, so a task is written under a task and an
// epic under any issue.
func TestWriteUnderAnyType(t *testing.T) {
	st, p := testStore(t)
	task := synced(t, st, p, 1, domain.IssueTask)
	for _, typ := range []domain.IssueType{domain.IssueTask, domain.IssueEpic, domain.IssueGeneric} {
		src := newSource()
		res, err := (&Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}).Write(t.Context(), Request{ProjectID: p.ID, Type: typ, Title: "t", Parent: &task, CreatedBy: "Mihai"})
		if err != nil || res.Issue.ParentID == nil || *res.Issue.ParentID != task.ID {
			t.Errorf("a %s under a task: %+v, %v", typ, res.Issue, err)
		}
		if len(src.got) != 1 || src.got[0].ParentRef != task.SourceRef {
			t.Errorf("the host got %+v", src.got)
		}
	}
}

// D174: what cannot be written is refused before the host is touched.
func TestWriteRefusals(t *testing.T) {
	st, p := testStore(t)
	epic := synced(t, st, p, 1, domain.IssueEpic)
	local, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueEpic, Title: "local", CreatedBy: "x"})
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := domain.Issue{ID: uuid.New(), Key: "x-1", Type: domain.IssueEpic, SourceRef: "https://github.com/other/r/issues/1"}
	base := Request{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "Mihai"}
	tests := []struct {
		name string
		mod  func(*Request)
		want error
	}{
		{"unknown type", func(r *Request) { r.Type = "chore" }, nil},
		{"no title", func(r *Request) { r.Title = " " }, nil},
		{"no author", func(r *Request) { r.CreatedBy = "" }, nil},
		{"parent without a source issue", func(r *Request) { r.Parent = &local }, ErrNoSourceRef},
		{"parent in another scope", func(r *Request) { r.Parent = &elsewhere }, ErrOtherScope},
		{"blocker in another scope", func(r *Request) { r.BlockedBy = []domain.Issue{elsewhere} }, ErrOtherScope},
		{"task blocked by its own epic", func(r *Request) { r.Parent, r.BlockedBy = &epic, []domain.Issue{epic} }, domain.ErrDependencyCycle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := newSource()
			req := base
			tt.mod(&req)
			_, err := (&Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}).Write(t.Context(), req)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("Write = %v, want an error matching %v", err, tt.want)
			}
			if len(src.got) != 0 {
				t.Errorf("the host was written: %+v", src.got)
			}
		})
	}
}

// D231: on a tracker that numbers its own issues the written issue takes the
// tracker's number as its key, so nothing Postgres allocates can collide with
// the numbers the tracker hands out; a git host's issue gets Frankie's own.
func TestWriteTakesTheTrackersNumber(t *testing.T) {
	st, p := testStore(t)
	src := newSource()
	src.Caps = tracker.Capabilities{OwnKeys: true}
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}
	res, err := w.Write(t.Context(), Request{ProjectID: p.ID, Type: domain.IssueGeneric, Title: "a", Body: "Build `web/a.ts`.", CreatedBy: "Mihai",
		AcceptanceCriteria: []string{"it builds"}, FileHints: []string{"web/b.ts"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Issue.Number != 101 || res.Issue.Key != domain.IssueKey(p.KeyPrefix, 101) {
		t.Errorf("issue = number %d key %s, want the tracker's 101", res.Issue.Number, res.Issue.Key)
	}
	if len(res.Issue.AcceptanceCriteria) != 1 || len(res.Issue.FileHints) != 2 {
		t.Errorf("criteria %v, hints %v; want Frankie's copy kept", res.Issue.AcceptanceCriteria, res.Issue.FileHints)
	}
	// Without OwnKeys the project allocates.
	host := newSource()
	host.next = 50
	w2 := &Writer{Trackers: trackertest.Resolver{Tracker: host}, Store: st}
	res, err = w2.Write(t.Context(), Request{ProjectID: p.ID, Type: domain.IssueTask, Title: "b", CreatedBy: "Mihai"})
	if err != nil || res.Issue.Number != 102 {
		t.Errorf("git host issue = %+v, %v; want the next number past the tracker's, 102", res.Issue, err)
	}
}
