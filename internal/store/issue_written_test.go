package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D174: an issue Frankie wrote is stored at once as a draft with its parent and
// blockers, and the sync that then reads it from the source changes nothing.
func TestRecordWrittenIssueThenSyncIsNoop(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("1", domain.IssueEpic, ""), src("2", domain.IssueTask, "1"))
	epic, blocker := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"]

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	w := WrittenIssue{
		NewIssue: NewIssue{ProjectID: p.ID, ParentID: &epic.ID, Type: domain.IssueStory, Title: "issue 3", Spec: "body 3",
			SourceRef: ghIssues + "3", Labels: []string{"factory", "story"}, CreatedBy: "Mihai"},
		BlockedBy: []uuid.UUID{blocker.ID, blocker.ID}, SourceUpdatedAt: at,
	}
	got, created, err := s.RecordWrittenIssue(t.Context(), w)
	if err != nil || !created {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v", got, created, err)
	}
	if got.Status != domain.IssueDraft || got.SourceRef != ghIssues+"3" || got.CreatedBy != "Mihai" || got.Key == "" || got.ParentID == nil || *got.ParentID != epic.ID {
		t.Errorf("issue = %+v", got)
	}
	if deps, err := s.ListIssueDependencies(t.Context(), got.ID); err != nil || len(deps) != 1 || deps[0].ID != blocker.ID {
		t.Errorf("deps = %v, %v; want the blocker once", deps, err)
	}

	// The source now reports the issue as written: the next sync adds nothing.
	synced := src("3", domain.IssueStory, "1", "2")
	synced.UpdatedAt, synced.Labels, synced.Title, synced.Spec = at, []string{"factory", "story"}, "issue 3", "body 3"
	again := mustSync(t, s, p, src("1", domain.IssueEpic, ""), src("2", domain.IssueTask, "1"), synced)
	if len(again.Created) != 0 || len(again.Warnings) != 0 {
		t.Fatalf("sync created %v, warnings %v", again.Created, again.Warnings)
	}
	after := again.Issues[ghIssues+"3"]
	if after.ID != got.ID || after.Key != got.Key || !after.UpdatedAt.Equal(got.UpdatedAt) || after.CreatedBy != "Mihai" {
		t.Errorf("sync changed the written issue: before %+v after %+v", got, after)
	}
	if n := projectIssueCount(t, s, p); n != 3 {
		t.Errorf("project has %d issues, want 3", n)
	}

	// Recording the same ref again returns the stored issue.
	dup, created, err := s.RecordWrittenIssue(t.Context(), w)
	if err != nil || created || dup.ID != got.ID {
		t.Errorf("second record = %+v, %v, %v; want the stored issue", dup, created, err)
	}
}

