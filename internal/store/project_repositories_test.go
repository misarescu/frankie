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
	p, err := s.GetProject(ctx, *primary.ProjectID)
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
// primary whatever the order; a repository belongs to one project.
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
		{"linked to another project", mustProject(t, s).ID, f.mobile, "ana", ErrRepositoryLinked},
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

// D172: ProjectForRepo finds the project of a repository however it is
// linked, so a second repository resolves to the project that does not carry
// its name; a project named after a repository with no repository row still
// resolves by name.
func TestProjectForRepo(t *testing.T) {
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

	tests := []struct {
		name    string
		repo    string
		want    uuid.UUID
		wantErr error
	}{
		{"the primary", "acme/app", f.project.ID, nil},
		{"a second repository", "acme/mobile", f.project.ID, nil},
		{"any case", "ACME/Mobile", f.project.ID, nil},
		{"spaces", " acme/mobile ", f.project.ID, nil},
		{"a project named after it", "acme/legacy", legacy.ID, nil},
		{"registered but not linked", "acme/web", uuid.Nil, ErrNotFound},
		{"unknown", "acme/nope", uuid.Nil, ErrNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := s.ProjectForRepo(ctx, tc.repo)
			if !errors.Is(err, tc.wantErr) || p.ID != tc.want {
				t.Errorf("ProjectForRepo(%q) = %v, %v; want %v, %v", tc.repo, p.ID, err, tc.want, tc.wantErr)
			}
		})
	}
}
