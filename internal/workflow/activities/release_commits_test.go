package activities

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// twoRepoProject is a project of acme/app (primary) and acme/mobile (member),
// whose base branches have the given heads ("repo:branch"), and the activities
// that request its releases.
func twoRepoProject(t *testing.T, heads map[string]string) (*Activities, *fakeStarter) {
	t.Helper()
	st := storetest.New(t)
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	app, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatal(err)
	}
	project, err := st.GetProject(t.Context(), app.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: "acme/mobile", ProjectName: project.Name, By: "ana"}); err != nil {
		t.Fatal(err)
	}
	q := &fakeStarter{}
	return &Activities{Store: st, GitHub: branchProvider{heads: heads}, Queue: q, TaskQueue: "frankie"}, q
}

// M15, D180: a merge into the primary asks for the project's release, which
// records the commit the merge made and the head of every other repository.
func TestRequestProjectReleaseOfAPrimaryMergeRecordsTheMembersHeads(t *testing.T) {
	a, q := twoRepoProject(t, map[string]string{"acme/mobile:main": "mobile-head"})
	if err := a.requestProjectRelease(t.Context(), primaryProject(t, a), mergedCommit{Repo: "acme/app", BaseBranch: "main", SHA: "m1"}); err != nil {
		t.Fatal(err)
	}
	want := ReleaseRequest{SHA: "m1", BaseBranch: "main", Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "m1"}, {Repo: "acme/mobile", SHA: "mobile-head"}}, ProjectID: primaryProject(t, a).ID.String()}
	if len(q.calls) != 1 || q.calls[0].id != "release/acme/app" || !reflect.DeepEqual(q.calls[0].arg, want) {
		t.Errorf("calls = %+v, want one request %+v", q.calls, want)
	}
}

// A change that touched only the member still releases the project: the
// primary's current head with the member's new commit.
func TestRequestProjectReleaseOfAMemberMergeRecordsThePrimarysHead(t *testing.T) {
	a, q := twoRepoProject(t, map[string]string{"acme/app:main": "app-head"})
	if err := a.requestProjectRelease(t.Context(), primaryProject(t, a), mergedCommit{Repo: "acme/mobile", BaseBranch: "develop", SHA: "m1"}); err != nil {
		t.Fatal(err)
	}
	want := ReleaseRequest{SHA: "app-head", BaseBranch: "main", Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "app-head"}, {Repo: "acme/mobile", SHA: "m1"}}, ProjectID: primaryProject(t, a).ID.String()}
	if len(q.calls) != 1 || q.calls[0].id != "release/acme/app" || !reflect.DeepEqual(q.calls[0].arg, want) {
		t.Errorf("calls = %+v, want one request %+v on the primary's workflow and base branch", q.calls, want)
	}
}

// A member whose base branch has no commit yet has none to record; a primary
// without one cannot be released.
func TestRequestProjectReleaseWithAnEmptyRepository(t *testing.T) {
	a, q := twoRepoProject(t, nil)
	if err := a.requestProjectRelease(t.Context(), primaryProject(t, a), mergedCommit{Repo: "acme/app", BaseBranch: "main", SHA: "m1"}); err != nil {
		t.Fatal(err)
	}
	want := ReleaseRequest{SHA: "m1", BaseBranch: "main", Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "m1"}}, ProjectID: primaryProject(t, a).ID.String()}
	if len(q.calls) != 1 || !reflect.DeepEqual(q.calls[0].arg, want) {
		t.Errorf("calls = %+v, want %+v", q.calls, want)
	}
	if err := a.requestProjectRelease(t.Context(), primaryProject(t, a), mergedCommit{Repo: "acme/mobile", BaseBranch: "main", SHA: "m2"}); err == nil {
		t.Error("a release of a project whose primary has no commit was requested")
	}
}

