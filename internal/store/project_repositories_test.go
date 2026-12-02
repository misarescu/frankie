package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// twoRepoProject registers a GitHub connection, a project whose primary is
// acme/app, and two more registered repositories that no project has.
type twoRepoProject struct {
	project domain.Project
	primary uuid.UUID
	web     uuid.UUID
	mobile  uuid.UUID
}

func newTwoRepoProject(t *testing.T, s *Store) twoRepoProject {
	t.Helper()
	ctx := t.Context()
	conn, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatalf("CreateGitConnection: %v", err)
	}
	primary, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatalf("CreateRepositoryWithProject: %v", err)
	}
	other := func(name, prefix string) uuid.UUID {
		// A repository registered under a project of its own, then freed by
		// deleting that project's link, is how an unlinked one exists.
		d, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: name, ProjectName: "scratch-" + prefix, ProjectKeyPrefix: prefix})
		if err != nil {
			t.Fatalf("CreateRepositoryWithProject(%s): %v", name, err)
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM project_repositories WHERE repository_id = $1`, d.ID); err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	p, err := s.GetProject(ctx, primary.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return twoRepoProject{project: p, primary: primary.ID, web: other("acme/web", "web"), mobile: other("acme/mobile", "mob")}
}

func repoNamesOf(in []ProjectRepo) []string {
	out := make([]string, len(in))
	for i, r := range in {
		out[i] = r.FullName
	}
	return out
}

// D172: linking appends a non-primary repository last; the primary stays the
// primary whatever the order; a project links a repository once.
func TestLinkRepositoryToProject(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()

	got, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana")
	if err != nil {
		t.Fatalf("link mobile: %v", err)
	}
	if got, want := repoNamesOf(got), []string{"acme/app", "acme/mobile"}; !slices.Equal(got, want) {
		t.Fatalf("after linking mobile: %v, want %v", got, want)
	}
	if !got[0].Primary || got[1].Primary || got[0].Position != 0 || got[1].Position != 1 {
		t.Errorf("primary and positions = %+v", got)
	}
	got, err = s.LinkRepositoryToProject(ctx, f.project.ID, f.web, "ana")
	if err != nil || got[2].FullName != "acme/web" || got[2].Position != 2 || got[2].Primary {
		t.Fatalf("link web = %+v, %v; want it last, not primary", got, err)
	}

	tests := []struct {
		name string
		proj uuid.UUID
		repo uuid.UUID
		by   string
		want error
	}{
		{"already linked here", f.project.ID, f.mobile, "ana", ErrRepositoryLinked},
		{"unknown repository", f.project.ID, uuid.New(), "ana", ErrNotFound},
		{"unknown project", uuid.New(), f.mobile, "ana", ErrNotFound},
		{"nobody", f.project.ID, f.mobile, " ", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.LinkRepositoryToProject(ctx, tc.proj, tc.repo, tc.by)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}

	changes, err := s.ListProjectSettingChanges(ctx, f.project.ID)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes = %+v, %v; want the two links", changes, err)
	}
	if c := changes[len(changes)-1]; c.Setting != SettingRepositoryLinked || c.NewValue != "acme/mobile" || c.ChangedBy != "ana" {
		t.Errorf("first change = %+v", c)
	}
}

// D172: the primary and the last repository cannot be unlinked; the rest keep
// their order, renumbered from 0; each unlink is recorded.
func TestUnlinkRepositoryFromProject(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()

	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.primary, "ana"); !errors.Is(err, ErrLastRepository) && !errors.Is(err, ErrPrimaryRepository) {
		t.Fatalf("unlinking the only repository = %v, want a refusal", err)
	}
	for _, id := range []uuid.UUID{f.mobile, f.web} {
		if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, id, "ana"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.primary, "ana"); !errors.Is(err, ErrPrimaryRepository) {
		t.Errorf("unlinking the primary = %v, want ErrPrimaryRepository", err)
	}
	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, uuid.New(), "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unlinking a repository the project does not have = %v, want ErrNotFound", err)
	}
	if _, err := s.UnlinkRepositoryFromProject(ctx, mustProject(t, s).ID, f.mobile, "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unlinking through another project = %v, want ErrNotFound", err)
	}

	got, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.mobile, "bo")
	if err != nil {
		t.Fatalf("unlink mobile: %v", err)
	}
	if names := repoNamesOf(got); !slices.Equal(names, []string{"acme/app", "acme/web"}) || got[1].Position != 1 {
		t.Errorf("after unlinking mobile: %+v", got)
	}
	// A freed repository can be linked again.
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "bo"); err != nil {
		t.Errorf("relinking the freed repository: %v", err)
	}
	changes, _ := s.ListProjectSettingChanges(ctx, f.project.ID)
	var unlinked []string
	for _, c := range changes {
		if c.Setting == SettingRepositoryUnlinked {
			unlinked = append(unlinked, c.OldValue+"|"+c.ChangedBy)
		}
	}
	if !slices.Equal(unlinked, []string{"acme/mobile|bo"}) {
		t.Errorf("unlink changes = %v", unlinked)
	}
}

// D172: the order is the caller's list, applied at once; a list that misses,
// repeats or invents a repository changes nothing; the primary may be moved.
func TestReorderProjectRepositories(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	for _, id := range []uuid.UUID{f.mobile, f.web} {
		if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, id, "ana"); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name    string
		ids     []uuid.UUID
		want    []string
		wantErr error
	}{
		{"a primary that is not first", []uuid.UUID{f.web, f.primary, f.mobile}, []string{"acme/web", "acme/app", "acme/mobile"}, nil},
		{"the same order", []uuid.UUID{f.web, f.primary, f.mobile}, []string{"acme/web", "acme/app", "acme/mobile"}, nil},
		{"one missing", []uuid.UUID{f.web, f.primary}, nil, ErrBadOrder},
		{"one repeated", []uuid.UUID{f.web, f.web, f.primary}, nil, ErrBadOrder},
		{"one invented", []uuid.UUID{f.web, f.primary, uuid.New()}, nil, ErrBadOrder},
		{"empty", nil, nil, ErrBadOrder},
		{"back", []uuid.UUID{f.primary, f.mobile, f.web}, []string{"acme/app", "acme/mobile", "acme/web"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ReorderProjectRepositories(ctx, f.project.ID, tc.ids, "ana")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			if !slices.Equal(repoNamesOf(got), tc.want) {
				t.Errorf("order = %v, want %v", repoNamesOf(got), tc.want)
			}
			for i, r := range got {
				if r.Position != i || r.Primary != (r.RepositoryID == f.primary) {
					t.Errorf("repo %d = %+v", i, r)
				}
			}
		})
	}

	// Refused orders left the order alone, and only the two real changes are recorded.
	stored, _ := s.ListProjectRepos(ctx, f.project.ID)
	if !slices.Equal(repoNamesOf(stored), []string{"acme/app", "acme/mobile", "acme/web"}) {
		t.Errorf("stored order = %v", repoNamesOf(stored))
	}
	changes, _ := s.ListProjectSettingChanges(ctx, f.project.ID)
	var orders int
	for _, c := range changes {
		if c.Setting == SettingRepositoryOrder {
			orders++
		}
	}
	if orders != 2 {
		t.Errorf("recorded %d order changes, want 2 (the same order records nothing)", orders)
	}
	if _, err := s.ReorderProjectRepositories(ctx, uuid.New(), nil, "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("reordering an unknown project = %v, want ErrNotFound", err)
	}
}

// D190: a project that has no repository cannot take as its primary one that is
// another project's primary, but takes the same repository as a member.
func TestProjectForPrimaryRepo(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.CreateProject(ctx, "acme/legacy", "leg")
	if err != nil {
		t.Fatal(err)
	}
	// acme/mobile is a member of two projects now; acme/app is still the primary of one.
	other := newProjectWithRepo(t, s, f, "acme/lib", "lib")
	if _, err := s.LinkRepositoryToProject(ctx, other.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		repo    string
		want    uuid.UUID
		wantErr error
	}{
		{"the primary", "acme/app", f.project.ID, nil},
		{"any case", "ACME/App", f.project.ID, nil},
		{"spaces", " acme/app ", f.project.ID, nil},
		{"a member of two projects is the primary of neither", "acme/mobile", uuid.Nil, ErrNotFound},
		{"a project named after it", "acme/legacy", legacy.ID, nil},
		{"registered but not linked", "acme/web", uuid.Nil, ErrNotFound},
		{"unknown", "acme/nope", uuid.Nil, ErrNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := s.ProjectForPrimaryRepo(ctx, tc.repo)
			if !errors.Is(err, tc.wantErr) || p.ID != tc.want {
				t.Errorf("ProjectForPrimaryRepo(%q) = %v, %v; want %v, %v", tc.repo, p.ID, err, tc.want, tc.wantErr)
			}
		})
	}
}

// newProjectWithRepo registers a repository under a project of its own, which
// makes it that project's primary, and returns the project.
func newProjectWithRepo(t *testing.T, s *Store, f twoRepoProject, fullName, prefix string) domain.Project {
	t.Helper()
	conns, err := s.ListGitConnections(t.Context())
	if err != nil || len(conns) == 0 {
		t.Fatalf("no connection: %v", err)
	}
	d, err := s.CreateRepositoryWithProject(t.Context(), NewRepository{ConnectionID: conns[0].ID, FullName: fullName, ProjectKeyPrefix: prefix})
	if err != nil {
		t.Fatalf("CreateRepositoryWithProject(%s): %v", fullName, err)
	}
	p, err := s.GetProject(t.Context(), d.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// D190: a repository belongs to several projects: the primary of at most one,
// a member of the others, each with its own order; unlinking it from one leaves
// the others; ProjectsForRepo lists them all.
func TestRepositoryInSeveralProjects(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	other := newProjectWithRepo(t, s, f, "acme/gateway", "gw")

	// acme/mobile is a member of both projects; each project orders it for itself.
	for _, id := range []uuid.UUID{f.project.ID, other.ID} {
		if _, err := s.LinkRepositoryToProject(ctx, id, f.mobile, "ana"); err != nil {
			t.Fatalf("link mobile to %s: %v", id, err)
		}
	}
	got, err := s.ListProjectRepos(ctx, other.ID)
	if err != nil || repoNamesOf(got)[0] != "acme/gateway" || repoNamesOf(got)[1] != "acme/mobile" || !got[0].Primary || got[1].Primary {
		t.Fatalf("the other project = %+v, %v; want its own primary then mobile as a member", got, err)
	}
	if _, err := s.LinkRepositoryToProject(ctx, other.ID, f.mobile, "ana"); !errors.Is(err, ErrRepositoryLinked) {
		t.Errorf("linking mobile twice to one project = %v, want ErrRepositoryLinked", err)
	}

	// acme/app is the primary of its project: another project takes it as a
	// member, never as its primary.
	if _, err := s.LinkRepositoryToProject(ctx, other.ID, f.primary, "ana"); err != nil {
		t.Fatalf("link a primary of another project as a member: %v", err)
	}
	empty := mustProject(t, s)
	if _, err := s.LinkRepositoryToProject(ctx, empty.ID, f.primary, "ana"); !errors.Is(err, ErrPrimaryElsewhere) {
		t.Errorf("a project with no repository taking another's primary = %v, want ErrPrimaryElsewhere", err)
	}
	if got, err := s.LinkRepositoryToProject(ctx, empty.ID, f.web, "ana"); err != nil || len(got) != 1 || !got[0].Primary {
		t.Errorf("a project with no repository takes a free one as its primary: %+v, %v", got, err)
	}

	projects, err := s.ProjectsForRepo(ctx, "ACME/app")
	if err != nil || len(projects) != 2 || projects[0].ID != f.project.ID && projects[1].ID != f.project.ID {
		t.Fatalf("ProjectsForRepo(acme/app) = %+v, %v; want its two projects", projects, err)
	}
	if projects, err = s.ProjectsForRepo(ctx, "acme/nope"); err != nil || len(projects) != 0 {
		t.Errorf("ProjectsForRepo(unknown) = %+v, %v; want none", projects, err)
	}

	// Unlinking it from one project leaves the other.
	if _, err := s.UnlinkRepositoryFromProject(ctx, f.project.ID, f.mobile, "ana"); err != nil {
		t.Fatal(err)
	}
	if projects, err = s.ProjectsForRepo(ctx, "acme/mobile"); err != nil || len(projects) != 1 || projects[0].ID != other.ID {
		t.Errorf("after unlinking from the first project, mobile is in %+v, %v; want only the other", projects, err)
	}

	// The repositories list shows every project of a repository once.
	listed, err := s.ListRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, d := range listed {
		seen[d.FullName]++
		if d.FullName == "acme/app" && len(d.Projects) != 2 {
			t.Errorf("acme/app lists %d projects, want 2: %+v", len(d.Projects), d.Projects)
		}
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s listed %d times, want once", name, n)
		}
	}
}

// D190: the database refuses a repository that is the primary of two projects,
// whichever way it got there.
func TestRepositoryPrimaryOfOneProject(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	other := mustProject(t, s)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO project_repositories (project_id, repository_id, is_primary, position) VALUES ($1, $2, true, 0)`, other.ID, f.primary)
	if err == nil {
		t.Error("a second primary link of one repository was stored")
	}
}

