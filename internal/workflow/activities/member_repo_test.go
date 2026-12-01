package activities

import (
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// M15 (D175): only a repository linked as a member is one; the primary and a
// repository no project links are not, so their merges ask for releases.
func TestIsMemberRepo(t *testing.T) {
	st := storetest.New(t)
	ctx := t.Context()
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	app, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/app", ProjectKeyPrefix: "app"})
	if err != nil {
		t.Fatal(err)
	}
	project, err := st.GetProject(ctx, *app.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "acme/mobile", ProjectName: project.Name, By: "ana"}); err != nil {
		t.Fatal(err)
	}

	a := &Activities{Store: st}
	for repo, want := range map[string]bool{"acme/app": false, "acme/mobile": true, "acme/unlinked": false} {
		got, err := a.isMemberRepo(ctx, repo)
		if err != nil || got != want {
			t.Errorf("isMemberRepo(%s) = %v, %v; want %v", repo, got, err, want)
		}
	}
}
