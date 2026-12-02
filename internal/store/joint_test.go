package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// splitStory is a story of a project of three repositories split into one
// sub-issue each: the Protobuf one (acme/mobile here), the API (acme/app, the
// primary) and the gateway configuration (acme/web), as Mihai's case has it.
type splitStory struct {
	project             domain.Project
	story               domain.Issue
	proto, api, gateway domain.Issue
}

func newSplitStory(t *testing.T, s *Store) splitStory {
	t.Helper()
	ctx := t.Context()
	tp := newTwoRepoProject(t, s)
	for _, id := range []uuid.UUID{tp.web, tp.mobile} {
		if _, err := s.LinkRepositoryToProject(ctx, tp.project.ID, id, "ana"); err != nil {
			t.Fatalf("LinkRepositoryToProject: %v", err)
		}
	}
	story, err := s.CreateIssue(ctx, NewIssue{ProjectID: tp.project.ID, Type: domain.IssueStory, Title: "story", Status: domain.IssueDraft, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	sub := func(title, repo string) domain.Issue {
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: tp.project.ID, ParentID: &story.ID, Type: domain.IssueTask, Title: title,
			Spec: "Repo: " + repo, Status: domain.IssueReady, CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	return splitStory{project: tp.project, story: story, proto: sub("proto", "acme/mobile"), api: sub("api", "acme/app"), gateway: sub("gateway", "acme/web")}
}

// edge makes to wait for from the way mode says.
func (f splitStory) edge(t *testing.T, s *Store, to, from domain.Issue, mode domain.DependencyMode) {
	t.Helper()
	if err := s.AddIssueDependency(t.Context(), to.ID, from.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE issue_dependencies SET mode = $1 WHERE issue_id = $2 AND depends_on_id = $3`, string(mode), to.ID, from.ID); err != nil {
		t.Fatal(err)
	}
}

// D191, D199: the sub-issues joined by `together` edges form one group, in the
// project's merge order, each with its repository; a `released` edge joins nothing.
func TestJointGroupFor(t *testing.T) {
	s := newTestStore(t)
	f := newSplitStory(t, s)
	f.edge(t, s, f.api, f.proto, domain.DependencyReleased)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)

	for _, is := range []domain.Issue{f.api, f.gateway} {
		g, err := s.JointGroupFor(t.Context(), is)
		if err != nil || g == nil {
			t.Fatalf("JointGroupFor(%s) = %+v, %v", is.Key, g, err)
		}
		if g.StoryID != f.story.ID || len(g.Members) != 2 {
			t.Fatalf("group of %s = %+v, want the story's, two members", is.Key, g)
		}
		got := []string{g.Members[0].Repo, g.Members[1].Repo}
		if !slices.Equal(got, []string{"acme/app", "acme/web"}) || g.Members[0].IssueID != f.api.ID || g.Members[1].IssueID != f.gateway.ID {
			t.Errorf("members of %s = %+v, want the API then the gateway, in the project's repository order", is.Key, g.Members)
		}
		if g.Members[0].Position >= g.Members[1].Position {
			t.Errorf("positions = %d, %d, want ascending", g.Members[0].Position, g.Members[1].Position)
		}
	}
	if g, err := s.JointGroupFor(t.Context(), f.proto); err != nil || g != nil {
		t.Errorf("group of the protobuf issue, which waits for a release and merges alone, = %+v, %v; want none", g, err)
	}
	if g, err := s.JointGroupFor(t.Context(), f.story); err != nil || g != nil {
		t.Errorf("group of the story = %+v, %v; want none", g, err)
	}
}

// Two members in one repository would wait for each other's queue head: the
// group is refused with the reason, for the scheduler to fail the issue with.
func TestJointGroupForRefusesTwoMembersInOneRepository(t *testing.T) {
	s := newTestStore(t)
	f := newSplitStory(t, s)
	second, err := s.CreateIssue(t.Context(), NewIssue{ProjectID: f.project.ID, ParentID: &f.story.ID, Type: domain.IssueTask, Title: "again",
		Spec: "Repo: acme/web", Status: domain.IssueReady, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)
	f.edge(t, s, second, f.gateway, domain.DependencyTogether)
	if _, err := s.JointGroupFor(t.Context(), f.api); !errors.Is(err, ErrInvalidJointGroup) {
		t.Fatalf("JointGroupFor = %v, want ErrInvalidJointGroup", err)
	}
}

// D199: a together-group merges as one, so a release edge from one member to a
// blocker that waits for another member is a deadlock the issue graph does not
// show (A with B, A -> C released, C -> B released). Each member fails at its
// start with the reason.
func TestJointGroupForRefusesADeadlockThroughTheGroup(t *testing.T) {
	s := newTestStore(t)
	f := newSplitStory(t, s)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)
	f.edge(t, s, f.proto, f.api, domain.DependencyReleased)
	f.edge(t, s, f.gateway, f.proto, domain.DependencyReleased)
	for _, is := range []domain.Issue{f.api, f.gateway} {
		g, err := s.JointGroupFor(t.Context(), is)
		if !errors.Is(err, ErrInvalidJointGroup) || !strings.Contains(err.Error(), "deadlock") {
			t.Errorf("JointGroupFor(%s) = %+v, %v, want ErrInvalidJointGroup naming the deadlock", is.Key, g, err)
		}
	}
}

// D199: a partner that was canceled can never merge, so its group fails at
// start rather than after a full run.
func TestJointGroupForRefusesACanceledPartner(t *testing.T) {
	s := newTestStore(t)
	f := newSplitStory(t, s)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)
	if _, err := s.pool.Exec(t.Context(), `UPDATE issues SET status = 'canceled' WHERE id = $1`, f.gateway.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.JointGroupFor(t.Context(), f.api)
	if !errors.Is(err, ErrInvalidJointGroup) || !strings.Contains(err.Error(), f.gateway.Key) || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("JointGroupFor = %v, want ErrInvalidJointGroup naming the canceled partner", err)
	}
}

// D199: an issue is waited on for its release only by an issue that has not
// merged and says `released`; a `together` or plain blocker is not.
func TestHasReleasedDependentsWaiting(t *testing.T) {
	s := newTestStore(t)
	f := newSplitStory(t, s)
	f.edge(t, s, f.api, f.proto, domain.DependencyReleased)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)
	for _, c := range []struct {
		is   domain.Issue
		want bool
	}{{f.proto, true}, {f.api, false}, {f.gateway, false}} {
		if got, err := s.HasReleasedDependentsWaiting(t.Context(), c.is.ID); err != nil || got != c.want {
			t.Errorf("%s = %v, %v; want %v", c.is.Key, got, err, c.want)
		}
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE issues SET status = 'merged' WHERE id = $1`, f.api.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.HasReleasedDependentsWaiting(t.Context(), f.proto.ID); err != nil || got {
		t.Errorf("proto after its dependent merged = %v, %v; want false", got, err)
	}
}

// D199: what an issue that waits for a release is told: the version the first
// succeeded release that carried the blocker gave its repository, and until
// there is one, the commit its merge made.
func TestReleasedDependenciesTellTheVersion(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	f := newSplitStory(t, s)
	f.edge(t, s, f.api, f.proto, domain.DependencyReleased)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)

	run := mustRun(t, s, f.proto.ID)
	for _, to := range []domain.IssueStatus{domain.IssueRunning, domain.IssueAwaitingHuman} {
		if _, err := s.pool.Exec(ctx, `UPDATE issues SET status = $1 WHERE id = $2`, string(to), f.proto.ID); err != nil {
			t.Fatal(err)
		}
	}
	cr, err := s.UpsertChangeRequest(ctx, NewChangeRequest{IssueID: f.proto.ID, RunID: run.ID, Repo: "acme/mobile", Number: 7,
		ProviderRef: "https://github.com/acme/mobile/pull/7", Branch: "agent/x/proto", HeadSHA: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordChangeRequestMerged(ctx, cr.ID, "m1"); err != nil {
		t.Fatal(err)
	}

	got, err := s.ReleasedDependencies(ctx, f.api.ID)
	want := []domain.ReleasedDependency{{Key: f.proto.Key, Title: f.proto.Title, Repo: "acme/mobile", SHA: "m1"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("before a release = %+v, %v; want %+v: no version yet, the merge commit", got, err, want)
	}
	if got, err := s.ReleasedDependencies(ctx, f.gateway.ID); err != nil || len(got) != 0 {
		t.Errorf("a together partner waits for no release: %+v, %v", got, err)
	}

	rel, _, err := s.CreateRelease(ctx, NewRelease{ProjectID: f.project.ID, Repo: "acme/app", SHA: "a1",
		Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "a1"}, {Repo: "acme/mobile", SHA: "m1"}}})
	if err != nil {
		t.Fatal(err)
	}
	mustTransitionRelease(t, s, rel.ID, domain.ReleasePending, domain.ReleaseInProgress, domain.ReleaseSucceeded)
	if _, err := s.SetReleaseVersion(ctx, rel.ID, "acme/mobile", domain.Version{Minor: 3}, "", ""); err != nil {
		t.Fatal(err)
	}
	got, err = s.ReleasedDependencies(ctx, f.api.ID)
	want = []domain.ReleasedDependency{{Key: f.proto.Key, Title: f.proto.Title, Repo: "acme/mobile", Version: "v0.3.0", SHA: "m1"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("after the release = %+v, %v; want %+v", got, err, want)
	}
}

// D199: a member's merge into its repository does not merge its issue while the
// set it belongs to is open: the others may still fail and the merge be reverted.
// Once the set merged, its members' issues are merged, once, each with its event.
func TestMemberOfAChangeSetAcrossIssuesIsMergedWithTheSet(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	f := newSplitStory(t, s)
	set := uuid.New()
	var crs []domain.ChangeRequest
	for i, is := range []domain.Issue{f.api, f.gateway} {
		for _, to := range []domain.IssueStatus{domain.IssueRunning, domain.IssueQueued} {
			if _, err := s.TransitionIssue(ctx, is.ID, is.Status, to); err != nil {
				t.Fatal(err)
			}
			is.Status = to
		}
		run := mustRun(t, s, is.ID)
		cr, err := s.UpsertChangeRequest(ctx, NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: []string{"acme/app", "acme/web"}[i], Number: 1 + i,
			ProviderRef: "https://github.com/x/pull/1", Branch: "agent/x", HeadSHA: "h"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := s.UpsertChangeSet(ctx, NewChangeSet{ID: set, ProjectID: f.project.ID, IssueID: is.ID, RunID: run.ID, StoryID: &f.story.ID}); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SetChangeRequestChangeSet(ctx, cr.ID, set); err != nil {
			t.Fatal(err)
		}
		crs = append(crs, cr)
	}
	if _, err := s.TransitionChangeSet(ctx, set, domain.ChangeSetMerging, ""); err != nil {
		t.Fatal(err)
	}

	for i, cr := range crs {
		is, err := s.RecordChangeRequestMerged(ctx, cr.ID, "m"+string(rune('1'+i)))
		if err != nil || is.Status != domain.IssueQueued {
			t.Fatalf("after the merge of member %d its issue is %s, %v; want it still queued", i, is.Status, err)
		}
	}
	members, err := s.ListChangeSetChangeRequests(ctx, set)
	if err != nil || len(members) != 2 {
		t.Fatalf("members = %+v, %v", members, err)
	}

	if _, err := s.TransitionChangeSet(ctx, set, domain.ChangeSetMerged, ""); err != nil {
		t.Fatal(err)
	}
	moved, err := s.MergeChangeSetIssues(ctx, set)
	if err != nil || len(moved) != 2 {
		t.Fatalf("moved = %v, %v; want both issues", moved, err)
	}
	for _, id := range []uuid.UUID{f.api.ID, f.gateway.ID} {
		if is, _ := s.GetIssue(ctx, id); is.Status != domain.IssueMerged {
			t.Errorf("issue %s is %s, want merged", is.Key, is.Status)
		}
	}
	if again, err := s.MergeChangeSetIssues(ctx, set); err != nil || len(again) != 0 {
		t.Errorf("again = %v, %v; want nothing", again, err)
	}
}

// D199: a member waiting in its change set for its partners holds no slot: they
// need the slots to reach their merge step, so with fewer slots than members the
// set would never form. An issue that waits in a queue alone still holds its slot.
func TestQueuedMemberOfAChangeSetHoldsNoSlot(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	f := newSplitStory(t, s)
	f.edge(t, s, f.gateway, f.api, domain.DependencyTogether)
	f.edge(t, s, f.api, f.proto, domain.DependencyReleased)
	for _, is := range []domain.Issue{f.api, f.gateway, f.proto} {
		mustRun(t, s, is.ID)
	}
	setStatus := func(is domain.Issue, status domain.IssueStatus) {
		if _, err := s.pool.Exec(ctx, `UPDATE issues SET status = $1 WHERE id = $2`, string(status), is.ID); err != nil {
			t.Fatal(err)
		}
	}
	busy := func() map[uuid.UUID]bool {
		issues, _, err := s.SchedulingState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]bool{}
		for _, is := range issues {
			out[is.ID] = is.Busy
		}
		return out
	}

	setStatus(f.api, domain.IssueRunning)
	setStatus(f.gateway, domain.IssueRunning)
	setStatus(f.proto, domain.IssueRunning)
	if b := busy(); !b[f.api.ID] || !b[f.gateway.ID] || !b[f.proto.ID] {
		t.Fatalf("busy = %v, want every running issue to hold its slot", b)
	}
	setStatus(f.api, domain.IssueQueued)
	setStatus(f.proto, domain.IssueQueued)
	b := busy()
	if b[f.api.ID] {
		t.Error("a queued member of a change set holds a slot")
	}
	if !b[f.proto.ID] {
		t.Error("an issue queued alone, with a released dependent, gave up its slot")
	}
	if !b[f.gateway.ID] {
		t.Error("a running member gave up its slot")
	}
}

// D199: a merged issue whose changes are all in repositories that declare no
// stage is marked as needing no release, once, and nothing else is.
func TestMarkReleaseNotNeeded(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	lib := mergedIssue(t, s, p.ID, "acme/lib", 1, "m1")
	api := mergedIssue(t, s, p.ID, "acme/api", 2, "m2")
	other := mustProject(t, s)
	foreign := mergedIssue(t, s, other.ID, "acme/lib", 3, "m3")
	running := mustIssue(t, s, p.ID, domain.IssueRunning)

	if _, err := s.MarkReleaseNotNeeded(ctx, p.ID, nil); err == nil {
		t.Error("marking for no repositories accepted")
	}
	marked, err := s.MarkReleaseNotNeeded(ctx, p.ID, []string{"acme/lib"})
	if err != nil || !slices.Equal(marked, []uuid.UUID{lib.ID}) {
		t.Fatalf("marked = %v, %v; want only the library issue", marked, err)
	}
	if again, err := s.MarkReleaseNotNeeded(ctx, p.ID, []string{"acme/lib"}); err != nil || len(again) != 0 {
		t.Errorf("marking again = %v, %v; want nothing", again, err)
	}

	issues, _, err := s.SchedulingState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	notNeeded := map[uuid.UUID]bool{}
	for _, is := range issues {
		notNeeded[is.ID] = is.ReleaseNotNeeded
	}
	if !notNeeded[lib.ID] || notNeeded[api.ID] || notNeeded[foreign.ID] || notNeeded[running.ID] {
		t.Errorf("not needed: lib %v, api %v, another project's %v, running %v; want only the library issue",
			notNeeded[lib.ID], notNeeded[api.ID], notNeeded[foreign.ID], notNeeded[running.ID])
	}
}