// D190: deleting a repository that is a member of several projects unlinks it
// from all of them; the one it is the primary of keeps its other repositories
// only when the primary is not deleted.
func TestDeleteRepositoryInSeveralProjects(t *testing.T) {
	s := newTestStore(t)
	f := newTwoRepoProject(t, s)
	ctx := t.Context()
	other := newProjectWithRepo(t, s, f, "acme/gateway", "gw")
	for _, id := range []uuid.UUID{f.project.ID, other.ID} {
		if _, err := s.LinkRepositoryToProject(ctx, id, f.mobile, "ana"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteRepository(ctx, f.mobile); err != nil {
		t.Fatalf("deleting a member of two projects: %v", err)
	}
	for _, id := range []uuid.UUID{f.project.ID, other.ID} {
		if got, err := s.ListProjectRepos(ctx, id); err != nil || len(got) != 1 {
			t.Errorf("project %s = %+v, %v; want only its primary", id, got, err)
		}
	}
	// The gateway is the primary of its project, and a member of acme/app's.
	if _, err := s.LinkRepositoryToProject(ctx, f.project.ID, mustRepoID(t, s, "acme/gateway"), "ana"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRepository(ctx, mustRepoID(t, s, "acme/gateway")); err != nil {
		t.Errorf("deleting the only repository of a project that has no history: %v", err)
	}
	if got, err := s.ListProjectRepos(ctx, f.project.ID); err != nil || len(got) != 1 || got[0].FullName != "acme/app" {
		t.Errorf("acme/app's project after the member was deleted = %+v, %v", got, err)
	}
}

func mustRepoID(t *testing.T, s *Store, fullName string) uuid.UUID {
	t.Helper()
	r, err := s.GetRepositoryByFullName(t.Context(), fullName)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}
