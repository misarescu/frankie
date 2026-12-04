package store

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

const ghIssues = "https://github.com/o/r/issues/"

// src is a SourceIssue for GitHub issue n; parent and blockers are issue numbers.
func src(n string, typ domain.IssueType, parent string, blockedBy ...string) SourceIssue {
	in := SourceIssue{Ref: ghIssues + n, Type: typ, Title: "issue " + n, Spec: "body " + n, Labels: []string{"factory"},
		CreatedBy: "github:mi", Status: domain.IssueDraft}
	if parent != "" {
		in.ParentRef = ghIssues + parent
	}
	for _, b := range blockedBy {
		in.BlockedBy = append(in.BlockedBy, ghIssues+b)
	}
	return in
}

func mustSync(t *testing.T, s *Store, p domain.Project, tree ...SourceIssue) SyncResult {
	t.Helper()
	res, err := s.SyncIssues(t.Context(), p.ID, tree)
	if err != nil {
		t.Fatalf("SyncIssues: %v", err)
	}
	return res
}

func parentKey(t *testing.T, s *Store, res SyncResult, n string) string {
	t.Helper()
	is, err := s.GetIssue(t.Context(), res.Issues[ghIssues+n].ID)
	if err != nil {
		t.Fatal(err)
	}
	if is.ParentID == nil {
		return ""
	}
	parent, err := s.GetIssue(t.Context(), *is.ParentID)
	if err != nil {
		t.Fatal(err)
	}
	return parent.Key
}

func depKeys(t *testing.T, s *Store, res SyncResult, n string) string {
	t.Helper()
	deps, err := s.ListIssueDependencies(t.Context(), res.Issues[ghIssues+n].ID)
	if err != nil {
		t.Fatal(err)
	}
	return keys(deps)
}

// D60: the tree arrives as issues with parents and dependencies, and a second
// sync of the same tree changes nothing.
func TestSyncIssuesCreatesTree(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	leaf := src("4", domain.IssueTask, "2")
	leaf.Status = domain.IssueReady
	tree := []SourceIssue{
		src("1", domain.IssueEpic, ""),
		src("2", domain.IssueStory, "1"),
		leaf,
		src("5", domain.IssueTask, "2", "4"),
	}
	res := mustSync(t, s, p, tree...)
	if len(res.Created) != 4 || len(res.Warnings) != 0 {
		t.Fatalf("created %v, warnings %v", res.Created, res.Warnings)
	}
	epic, story, t4, t5 := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"], res.Issues[ghIssues+"4"], res.Issues[ghIssues+"5"]
	if got := parentKey(t, s, res, "2"); got != epic.Key {
		t.Errorf("story parent = %q, want %s", got, epic.Key)
	}
	if got := parentKey(t, s, res, "5"); got != story.Key {
		t.Errorf("task parent = %q, want %s", got, story.Key)
	}
	if got := depKeys(t, s, res, "5"); got != t4.Key {
		t.Errorf("deps of #5 = %q, want %s", got, t4.Key)
	}
	if t4.Status != domain.IssueReady || t5.Status != domain.IssueDraft || t5.SourceRef != ghIssues+"5" || t5.CreatedBy != "github:mi" {
		t.Errorf("t4 = %+v, t5 = %+v", t4, t5)
	}

	again := mustSync(t, s, p, tree...)
	if len(again.Created) != 0 || len(again.Warnings) != 0 || again.Issues[ghIssues+"5"].UpdatedAt != res.Issues[ghIssues+"5"].UpdatedAt {
		t.Errorf("second sync changed something: created %v, warnings %v", again.Created, again.Warnings)
	}
}

