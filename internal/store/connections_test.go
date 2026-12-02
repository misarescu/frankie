package store

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func TestGitConnectionCRUD(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)

	appID := int64(12345)
	instID := int64(67890)
	ghApp, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name:                "GitHub App",
		Provider:            domain.GitProviderGitHub,
		AuthType:            domain.AuthTypeGitHubApp,
		BaseURL:             "https://github.com",
		AppID:               &appID,
		InstallationID:      &instID,
		EncryptedCredential: []byte("enc-pem-v1"),
		CredentialHint:      "App 12345",
		CreatedBy:           "user:admin",
	})
	if err != nil {
		t.Fatalf("CreateGitConnection(app): %v", err)
	}
	if ghApp.Provider != domain.GitProviderGitHub || ghApp.AuthType != domain.AuthTypeGitHubApp {
		t.Fatalf("unexpected provider/auth: %+v", ghApp)
	}

	gl, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name:                "GitLab Cloud",
		Provider:            domain.GitProviderGitLab,
		AuthType:            domain.AuthTypeToken,
		BaseURL:             "https://gitlab.com/",
		EncryptedCredential: []byte("enc-gl-v1"),
		CredentialHint:      "glpa...1234",
		CreatedBy:           "user:admin",
	})
	if err != nil {
		t.Fatalf("CreateGitConnection(gitlab): %v", err)
	}
	if gl.BaseURL != "https://gitlab.com" {
		t.Fatalf("BaseURL = %q, want trailing slash trimmed", gl.BaseURL)
	}

	// Duplicate name fails with ErrConflict.
	if _, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name:                "GitLab Cloud",
		Provider:            domain.GitProviderGitLab,
		AuthType:            domain.AuthTypeToken,
		EncryptedCredential: []byte("x"),
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name err = %v, want ErrConflict", err)
	}

	list, err := s.ListGitConnections(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListGitConnections = %d, %v; want 2", len(list), err)
	}

	// Update without credential preserves existing encrypted bytes and hint.
	updated, err := s.UpdateGitConnection(ctx, UpdateGitConnectionParams{
		ID:      gl.ID,
		Name:    "GitLab Production",
		BaseURL: "https://gitlab.example.com",
	})
	if err != nil {
		t.Fatalf("UpdateGitConnection(meta): %v", err)
	}
	if updated.Name != "GitLab Production" || updated.BaseURL != "https://gitlab.example.com" {
		t.Fatalf("unexpected updated metadata: %+v", updated)
	}
	if !bytes.Equal(updated.EncryptedCredential, []byte("enc-gl-v1")) || updated.CredentialHint != "glpa...1234" {
		t.Fatalf("credential changed unexpectedly: %q / %q", updated.EncryptedCredential, updated.CredentialHint)
	}

	// Update with new credential rotates both.
	rotated, err := s.UpdateGitConnection(ctx, UpdateGitConnectionParams{
		ID:                  gl.ID,
		Name:                "GitLab Production",
		BaseURL:             "https://gitlab.example.com",
		EncryptedCredential: []byte("enc-gl-v2"),
		CredentialHint:      "glpa...9999",
	})
	if err != nil {
		t.Fatalf("UpdateGitConnection(rotate): %v", err)
	}
	if !bytes.Equal(rotated.EncryptedCredential, []byte("enc-gl-v2")) || rotated.CredentialHint != "glpa...9999" {
		t.Fatalf("rotated credential mismatch: %q / %q", rotated.EncryptedCredential, rotated.CredentialHint)
	}

	// Delete succeeds when unused; second delete returns ErrNotFound.
	if err := s.DeleteGitConnection(ctx, ghApp.ID); err != nil {
		t.Fatalf("DeleteGitConnection: %v", err)
	}
	if err := s.DeleteGitConnection(ctx, ghApp.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v, want ErrNotFound", err)
	}
}

