package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func newTask(t *testing.T, s *Store, p domain.Project, spec string) domain.Issue {
	t.Helper()
	is, err := s.CreateIssue(t.Context(), NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Spec: spec, CreatedBy: "t"})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	return is
}

// M15.1, D189: an issue's `Repo: <owner/name>` line sets the repository its
// change is made in, when the project links it.
func TestIssueRepositoryFromItsText(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}

	plain := newTask(t, s, f.project, "Build it.")
	named := newTask(t, s, f.project, "Build it.\n\nRepo: Acme/Mobile\n")
	unlinked := newTask(t, s, f.project, "Build it.\n\nRepo: acme/web\n")
	if plain.RepositoryID != nil {
		t.Errorf("an issue naming no repository has %v", plain.RepositoryID)
	}
	if named.RepositoryID == nil || *named.RepositoryID != f.mobile {
		t.Errorf("an issue naming acme/mobile has %v, want %v (case ignored)", named.RepositoryID, f.mobile)
	}
	if unlinked.RepositoryID != nil {
		t.Errorf("an issue naming a repository the project does not link has %v", unlinked.RepositoryID)
	}

	// An edit of Frankie's copy moves it, and removing the line frees it.
	edited, _, err := s.EditSpecCopy(ctx, plain.ID, "Build it.\nRepo: acme/mobile", "ana")
	if err != nil {
		t.Fatalf("EditSpecCopy: %v", err)
	}
	if edited.RepositoryID == nil || *edited.RepositoryID != f.mobile {
		t.Errorf("after adding the line: %v", edited.RepositoryID)
	}
	edited, _, err = s.EditSpecCopy(ctx, plain.ID, "Build it.", "ana")
	if err != nil {
		t.Fatal(err)
	}
	if edited.RepositoryID != nil {
		t.Errorf("after removing the line: %v", edited.RepositoryID)
	}
}

// D189: a synced draft takes the repository its text names, and loses it when
// the text stops naming one.
func TestSyncedIssueRepository(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	sync := func(body string) domain.Issue {
		t.Helper()
		if _, err := s.SyncIssues(ctx, f.project.ID, []SourceIssue{{Ref: "https://github.com/acme/app/issues/1", Type: domain.IssueTask,
			Title: "t", Spec: body, CreatedBy: "github:ana", Status: domain.IssueDraft}}); err != nil {
			t.Fatalf("SyncIssues: %v", err)
		}
		is, err := s.GetIssueBySourceRef(ctx, f.project.ID, "https://github.com/acme/app/issues/1")
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	if is := sync("Build it.\nRepo: acme/mobile"); is.RepositoryID == nil || *is.RepositoryID != f.mobile {
		t.Errorf("first sync: %v", is.RepositoryID)
	}
	if is := sync("Build it."); is.RepositoryID != nil {
		t.Errorf("a text that stopped naming it: %v", is.RepositoryID)
	}
}

// D189: an issue that names a repository the project does not link is refused
// at start with the reason, and starts once the project links it. A parent only
// groups its children, so its own text is not checked.
func TestStartRefusesAnUnlinkedRepository(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	is := newTask(t, s, f.project, "Build it.\nRepo: acme/mobile")

	_, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), `names the repository "acme/mobile"`) || !strings.Contains(err.Error(), "does not link") {
		t.Fatalf("start = %v, want a refusal that names the repository", err)
	}
	if cur, _ := s.GetIssue(ctx, is.ID); cur.StartRequestedAt != nil {
		t.Error("a refused start was recorded")
	}

	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); err != nil {
		t.Fatalf("start after linking: %v", err)
	}
	if cur, _ := s.GetIssue(ctx, is.ID); cur.RepositoryID == nil || *cur.RepositoryID != f.mobile {
		t.Errorf("repository after the late link = %v, want %v", cur.RepositoryID, f.mobile)
	}

	// An epic over the unlinked one is refused through its child.
	epic, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueEpic, Title: "e", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	story, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueStory, Title: "s", CreatedBy: "t", ParentID: &epic.ID, Spec: "Repo: acme/nowhere"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), story.Key) {
		t.Errorf("start of the epic = %v, want a refusal naming %s", err, story.Key)
	}
}

// D189: a repository that issues name cannot be deleted, and cannot be
// unlinked while issues of the project that have not ended name it.
func TestRepositoryNamedByIssuesStays(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	is := newTask(t, s, f.project, "Build it.\nRepo: acme/mobile")

	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.mobile, "ana"); !errors.Is(err, ErrRepositoryHasIssues) {
		t.Errorf("unlink = %v, want ErrRepositoryHasIssues", err)
	}
	if err := s.DeleteRepository(ctx, f.mobile); !errors.Is(err, ErrRepositoryHasIssues) {
		t.Errorf("delete = %v, want ErrRepositoryHasIssues", err)
	}

	// Once the issue ended it no longer holds the link, but still the row.
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET status = 'canceled' WHERE id = $1`, is.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Errorf("unlink after the issue ended: %v", err)
	}
	if err := s.DeleteRepository(ctx, f.mobile); !errors.Is(err, ErrRepositoryHasIssues) {
		t.Errorf("delete after the issue ended = %v, want ErrRepositoryHasIssues", err)
	}
}

// D189: approving a refined spec keeps the repository the issue is made in,
// and its line, whatever the refiner wrote.
func TestApproveSpecKeepsTheRepository(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	is := newTask(t, s, f.project, "Build it.\nRepo: acme/mobile")
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET status = 'refining', spec_proposal = $2 WHERE id = $1`, is.ID,
		`{"spec":"A refined text.","acceptance_criteria":["it works"]}`); err != nil {
		t.Fatal(err)
	}
	got, err := s.ApproveSpec(ctx, is.ID, "ana")
	if err != nil {
		t.Fatalf("ApproveSpec: %v", err)
	}
	if got.RepositoryID == nil || *got.RepositoryID != f.mobile || domain.ExtractRepo(got.Spec) != "acme/mobile" {
		t.Errorf("approved issue: repository %v, spec %q", got.RepositoryID, got.Spec)
	}
}