// D198: a written issue keeps how it waits for each blocker, and a sync that
// reports the same dependency leaves the mode as it was.
func TestRecordWrittenIssueKeepsTheDependencyMode(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1"))
	story, a, b := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"], res.Issues[ghIssues+"3"]

	got, _, err := s.RecordWrittenIssue(t.Context(), WrittenIssue{
		NewIssue:   NewIssue{ProjectID: p.ID, ParentID: &story.ID, Type: domain.IssueTask, Title: "issue 4", SourceRef: ghIssues + "4", CreatedBy: "Mihai"},
		BlockedBy:  []uuid.UUID{a.ID, b.ID},
		BlockModes: map[uuid.UUID]domain.DependencyMode{a.ID: domain.DependencyTogether},
	})
	if err != nil {
		t.Fatal(err)
	}
	modes, err := s.ListIssueDependencyModes(t.Context(), got.ID)
	if err != nil || len(modes) != 2 || modes[a.ID] != domain.DependencyTogether || modes[b.ID] != domain.DependencyBlocks {
		t.Fatalf("modes = %v, %v; want together for the first and blocks for the second", modes, err)
	}

	// The host reports both as blockers; the sync keeps both edges and their modes.
	mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1"), src("4", domain.IssueTask, "1", "2", "3"))
	if modes, _ = s.ListIssueDependencyModes(t.Context(), got.ID); len(modes) != 2 || modes[a.ID] != domain.DependencyTogether || modes[b.ID] != domain.DependencyBlocks {
		t.Errorf("modes after a sync = %v", modes)
	}
	// An edge added the plain way says blocks.
	if err := s.AddIssueDependency(t.Context(), b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if modes, _ = s.ListIssueDependencyModes(t.Context(), b.ID); modes[a.ID] != domain.DependencyBlocks {
		t.Errorf("AddIssueDependency mode = %v, want blocks", modes[a.ID])
	}
}

// D201: when a sync read the written issue and its blocker first, as a plain
// blocker, recording the write still gives the edge the split's mode.
func TestRecordWrittenIssueAfterSyncKeepsTheSplitsMode(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1", "2"))
	story, a, b := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"], res.Issues[ghIssues+"3"]
	got, created, err := s.RecordWrittenIssue(t.Context(), WrittenIssue{
		NewIssue:   NewIssue{ProjectID: p.ID, ParentID: &story.ID, Type: domain.IssueTask, Title: "issue 3", SourceRef: ghIssues + "3", CreatedBy: "Mihai"},
		BlockedBy:  []uuid.UUID{a.ID},
		BlockModes: map[uuid.UUID]domain.DependencyMode{a.ID: domain.DependencyTogether},
	})
	if err != nil || created || got.ID != b.ID {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v; want the synced issue", got, created, err)
	}
	if modes, err := s.ListIssueDependencyModes(t.Context(), b.ID); err != nil || modes[a.ID] != domain.DependencyTogether {
		t.Errorf("modes = %v, %v; want together", modes, err)
	}
}

func projectIssueCount(t *testing.T, s *Store, p domain.Project) int {
	t.Helper()
	issues, err := s.ListProjectIssues(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(issues)
}

// D174: a sync that read the issue first wins; the write then finds it by source_ref.
func TestRecordWrittenIssueAfterSync(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("7", domain.IssueTask, ""))
	got, created, err := s.RecordWrittenIssue(t.Context(), WrittenIssue{NewIssue: NewIssue{ProjectID: p.ID, Type: domain.IssueTask,
		Title: "issue 7", SourceRef: ghIssues + "7", CreatedBy: "Mihai"}})
	if err != nil || created || got.ID != res.Issues[ghIssues+"7"].ID {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v", got, created, err)
	}
}

// D174, D214: a parent in another project and a blocker that closes a cycle are
// refused before anything is stored, and CheckNewIssue says so without writing;
// no type is refused as a parent.
func TestRecordWrittenIssueRefusesBadRelations(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("1", domain.IssueEpic, ""), src("2", domain.IssueTask, "1"))
	epic, task := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"]

	if err := s.CheckNewIssue(t.Context(), p.ID, domain.IssueTask, &task.ID, nil); err != nil {
		t.Errorf("a task under a task = %v, want it allowed (D214)", err)
	}
	if err := s.CheckNewIssue(t.Context(), p.ID, domain.IssueTask, &uuid.UUID{}, nil); !errors.Is(err, domain.ErrInvalidParent) {
		t.Errorf("a task under no issue at all = %v, want ErrInvalidParent", err)
	}
	// A task under the epic that waits for the epic itself would wait for itself.
	if err := s.CheckNewIssue(t.Context(), p.ID, domain.IssueTask, &epic.ID, []uuid.UUID{epic.ID}); !errors.Is(err, domain.ErrDependencyCycle) {
		t.Errorf("a task blocked by its own epic = %v, want ErrDependencyCycle", err)
	}
	if err := s.CheckNewIssue(t.Context(), p.ID, domain.IssueTask, &epic.ID, []uuid.UUID{task.ID}); err != nil {
		t.Errorf("a task under the epic blocked by a sibling = %v", err)
	}
	_, _, err := s.RecordWrittenIssue(t.Context(), WrittenIssue{NewIssue: NewIssue{ProjectID: p.ID, ParentID: &uuid.UUID{}, Type: domain.IssueTask,
		Title: "x", SourceRef: ghIssues + "9", CreatedBy: "Mihai"}})
	if !errors.Is(err, domain.ErrInvalidParent) {
		t.Fatalf("RecordWrittenIssue = %v, want ErrInvalidParent", err)
	}
	if n := projectIssueCount(t, s, p); n != 2 {
		t.Errorf("a refused issue was stored: %d issues", n)
	}
}

// D231: an issue written to a tracker that keys with its own numbers is
// recorded with the number the tracker gave it, and the next sync finds it.
func TestRecordWrittenIssueTakesTheTrackersNumber(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	w := WrittenIssue{NewIssue: NewIssue{ProjectID: p.ID, Type: domain.IssueGeneric, Title: "t", SourceRef: "jira:10001", Number: 41, CreatedBy: "Mihai"}}
	got, created, err := s.RecordWrittenIssue(t.Context(), w)
	if err != nil || !created || got.Number != 41 || got.Key != domain.IssueKey(p.KeyPrefix, 41) {
		t.Fatalf("RecordWrittenIssue = %+v, %v, %v; want number 41 key %s", got, created, err, domain.IssueKey(p.KeyPrefix, 41))
	}
	synced := mustSync(t, s, p, SourceIssue{Ref: "jira:10001", Type: domain.IssueGeneric, Title: "t", CreatedBy: "jira:x", Status: domain.IssueDraft, Number: 41})
	if len(synced.Created) != 0 || synced.Issues["jira:10001"].ID != got.ID {
		t.Errorf("the sync created %v, want it to find %s", synced.Created, got.Key)
	}
}
