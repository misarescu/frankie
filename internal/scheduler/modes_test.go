package scheduler

import (
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// split is Mihai's case (D191): a story split per repository into the Protobuf
// change, the API and the gateway configuration, in a project of three repositories.
type split struct {
	s                   *store.Store
	project             domain.Project
	story               domain.Issue
	proto, api, gateway domain.Issue
	sch                 *Scheduler
	starter             *fakeStarter
}

func newSplit(t *testing.T, apiRepoOfGateway string) *split {
	t.Helper()
	s := storetest.New(t)
	ctx := t.Context()
	conn, err := s.CreateGitConnection(ctx, store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	primary, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "o/api", ProjectKeyPrefix: "or"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.GetProject(ctx, primary.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var repos []activities.RepoRef
	repos = append(repos, activities.RepoRef{FullName: "o/api", BaseBranch: "main", Primary: true})
	for i, name := range []string{"o/gateway", "o/proto"} {
		r, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: name, ProjectName: name, ProjectKeyPrefix: []string{"gw", "pb"}[i]})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.LinkRepositoryToProject(ctx, p.ID, r.ID, "ana"); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, activities.RepoRef{FullName: name, BaseBranch: "main"})
	}
	story, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueStory, Title: "story", Status: domain.IssueDraft, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	sub := func(title, repo string) domain.Issue {
		is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, ParentID: &story.ID, Type: domain.IssueTask, Title: title,
			Spec: "Repo: " + repo, Status: domain.IssueReady, CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	f := &split{s: s, project: p, story: story, proto: sub("proto", "o/proto"), api: sub("api", "o/api"), gateway: sub("gateway", apiRepoOfGateway)}
	f.starter = &fakeStarter{s: s}
	f.sch = &Scheduler{Store: s, Starter: f.starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/api", BaseBranch: "main", Repos: repos}},
		Limit: 10, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return f
}

// edge makes to wait for from the way mode says.
func (f *split) edge(t *testing.T, to, from domain.Issue, mode domain.DependencyMode) {
	t.Helper()
	if err := f.s.AddIssueDependency(t.Context(), to.ID, from.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Pool().Exec(t.Context(), `UPDATE issue_dependencies SET mode = $1 WHERE issue_id = $2 AND depends_on_id = $3`, string(mode), to.ID, from.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *split) pass(t *testing.T) []string {
	t.Helper()
	before := len(f.starter.started)
	if _, err := f.s.RequestIssueStart(t.Context(), []uuid.UUID{f.story.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := f.sch.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f.starter.started[before:]
}

func (f *split) input(key string) activities.IssueRunInput {
	for _, in := range f.starter.inputs {
		if in.IssueKey == key {
			return in
		}
	}
	return activities.IssueRunInput{}
}

// merge records issue is as merged by a change request in repo that made sha.
func (f *split) merge(t *testing.T, is domain.Issue, repo, sha string) {
	t.Helper()
	ctx := t.Context()
	run, err := f.s.GetActiveRunForIssue(ctx, is.ID)
	if err != nil {
		t.Fatal(err)
	}
	cr, err := f.s.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: repo, Number: 1,
		ProviderRef: "https://github.com/" + repo + "/pull/1", Branch: "agent/x", HeadSHA: "h" + sha})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, f.s, is)
	if _, err := f.s.Pool().Exec(ctx, `UPDATE change_requests SET status = 'merged', merge_sha = $1 WHERE id = $2`, sha, cr.ID); err != nil {
		t.Fatal(err)
	}
}

// D191, D199: the sub-issues joined by `together` edges start at once, neither
// waiting for the other to merge, each as a single-repository run in its own
// repository that knows its partners and where it merges in the project's order.
func TestSchedulerStartsTogetherMembersAtOnce(t *testing.T) {
	f := newSplit(t, "o/gateway")
	f.edge(t, f.gateway, f.api, domain.DependencyTogether)

	started := f.pass(t)
	for _, is := range []domain.Issue{f.api, f.gateway, f.proto} {
		if !slices.Contains(started, is.Key) {
			t.Fatalf("started %v, want %s too: nothing it waits for", started, is.Key)
		}
	}
	api, gw := f.input(f.api.Key), f.input(f.gateway.Key)
	if api.Joint == nil || gw.Joint == nil {
		t.Fatalf("joint: api %+v, gateway %+v; want both in a change set", api.Joint, gw.Joint)
	}
	if want := []string{f.api.ID.String(), f.gateway.ID.String()}; !slices.Equal(api.Joint.Members, want) || !slices.Equal(gw.Joint.Members, want) {
		t.Errorf("members = %v and %v, want the API then the gateway for both", api.Joint.Members, gw.Joint.Members)
	}
	if api.Joint.StoryID != f.story.ID.String() || api.Joint.Position >= gw.Joint.Position {
		t.Errorf("story %q, positions %d and %d; want the story's, the API's first", api.Joint.StoryID, api.Joint.Position, gw.Joint.Position)
	}
	if want := []activities.JointPartner{{Key: f.gateway.Key, Repo: "o/gateway"}}; !slices.Equal(api.Joint.Partners, want) {
		t.Errorf("the API's partners = %+v, want %+v", api.Joint.Partners, want)
	}
	if api.Repo != "o/api" || gw.Repo != "o/gateway" || api.Repos != nil || gw.Repos != nil {
		t.Errorf("runs: api in %s %v, gateway in %s %v; want single-repository runs each in its own", api.Repo, api.Repos, gw.Repo, gw.Repos)
	}
	if got := f.input(f.proto.Key); got.Joint != nil {
		t.Errorf("an issue with no partner is in a change set: %+v", got.Joint)
	}
}

// D191, D199, the mixed case: the Protobuf change is released first, then the API
// and the gateway configuration merge as one change set. The API waits for the
// release and is told what the protobuf came out as; the gateway, which waits
// for nothing, starts with the Protobuf change.
func TestSchedulerStartsAnIssueOnceWhatItWaitsForIsReleased(t *testing.T) {
	f := newSplit(t, "o/gateway")
	f.edge(t, f.api, f.proto, domain.DependencyReleased)
	f.edge(t, f.gateway, f.api, domain.DependencyTogether)

	started := f.pass(t)
	if slices.Contains(started, f.api.Key) || !slices.Contains(started, f.proto.Key) || !slices.Contains(started, f.gateway.Key) {
		t.Fatalf("started %v, want the Protobuf change and the gateway, not the API", started)
	}

	// Merged is not released: the repository has a stage a release is to deploy.
	f.merge(t, f.proto, "o/proto", "m1")
	if got := f.pass(t); len(got) != 0 {
		t.Fatalf("started %v after the merge alone, want nothing: the API waits for the release", got)
	}

	// Released: a succeeded release carried it, and gave the repository a version.
	if _, err := f.s.Pool().Exec(t.Context(), `UPDATE issues SET status = 'released' WHERE id = $1`, f.proto.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.pass(t); !slices.Equal(got, []string{f.api.Key}) {
		t.Fatalf("started %v once released, want the API", got)
	}
	api := f.input(f.api.Key)
	if want := []activities.ReleasedInput{{Key: f.proto.Key, Title: "proto", Repo: "o/proto", SHA: "m1"}}; !slices.Equal(api.Released, want) {
		t.Errorf("released = %+v, want %+v", api.Released, want)
	}
	if api.Joint == nil || len(api.Joint.Members) != 2 {
		t.Errorf("the API is a member of a change set with the gateway: %+v", api.Joint)
	}
}

// D199: a repository that declares no stage has nothing for a release to deploy,
// so its merged change counts as released.
func TestSchedulerTakesTheMergeOfAStagelessRepositoryAsItsRelease(t *testing.T) {
	f := newSplit(t, "o/gateway")
	f.edge(t, f.api, f.proto, domain.DependencyReleased)

	f.pass(t)
	f.merge(t, f.proto, "o/proto", "m1")
	if got := f.pass(t); len(got) != 0 {
		t.Fatalf("started %v, want nothing before it is known no release is needed", got)
	}
	if _, err := f.s.MarkReleaseNotNeeded(t.Context(), f.project.ID, []string{"o/proto"}); err != nil {
		t.Fatal(err)
	}
	if got := f.pass(t); !slices.Equal(got, []string{f.api.Key}) {
		t.Fatalf("started %v, want the API once its merge needs no release", got)
	}
}

// Two members in one repository cannot hold their queue's head together: the
// issue fails at its start with the reason, and nothing starts it.
func TestSchedulerFailsAMemberOfAChangeSetThatSharesARepository(t *testing.T) {
	f := newSplit(t, "o/api")
	f.edge(t, f.gateway, f.api, domain.DependencyTogether)

	for _, key := range f.pass(t) {
		if key == f.api.Key || key == f.gateway.Key {
			t.Fatalf("%s started: its change set has two members in o/api", key)
		}
	}
	for _, is := range []domain.Issue{f.api, f.gateway} {
		got, err := f.s.GetIssue(t.Context(), is.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != domain.IssueFailed || !strings.Contains(got.SpecFeedback, "o/api") {
			t.Errorf("%s = %s, reason %q; want failed, naming o/api", is.Key, got.Status, got.SpecFeedback)
		}
	}
}