// D195: a person editing the refiner's proposal can change its `Repo:` line;
// approving moves the issue to the repository the approved text names, and
// refuses one the project does not link, leaving the issue as it was.
func TestApproveSpecFollowsTheProposalsRepository(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	refine := func(proposalSpec string) domain.Issue {
		t.Helper()
		is := newTask(t, s, f.project, "Build it.")
		if _, err := s.pool.Exec(ctx, `UPDATE issues SET status = 'refining', spec_proposal = $2 WHERE id = $1`, is.ID,
			`{"spec":`+quote(proposalSpec)+`,"acceptance_criteria":["it works"]}`); err != nil {
			t.Fatal(err)
		}
		return is
	}

	is := refine("A refined text.\n\nRepo: acme/mobile\n")
	got, err := s.ApproveSpec(ctx, is.ID, "ana")
	if err != nil {
		t.Fatalf("ApproveSpec: %v", err)
	}
	if got.RepositoryID == nil || *got.RepositoryID != f.mobile {
		t.Errorf("approved issue's repository = %v, want the one its approved text names (%v)", got.RepositoryID, f.mobile)
	}

	bad := refine("A refined text.\n\nRepo: acme/web\n")
	if _, err := s.ApproveSpec(ctx, bad.ID, "ana"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "acme/web") {
		t.Fatalf("approving a text that names an unlinked repository = %v, want ErrConflict naming it", err)
	}
	after, err := s.GetIssue(ctx, bad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != domain.IssueRefining || after.SpecProposal == nil {
		t.Errorf("refused issue = %s, proposal %v; want it left refining with its proposal", after.Status, after.SpecProposal)
	}

	// A draft approved as written follows its text the same way.
	draft := newTask(t, s, f.project, "Build it.\nRepo: acme/mobile")
	if _, err := s.pool.Exec(ctx, `UPDATE issues SET repository_id = NULL WHERE id = $1`, draft.ID); err != nil {
		t.Fatal(err)
	}
	if got, err = s.ApproveSpec(ctx, draft.ID, "ana"); err != nil || got.RepositoryID == nil || *got.RepositoryID != f.mobile {
		t.Errorf("approved draft = %v, %v; want repository %v", got.RepositoryID, err, f.mobile)
	}
}

// D198: a story with no sub-issues whose text names several linked
// repositories and chooses none is not started: it is split first.
func TestStartOfAStoryAcrossRepositoriesNeedsASplit(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	story := func(spec string, parent *uuid.UUID) domain.Issue {
		t.Helper()
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueStory, Title: "s", Spec: spec, CreatedBy: "t", ParentID: parent})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	across := story("Add a field in acme/app and show it in acme/mobile.", nil)

	_, err := s.RequestIssueStart(ctx, []uuid.UUID{across.ID}, "ana")
	var need *SplitNeededError
	if !errors.As(err, &need) || !errors.Is(err, ErrConflict) || len(need.Stories) != 1 || need.Stories[0].ID != across.ID ||
		strings.Join(need.Names[across.Key], ",") != "acme/app,acme/mobile" || !strings.Contains(err.Error(), "split it into one sub-issue per repository") {
		t.Fatalf("start = %v, want a SplitNeededError for %s", err, across.Key)
	}
	if cur, _ := s.GetIssue(ctx, across.ID); cur.StartRequestedAt != nil {
		t.Error("a refused start was recorded")
	}

	// Choosing one repository, or naming only one, or having been split, starts it.
	for name, spec := range map[string]string{
		"a Repo line":      "Repo: acme/app\n\nalso acme/mobile",
		"one repository":   "Only acme/app.",
		"no repository":    "Make it faster.",
		"an unlinked name": "acme/app and acme/web",
	} {
		if _, err := s.RequestIssueStart(ctx, []uuid.UUID{story(spec, nil).ID}, "ana"); err != nil {
			t.Errorf("%s: start = %v", name, err)
		}
	}
	// An epic over the story is refused through it, and a story with sub-issues is not.
	epic, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueEpic, Title: "e", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	under := story("acme/app and acme/mobile", &epic.ID)
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); !errors.As(err, &need) || need.Stories[0].ID != under.ID {
		t.Errorf("start of the epic = %v, want a SplitNeededError for %s", err, under.Key)
	}
	if _, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", ParentID: &under.ID, Spec: "Repo: acme/app"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Errorf("start of a story that was split = %v", err)
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// D198, D214: a leaf of any type label but bug whose text names several
// repositories is split first; a bug is not asked to be.
func TestStartAcrossRepositoriesNeedsASplitForAnyType(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []domain.IssueType{domain.IssueTask, domain.IssueEpic, domain.IssueGeneric} {
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: typ, Title: "x", Spec: "acme/app and acme/mobile", CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		var need *SplitNeededError
		if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); !errors.As(err, &need) {
			t.Errorf("start of a %s across repositories = %v, want a SplitNeededError", typ, err)
		}
	}
	bug, err := s.CreateIssue(ctx, NewIssue{ProjectID: f.project.ID, Type: domain.IssueBug, Title: "x", Spec: "acme/app and acme/mobile", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{bug.ID}, "ana"); err != nil {
		t.Errorf("start of a bug = %v", err)
	}
}