// Issues that never ran follow the source; once run, the factory's copy is kept.
// Parents and dependencies always follow the source.
func TestSyncIssuesFollowsSource(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ready := src("3", domain.IssueTask, "")
	ready.Status = domain.IssueReady
	res := mustSync(t, s, p, src("1", domain.IssueEpic, ""), src("2", domain.IssueTask, "1", "3"), ready)
	mustRun(t, s, res.Issues[ghIssues+"3"].ID)

	draft := src("2", domain.IssueBug, "", "")
	draft.Title, draft.Spec, draft.Labels, draft.BlockedBy = "renamed", "new body", []string{"factory", "bug"}, nil
	moved := src("3", domain.IssueTask, "1")
	moved.Title = "renamed too"
	res2 := mustSync(t, s, p, src("1", domain.IssueEpic, ""), draft, moved)

	d := res2.Issues[ghIssues+"2"]
	if d.Title != "renamed" || d.Spec != "new body" || d.Type != domain.IssueBug || !strings.Contains(strings.Join(d.Labels, ","), "bug") {
		t.Errorf("draft not refreshed: %+v", d)
	}
	if r := res2.Issues[ghIssues+"3"]; r.Title != "issue 3" {
		t.Errorf("an issue that ran took the source title %q", r.Title)
	}
	if got := parentKey(t, s, res2, "2"); got != "" {
		t.Errorf("#2 parent = %q after the source dropped it", got)
	}
	if got := parentKey(t, s, res2, "3"); got != "" { // an issue that ran keeps its parent, here none (D203)
		t.Errorf("#3 parent = %q, want it kept as it was", got)
	}
	if got := depKeys(t, s, res2, "2"); got != "" {
		t.Errorf("#2 deps = %q after the source dropped them", got)
	}
}

func TestSyncIssuesSkipsBadLinks(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p,
		src("1", domain.IssueEpic, ""),
		src("2", domain.IssueTask, "1", "3"),
		src("3", domain.IssueTask, "1", "2"),      // closes a cycle with #2
		src("4", domain.IssueTask, "2"),           // a task may sit under a task (D214)
		src("5", domain.IssueTask, "1", "1"),      // waits for its own epic
		src("6", domain.IssueTask, "", "99", "6"), // outside the tree, and itself: ignored
	)
	if len(res.Warnings) != 2 {
		t.Fatalf("warnings = %q, want 2", res.Warnings)
	}
	if got := depKeys(t, s, res, "2"); got != res.Issues[ghIssues+"3"].Key {
		t.Errorf("#2 deps = %q, want the first edge of the cycle", got)
	}
	if got := depKeys(t, s, res, "3"); got != "" {
		t.Errorf("#3 deps = %q, want the closing edge skipped", got)
	}
	if got := parentKey(t, s, res, "4"); got != res.Issues[ghIssues+"2"].Key {
		t.Errorf("#4 parent = %q, want #2: types do not limit the hierarchy", got)
	}
	if got := depKeys(t, s, res, "5") + depKeys(t, s, res, "6"); got != "" {
		t.Errorf("deps of #5, #6 = %q, want none", got)
	}
}

// D214: a draft takes the source's new type label even when it has children;
// the type does not limit what sits under it.
func TestSyncIssuesTakesTheSourcesTypeWithChildren(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	mustSync(t, s, p, src("1", domain.IssueEpic, ""), src("2", domain.IssueStory, "1"))
	res := mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueStory, "1"))
	if got := res.Issues[ghIssues+"1"].Type; got != domain.IssueStory {
		t.Errorf("#1 type = %s, want story", got)
	}
	if got := parentKey(t, s, res, "2"); got != res.Issues[ghIssues+"1"].Key || len(res.Warnings) != 0 {
		t.Errorf("#2 parent = %q, warnings %q", got, res.Warnings)
	}
}

