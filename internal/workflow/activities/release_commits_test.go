package activities

import (
	"reflect"
	"testing"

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
func primaryProject(t *testing.T, a *Activities) domain.Project {
	t.Helper()
	p, err := a.Store.ProjectForPrimaryRepo(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return p
}
