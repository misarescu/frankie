package store

import (
	"bytes"
	"errors"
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
	if repo.ProjectID == nil || repo.ProjectKeyPrefix != "wdg" {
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

	active, err := s.ListActiveProjectRepos(ctx)
	if err != nil || len(active) != 1 || active[0].Provider != domain.GitProviderBitbucket {
		t.Fatalf("ListActiveProjectRepos = %+v, %v", active, err)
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
	projID := *repo.ProjectID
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
	mustIssue(t, s, *repo2.ProjectID, domain.IssueReady)

	if err := s.DeleteRepository(ctx, repo2.ID); err != nil {
		t.Fatalf("DeleteRepository(2): %v", err)
	}
	if _, err := s.GetProject(ctx, *repo2.ProjectID); err != nil {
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

	active, err := s.ListActiveProjectRepos(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("ListActiveProjectRepos = %d, %v; want 2", len(active), err)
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
	active2, err := s.ListActiveProjectRepos(ctx)
	if err != nil || len(active2) != 1 {
		t.Fatalf("after restart active repos = %d, %v; want 1 (deleted repo must stay deleted)", len(active2), err)
	}
}