func TestRepositoryAndProjectLifecycle(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)

	conn, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name:                "Bitbucket Cloud",
		Provider:            domain.GitProviderBitbucket,
		AuthType:            domain.AuthTypeToken,
		Username:            "bot",
		EncryptedCredential: []byte("enc-bb"),
		CredentialHint:      "ATBB...abcd",
	})
	if err != nil {
		t.Fatalf("CreateGitConnection: %v", err)
	}

	repo, err := s.CreateRepositoryWithProject(ctx, NewRepository{
		ConnectionID:     conn.ID,
		FullName:         "acme/widgets",
		BaseBranch:       "main",
		ProjectKeyPrefix: "wdg",
	})
	if err != nil {
		t.Fatalf("CreateRepositoryWithProject: %v", err)
	}
	if repo.CloneURL != "https://bitbucket.org/acme/widgets.git" {
		t.Fatalf("CloneURL = %q, want bitbucket default", repo.CloneURL)
	}
	if len(repo.Projects) != 1 || repo.Projects[0].KeyPrefix != "wdg" {
		t.Fatalf("project link missing: %+v", repo)
	}

	// Connection cannot be deleted while repository exists.
	if err := s.DeleteGitConnection(ctx, conn.ID); !errors.Is(err, ErrConnectionInUse) {
		t.Fatalf("DeleteGitConnection(in-use) = %v, want ErrConnectionInUse", err)
	}

	// Case-insensitive lookup by full name.
	found, err := s.GetRepositoryByFullName(ctx, "ACME/Widgets")
	if err != nil || found.ID != repo.ID {
		t.Fatalf("GetRepositoryByFullName = %+v, %v", found, err)
	}

	active, err := s.ListPrimaryProjectRepos(ctx)
	if err != nil || len(active) != 1 || active[0].Provider != domain.GitProviderBitbucket {
		t.Fatalf("ListPrimaryProjectRepos = %+v, %v", active, err)
	}

	// Update base branch.
	upd, err := s.UpdateRepository(ctx, UpdateRepositoryParams{
		ID:         repo.ID,
		BaseBranch: "develop",
	})
	if err != nil || upd.BaseBranch != "develop" {
		t.Fatalf("UpdateRepository = %+v, %v", upd, err)
	}

	// Deleting a repo whose project has no issues cleans up the empty project.
	projID := repo.Projects[0].ID
	if err := s.DeleteRepository(ctx, repo.ID); err != nil {
		t.Fatalf("DeleteRepository: %v", err)
	}
	if _, err := s.GetProject(ctx, projID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty project still exists after repo delete: err=%v", err)
	}

	// Now create a second repo, add an issue to its project, and delete the repo:
	// historical project stays in Postgres.
	repo2, err := s.CreateRepositoryWithProject(ctx, NewRepository{
		ConnectionID:     conn.ID,
		FullName:         "acme/history",
		BaseBranch:       "main",
		ProjectKeyPrefix: "hst",
	})
	if err != nil {
		t.Fatalf("CreateRepositoryWithProject(2): %v", err)
	}
	mustIssue(t, s, repo2.Projects[0].ID, domain.IssueReady)

	if err := s.DeleteRepository(ctx, repo2.ID); err != nil {
		t.Fatalf("DeleteRepository(2): %v", err)
	}
	if _, err := s.GetProject(ctx, repo2.Projects[0].ID); err != nil {
		t.Fatalf("project with issues should remain after repo delete: %v", err)
	}
	// Connection is now free to delete.
	if err := s.DeleteGitConnection(ctx, conn.ID); err != nil {
		t.Fatalf("DeleteGitConnection(after cleanup): %v", err)
	}
}

