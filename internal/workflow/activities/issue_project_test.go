package activities

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// issueProjectID is the project the issue of the input belongs to.
func issueProjectID(t *testing.T, a *Activities, in IssueRunInput) uuid.UUID {
	t.Helper()
	p, err := a.issueProject(t.Context(), in.IssueID, in.IssueKey)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// sharedProjects is acme/shared, linked as a member by two projects (acme/app's
// and acme/gateway's), each with an issue.
type sharedProjects struct {
	a                 *Activities
	q                 *fakeStarter
	app, gateway      domain.Project
	appIssue, gwIssue domain.Issue
}

func newSharedProjects(t *testing.T) sharedProjects {
	t.Helper()
	a, q := twoRepoProject(t, map[string]string{"acme/app:main": "app-head", "acme/mobile:main": "mobile-head", "acme/gateway:main": "gw-head"})
	ctx := t.Context()
	app := primaryProject(t, a)
	conns, err := a.Store.ListGitConnections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gwRepo, err := a.Store.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conns[0].ID, FullName: "acme/gateway", ProjectKeyPrefix: "gw"})
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := a.Store.GetProject(ctx, gwRepo.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// acme/mobile is a member of the app project already; the gateway takes it too.
	mobile, err := a.Store.GetRepositoryByFullName(ctx, "acme/mobile")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.LinkRepositoryToProject(ctx, gateway.ID, mobile.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	issue := func(p domain.Project) domain.Issue {
		is, err := a.Store.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	return sharedProjects{a: a, q: q, app: app, gateway: gateway, appIssue: issue(app), gwIssue: issue(gateway)}
}

func (s sharedProjects) input(is domain.Issue) IssueRunInput {
	return IssueRunInput{IssueID: is.ID.String(), IssueKey: is.Key}
}

// D190: an issue's project is found by its ID, else by its key, and an unknown
// issue is not found.
func TestIssueProject(t *testing.T) {
	s := newSharedProjects(t)
	ctx := t.Context()
	for name, in := range map[string]IssueRunInput{
		"by id":  {IssueID: s.gwIssue.ID.String(), IssueKey: "ignored-1"},
		"by key": {IssueKey: s.gwIssue.Key},
	} {
		p, err := s.a.issueProject(ctx, in.IssueID, in.IssueKey)
		if err != nil || p.ID != s.gateway.ID {
			t.Errorf("%s: project = %v, %v; want the gateway's", name, p.ID, err)
		}
	}
	if _, err := s.a.issueProject(ctx, "", "nope-9"); err == nil {
		t.Error("an unknown issue has a project")
	}
}

// D190: a merge into a repository that two projects link asks for the release of
// the merged issue's project, whichever project has the repository as its primary.
func TestRequestIssueReleaseGoesToTheIssuesProject(t *testing.T) {
	s := newSharedProjects(t)
	merged := mergedCommit{Repo: "acme/mobile", BaseBranch: "main", SHA: "m1"}

	if err := s.a.requestIssueRelease(t.Context(), s.input(s.appIssue), merged); err != nil {
		t.Fatal(err)
	}
	want := ReleaseRequest{SHA: "app-head", BaseBranch: "main", ProjectID: s.app.ID.String(),
		Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "app-head"}, {Repo: "acme/mobile", SHA: "m1"}}}
	if len(s.q.calls) != 1 || s.q.calls[0].id != "release/acme/app" || !reflect.DeepEqual(s.q.calls[0].arg, want) {
		t.Fatalf("an app issue merged in the shared repository: %+v, want %+v on release/acme/app", s.q.calls, want)
	}

	// The gateway project has acme/gateway and acme/mobile; the same merge for
	// its issue releases the gateway, recording the heads of its repositories.
	if err := s.a.requestIssueRelease(t.Context(), s.input(s.gwIssue), merged); err != nil {
		t.Fatal(err)
	}
	want = ReleaseRequest{SHA: "gw-head", BaseBranch: "main", ProjectID: s.gateway.ID.String(),
		Commits: []domain.ReleaseCommit{{Repo: "acme/gateway", SHA: "gw-head"}, {Repo: "acme/mobile", SHA: "m1"}}}
	if len(s.q.calls) != 2 || s.q.calls[1].id != "release/acme/gateway" || !reflect.DeepEqual(s.q.calls[1].arg, want) {
		t.Errorf("a gateway issue merged in the shared repository: %+v, want %+v on release/acme/gateway", s.q.calls[1:], want)
	}
}

// D190: a release request names its project, which PrepareRelease uses even when
// the repository it was asked on is the primary of another; one without a
// project is of the project the repository is the primary of.
func TestReleaseProject(t *testing.T) {
	s := newSharedProjects(t)
	ctx := t.Context()
	got, err := s.a.releaseProject(ctx, PrepareReleaseRequest{Repo: "acme/app", ProjectID: s.gateway.ID.String()})
	if err != nil || got.ID != s.gateway.ID {
		t.Errorf("a request that names the gateway = %v, %v", got.ID, err)
	}
	if got, err = s.a.releaseProject(ctx, PrepareReleaseRequest{Repo: "acme/app"}); err != nil || got.ID != s.app.ID {
		t.Errorf("a request from before = %v, %v; want the project acme/app is the primary of", got.ID, err)
	}
	if _, err = s.a.releaseProject(ctx, PrepareReleaseRequest{Repo: "acme/mobile"}); err == nil {
		t.Error("a request on a repository that is the primary of no project and names none has a project")
	}
}

// D190: a verification takes its project from its release, else its issue, else
// the project the repository is the primary of, else has none.
func TestVerifyProject(t *testing.T) {
	s := newSharedProjects(t)
	ctx := t.Context()
	rel, _, err := s.a.Store.CreateRelease(ctx, store.NewRelease{ProjectID: s.gateway.ID, Repo: "acme/gateway", SHA: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		req   VerifyRequest
		want  uuid.UUID
		found bool
	}{
		{"a release's stage", VerifyRequest{ReleaseID: rel.ID.String(), Repo: "acme/app"}, s.gateway.ID, true},
		{"a preview of an issue's run", VerifyRequest{IssueKey: s.gwIssue.Key, Repo: "acme/app"}, s.gateway.ID, true},
		{"a change request no run opened, in a primary", VerifyRequest{IssueKey: "pr-12", Repo: "acme/app"}, s.app.ID, true},
		{"a change request no run opened, in a member", VerifyRequest{IssueKey: "pr-12", Repo: "acme/mobile"}, uuid.Nil, false},
		{"a release that is gone", VerifyRequest{ReleaseID: uuid.NewString(), Repo: "acme/app"}, s.app.ID, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, found, err := s.a.verifyProject(ctx, tc.req)
			if err != nil || found != tc.found || p.ID != tc.want {
				t.Errorf("verifyProject = %v, %v, %v; want %v, %v", p.ID, found, err, tc.want, tc.found)
			}
		})
	}
}