// An issue no project has (a repository a project was seeded for by name) is
// released by the commit of the merge alone, as before D180.
func TestRequestIssueReleaseWithoutAProject(t *testing.T) {
	st := storetest.New(t)
	q := &fakeStarter{}
	a := &Activities{Store: st, Queue: q, TaskQueue: "frankie"}
	issue := IssueRunInput{IssueID: "not-an-id", IssueKey: "gone-1", Repo: "acme/unlinked"}
	if err := a.requestIssueRelease(t.Context(), issue, mergedCommit{Repo: "acme/unlinked", BaseBranch: "main", SHA: "m1"}); err != nil {
		t.Fatal(err)
	}
	if want := (ReleaseRequest{SHA: "m1", BaseBranch: "main"}); len(q.calls) != 1 || q.calls[0].id != "release/acme/unlinked" || !reflect.DeepEqual(q.calls[0].arg, want) {
		t.Errorf("calls = %+v, want %+v", q.calls, want)
	}
	if err := a.requestProjectRelease(t.Context(), domain.Project{}); err != nil || len(q.calls) != 1 {
		t.Errorf("no merge: %v, %d calls; want none more", err, len(q.calls))
	}
}

// primaryProject is the project acme/app is the primary of.
// D199: a change request a person merged by hand asks for the project's release
// when an issue waits for its release, as a merge from the queue does; with
// nobody waiting nothing is asked, so hand merges do not deploy on their own.
func TestRequestReleaseAfterHandMerge(t *testing.T) {
	a, q := twoRepoProject(t, map[string]string{"acme/app:main": "app-head", "acme/mobile:main": "mobile-head"})
	project := primaryProject(t, a)
	mk := func(title string, blockedBy ...domain.Issue) domain.Issue {
		w := store.WrittenIssue{NewIssue: store.NewIssue{ProjectID: project.ID, Type: domain.IssueTask, Title: title, Status: domain.IssueDraft, CreatedBy: "t", SourceRef: title},
			BlockModes: map[uuid.UUID]domain.DependencyMode{}}
		for _, b := range blockedBy {
			w.BlockedBy = append(w.BlockedBy, b.ID)
			w.BlockModes[b.ID] = domain.DependencyReleased
		}
		is, _, err := a.Store.RecordWrittenIssue(t.Context(), w)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	blocker := mk("proto")
	cr := domain.ChangeRequest{Repo: "acme/mobile", Number: 3}

	if err := a.RequestReleaseAfterHandMerge(t.Context(), cr, blocker); err != nil || len(q.calls) != 0 {
		t.Fatalf("with nobody waiting: %v, calls %+v; want none", err, q.calls)
	}
	dependent := mk("api", blocker)
	if err := a.RequestReleaseAfterHandMerge(t.Context(), cr, blocker); err != nil {
		t.Fatal(err)
	}
	want := ReleaseRequest{SHA: "app-head", BaseBranch: "main", ProjectID: project.ID.String(),
		Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "app-head"}, {Repo: "acme/mobile", SHA: "mobile-head"}}}
	if len(q.calls) != 1 || !reflect.DeepEqual(q.calls[0].arg, want) {
		t.Fatalf("calls = %+v, want the project's release %+v", q.calls, want)
	}
	// Once the dependent has merged too, nobody waits any more.
	q.calls = nil
	for _, to := range []domain.IssueStatus{domain.IssueReady, domain.IssueRunning, domain.IssueQueued, domain.IssueMerged} {
		from := map[domain.IssueStatus]domain.IssueStatus{domain.IssueReady: domain.IssueDraft, domain.IssueRunning: domain.IssueReady,
			domain.IssueQueued: domain.IssueRunning, domain.IssueMerged: domain.IssueQueued}[to]
		if _, err := a.Store.TransitionIssue(t.Context(), dependent.ID, from, to); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.RequestReleaseAfterHandMerge(t.Context(), cr, blocker); err != nil || len(q.calls) != 0 {
		t.Fatalf("after the dependent merged: %v, calls %+v; want none", err, q.calls)
	}
}

func primaryProject(t *testing.T, a *Activities) domain.Project {
	t.Helper()
	p, err := a.Store.ProjectForPrimaryRepo(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return p
}