func TestSeedHelmReposOnce(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)

	// Simulate an existing pre-M11 project in Postgres.
	existing, err := s.CreateProject(ctx, "misarescu/frankie", "frk")
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	connSeed := NewGitConnection{
		Name:                "GitHub (migrated from Helm)",
		Provider:            domain.GitProviderGitHub,
		AuthType:            domain.AuthTypeToken,
		BaseURL:             "https://github.com",
		EncryptedCredential: []byte("enc-gh-token"),
		CredentialHint:      "ghp_...1234",
		CreatedBy:           "system:helm-seed",
	}
	repos := []HelmRepoSeed{
		{FullName: "misarescu/frankie", KeyPrefix: "frk", BaseBranch: "main"},
		{FullName: "misarescu/Goodreads-Clone", KeyPrefix: "grc", BaseBranch: "main"},
	}

	seeded, err := s.SeedHelmReposOnce(ctx, connSeed, repos)
	if err != nil || !seeded {
		t.Fatalf("first SeedHelmReposOnce = %v, %v; want true, nil", seeded, err)
	}

	active, err := s.ListPrimaryProjectRepos(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("ListPrimaryProjectRepos = %d, %v; want 2", len(active), err)
	}

	// Existing project kept its original UUID.
	primary, err := s.GetPrimaryRepoForProject(ctx, existing.ID)
	if err != nil || primary.FullName != "misarescu/frankie" {
		t.Fatalf("GetPrimaryRepoForProject = %+v, %v", primary, err)
	}

	// Operator removes one repository from the UI.
	var grcID uuid.UUID
	for _, a := range active {
		if a.FullName == "misarescu/Goodreads-Clone" {
			grcID = a.RepositoryID
		}
	}
	if err := s.DeleteRepository(ctx, grcID); err != nil {
		t.Fatalf("DeleteRepository: %v", err)
	}

	// Control plane restarts with the same Helm values: must NOT re-seed.
	seeded2, err := s.SeedHelmReposOnce(ctx, connSeed, repos)
	if err != nil || seeded2 {
		t.Fatalf("second SeedHelmReposOnce = %v, %v; want false, nil", seeded2, err)
	}
	active2, err := s.ListPrimaryProjectRepos(ctx)
	if err != nil || len(active2) != 1 {
		t.Fatalf("after restart active repos = %d, %v; want 1 (deleted repo must stay deleted)", len(active2), err)
	}
}

// D172: registering a repository under a project that has one makes it a
// non-primary repository, last in the project's order. Intake reads the
// primaries only; the preview checks read every linked repository. The primary
// cannot be deleted while the project has others.
func TestRepositoriesJoinAProject(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, err := s.CreateGitConnection(ctx, NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil || len(app.Projects) != 1 || !app.Projects[0].Primary {
		t.Fatalf("first repository = %+v, %v; want the primary", app, err)
	}
	mobile, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: "acme/mobile", ProjectName: app.Projects[0].Name, By: "ana"})
	if err != nil {
		t.Fatalf("registering a second repository under the project: %v", err)
	}
	if len(mobile.Projects) != 1 || mobile.Projects[0].Primary || mobile.Projects[0].ID != app.Projects[0].ID {
		t.Fatalf("second repository = %+v, want a non-primary of the same project", mobile)
	}
	other, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: "acme/other", ProjectKeyPrefix: "oth"})
	if err != nil {
		t.Fatal(err)
	}

	primaries, err := s.ListPrimaryProjectRepos(ctx)
	if err != nil || len(primaries) != 2 {
		t.Fatalf("ListPrimaryProjectRepos = %+v, %v; want the two primaries", primaries, err)
	}
	for _, p := range primaries {
		if !p.Primary || p.FullName == "acme/mobile" {
			t.Errorf("primary list has %+v", p)
		}
	}
	linked, err := s.ListLinkedProjectRepos(ctx)
	if err != nil || len(linked) != 3 {
		t.Fatalf("ListLinkedProjectRepos = %+v, %v; want all three", linked, err)
	}
	var names []string
	for _, l := range linked {
		if l.ProjectID == app.Projects[0].ID {
			names = append(names, l.FullName)
		}
	}
	if !slices.Equal(names, []string{"acme/app", "acme/mobile"}) {
		t.Errorf("the project's linked repositories = %v, want primary first, then mobile", names)
	}

	listed, err := s.ListRepositories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range listed {
		if d.FullName == "acme/mobile" && (len(d.Projects) != 1 || d.Projects[0].KeyPrefix != "app" || d.Projects[0].Primary) {
			t.Errorf("listed mobile = %+v, want the project app and not primary", d)
		}
	}
	changes, _ := s.ListProjectSettingChanges(ctx, app.Projects[0].ID)
	if len(changes) != 1 || changes[0].Setting != SettingRepositoryLinked || changes[0].NewValue != "acme/mobile" || changes[0].ChangedBy != "ana" {
		t.Errorf("changes = %+v, want the link by ana", changes)
	}

	if err := s.DeleteRepository(ctx, app.ID); !errors.Is(err, ErrPrimaryRepository) {
		t.Errorf("deleting the primary of a project with another repository = %v, want ErrPrimaryRepository", err)
	}
	if err := s.DeleteRepository(ctx, mobile.ID); err != nil {
		t.Errorf("deleting a non-primary repository: %v", err)
	}
	if err := s.DeleteRepository(ctx, other.ID); err != nil {
		t.Errorf("deleting a project's only repository: %v", err)
	}
}