// Edges between issues the source did not report are not the source's to change.
func TestSyncIssuesLeavesOtherIssuesAlone(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	a := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	b := mustTyped(t, s, p.ID, domain.IssueTask, nil)
	if err := s.AddIssueDependency(t.Context(), b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	mustSync(t, s, p, src("1", domain.IssueTask, ""))
	deps, err := s.ListIssueDependencies(t.Context(), b.ID)
	if err != nil || len(deps) != 1 {
		t.Fatalf("native edge = %v, %v; want kept", deps, err)
	}
}

// D64: a draft follows the source's text; a ready issue (its spec approved, or
// made ready by the scheduler) keeps its copy. A changed text lifts a rejection.
func TestSyncIssuesRefreshesDraftsOnly(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	in := src("1", domain.IssueTask, "")
	res := mustSync(t, s, p, in)
	id := res.Issues[in.Ref].ID
	if _, err := s.RejectSpec(ctx, id, "too vague"); err != nil {
		t.Fatal(err)
	}

	in.Title = "edited on GitHub"
	got := mustSync(t, s, p, in).Issues[in.Ref]
	if got.Title != "edited on GitHub" || got.SpecRejectedAt != nil {
		t.Fatalf("draft = %q, rejected %v; want the edit and the rejection lifted", got.Title, got.SpecRejectedAt)
	}
	if _, err := s.ApproveSpec(ctx, id, "ana"); err != nil {
		t.Fatal(err)
	}
	in.Title = "edited after approval"
	if got := mustSync(t, s, p, in).Issues[in.Ref]; got.Title != "edited on GitHub" {
		t.Fatalf("approved issue = %q, want its approved copy kept", got.Title)
	}
}

// D159: a draft's flag follows the `Flag: <key>` line of its source text, and a
// bug has none.
func TestSyncIssuesFlag(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	flagged := src("1", domain.IssueTask, "")
	flagged.Spec = "Flag: new-ui\n\nRedesign the shelf."
	bug := src("2", domain.IssueBug, "")
	bug.Spec = "Flag: new-ui\n\nBroken."
	plain := src("3", domain.IssueTask, "")
	res := mustSync(t, s, p, flagged, bug, plain)
	flag := func(ref string) string {
		is, err := s.GetIssue(ctx, res.Issues[ghIssues+ref].ID)
		if err != nil {
			t.Fatal(err)
		}
		return is.FlagName
	}
	if got := [3]string{flag("1"), flag("2"), flag("3")}; got != [3]string{"new-ui", "", ""} {
		t.Fatalf("flags after the first sync = %q", got)
	}

	// The text changes on the provider: the draft's flag follows it.
	flagged.Spec = "Flag: shelf-v2\n\nRedesign the shelf."
	plain.Spec = "Flag: `fresh`\nNow with a flag."
	res = mustSync(t, s, p, flagged, bug, plain)
	if got := [2]string{flag("1"), flag("3")}; got != [2]string{"shelf-v2", "fresh"} {
		t.Errorf("flags after the text changed = %q", got)
	}
	flagged.Spec = "No flag any more."
	res = mustSync(t, s, p, flagged, bug, plain)
	if got := flag("1"); got != "" {
		t.Errorf("flag after the line was removed = %q", got)
	}

	// A ready issue keeps its own copy, flag included (D64).
	if _, err := s.TransitionIssue(ctx, res.Issues[ghIssues+"3"].ID, domain.IssueDraft, domain.IssueReady); err != nil {
		t.Fatal(err)
	}
	plain.Spec = "Flag: other"
	res = mustSync(t, s, p, flagged, bug, plain)
	if got := flag("3"); got != "fresh" {
		t.Errorf("flag of a ready issue = %q, want it kept", got)
	}
}

// D202: a split's together edge survives a sync that reads the written
// sub-issue before the host carries its blocker, and keeps its mode once the
// host reports the blocker.
func TestSyncKeepsASplitsEdgeTheHostDoesNotReportYet(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	res := mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"))
	story, a := res.Issues[ghIssues+"1"], res.Issues[ghIssues+"2"]
	b, _, err := s.RecordWrittenIssue(t.Context(), WrittenIssue{
		NewIssue:   NewIssue{ProjectID: p.ID, ParentID: &story.ID, Type: domain.IssueTask, Title: "issue 3", SourceRef: ghIssues + "3", CreatedBy: "Mihai"},
		BlockedBy:  []uuid.UUID{a.ID},
		BlockModes: map[uuid.UUID]domain.DependencyMode{a.ID: domain.DependencyTogether},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The host has the issue but not yet its blocker.
	mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1"))
	if modes, err := s.ListIssueDependencyModes(t.Context(), b.ID); err != nil || modes[a.ID] != domain.DependencyTogether {
		t.Fatalf("after a sync without the blocker: modes = %v, %v; want together", modes, err)
	}
	// Then it reports it.
	mustSync(t, s, p, src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1", "2"))
	if modes, err := s.ListIssueDependencyModes(t.Context(), b.ID); err != nil || modes[a.ID] != domain.DependencyTogether {
		t.Errorf("after a sync with the blocker: modes = %v, %v; want together", modes, err)
	}
}

// D203: an issue that left draft keeps its parent whatever the source reports,
// as it keeps the rest of its copy; a draft still follows the source.
func TestSyncKeepsTheParentOfAnIssueThatLeftDraft(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	story, done, draft := src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1")
	res := mustSync(t, s, p, story, done, draft)
	walk(t, s, res.Issues[done.Ref], toMerged...)

	// The source lost both sub-issues' parent (a listing that lagged behind a close).
	done.ParentRef, draft.ParentRef = "", ""
	res = mustSync(t, s, p, story, done, draft)
	if got := parentKey(t, s, res, "2"); got != res.Issues[story.Ref].Key {
		t.Errorf("merged issue's parent = %q, want %s kept", got, res.Issues[story.Ref].Key)
	}
	if got := parentKey(t, s, res, "3"); got != "" {
		t.Errorf("draft's parent = %q, want the source's: none", got)
	}
}

// D203: a closed sub-issue the source lists, finished in Frankie and without
// its parent, gets the parent back; a draft does not.
func TestSyncRestoresTheParentOfAFinishedClosedSubIssue(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	story, done, draft := src("1", domain.IssueStory, ""), src("2", domain.IssueTask, "1"), src("3", domain.IssueTask, "1")
	res := mustSync(t, s, p, story, done, draft)
	walk(t, s, res.Issues[done.Ref], toMerged...)
	for _, n := range []string{"2", "3"} {
		if _, err := s.pool.Exec(t.Context(), `UPDATE issues SET parent_id = NULL WHERE id = $1`, res.Issues[ghIssues+n].ID); err != nil {
			t.Fatal(err)
		}
	}

	story.ClosedChildRefs = []string{done.Ref, draft.Ref, ghIssues + "99"}
	res.Issues[story.Ref] = mustSync(t, s, p, story).Issues[story.Ref]
	if got := parentKey(t, s, res, "2"); got != res.Issues[story.Ref].Key {
		t.Errorf("merged closed sub-issue's parent = %q, want %s restored", got, res.Issues[story.Ref].Key)
	}
	if got := parentKey(t, s, res, "3"); got != "" {
		t.Errorf("closed draft's parent = %q, want none", got)
	}
}

// D231: a tracker that keys issues with its own numbers gives each new issue
// its number and key; an issue already stored keeps its key whatever the
// tracker reports now.
func TestSyncIssuesTakesTheTrackersNumbers(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	in := func(ref string, n int) SourceIssue {
		return SourceIssue{Ref: ref, Type: domain.IssueGeneric, Title: ref, CreatedBy: "linear:ana", Status: domain.IssueDraft, Number: n}
	}
	res := mustSync(t, s, p, in("linear:a", 12), in("linear:b", 7))
	if got, want := res.Issues["linear:a"].Key, domain.IssueKey(p.KeyPrefix, 12); got != want {
		t.Errorf("key = %s, want %s", got, want)
	}
	if got, want := res.Issues["linear:b"].Number, 7; got != want {
		t.Errorf("number = %d, want %d", got, want)
	}
	// The issue moved to another team and got another number: the key stays.
	again := mustSync(t, s, p, in("linear:a", 3))
	if got, want := again.Issues["linear:a"].Key, domain.IssueKey(p.KeyPrefix, 12); got != want || len(again.Created) != 0 {
		t.Errorf("after a move: key %s created %v, want %s and nothing created", got, again.Created, want)
	}
	// Without a number (a git host) the project allocates, past the tracker's.
	native := mustSync(t, s, p, in("linear:c", 0))
	if got := native.Issues["linear:c"].Number; got != 13 {
		t.Errorf("allocated number = %d, want 13", got)
	}
}
