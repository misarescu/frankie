package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// registerRepo registers a repository under a project of its own (so it is
// linked) and returns its ID.
func registerRepo(t *testing.T, st *store.Store, conn uuid.UUID, fullName, prefix string) uuid.UUID {
	t.Helper()
	d, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn, FullName: fullName, ProjectKeyPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	return d.ID
}

// freeRepo registers a repository and leaves it linked to no project.
func freeRepo(t *testing.T, st *store.Store, conn uuid.UUID, fullName, prefix string) uuid.UUID {
	t.Helper()
	id := registerRepo(t, st, conn, fullName, prefix)
	if _, err := st.Pool().Exec(t.Context(), `DELETE FROM project_repositories WHERE repository_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// D172: the project's repositories are linked, unlinked and ordered by an
// admin only; a member or a viewer is refused; each rule of the store shows as
// a status; the project list shows every linked repository in order.
func TestProjectRepositoriesAPI(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)

	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The test project gc has no repository: its first link is its primary.
	app := freeRepo(t, st, conn.ID, "misarescu/Goodreads-Clone-primary", "gcp")
	gc := projectIDOf(t, st, "gc")
	if repos, err := st.LinkRepositoryToProject(ctx, gc, app, "setup"); err != nil || len(repos) != 1 || !repos[0].Primary {
		t.Fatalf("first link = %+v, %v; want the primary", repos, err)
	}
	mobile := freeRepo(t, st, conn.ID, "misarescu/GoodreadsCloneMobile", "gcm")
	web := freeRepo(t, st, conn.ID, "misarescu/Goodreads-Web", "gcw")
	linkedElsewhere := registerRepo(t, st, conn.ID, "acme/elsewhere", "els")

	base := srv.URL + "/api/projects/gc/repositories"
	body := func(v any) string { b, _ := json.Marshal(v); return string(b) }

	for _, tok := range []string{memberTok, viewerTok} {
		for _, c := range []struct{ method, url, body string }{
			{http.MethodPost, base, body(map[string]any{"repository_id": mobile})},
			{http.MethodDelete, base + "/" + app.String(), ""},
		} {
			if code, _ := flagsDo(t, c.method, c.url, tok, c.body); code != http.StatusForbidden {
				t.Errorf("%s %s as a non-admin = %d, want 403", c.method, c.url, code)
			}
		}
		// M15.2, D187: whoever sees the project reads its repositories.
		if code, _ := flagsDo(t, http.MethodGet, base, tok, ""); code != http.StatusOK {
			t.Errorf("GET %s as a member of the project = %d, want 200", base, code)
		}
	}
	// Ordering takes project.settings, which a member holds and a viewer does not.
	order := body(map[string]any{"ids": []uuid.UUID{app}})
	if code, _ := flagsDo(t, http.MethodPut, base+"/order", viewerTok, order); code != http.StatusForbidden {
		t.Errorf("PUT order as a viewer = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, base+"/order", memberTok, order); code == http.StatusForbidden {
		t.Errorf("PUT order as a member: 403, want it allowed")
	}
	if code, _ := flagsDo(t, http.MethodGet, base, "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET without a token = %d, want 401", code)
	}

	list := func() []projectRepoJSON {
		t.Helper()
		code, b := flagsDo(t, http.MethodGet, base, testToken, "")
		var out []projectRepoJSON
		if code != http.StatusOK || json.Unmarshal(b, &out) != nil {
			t.Fatalf("GET repositories = %d: %s", code, b)
		}
		return out
	}
	names := func(in []projectRepoJSON) []string {
		out := make([]string, len(in))
		for i, r := range in {
			out[i] = r.FullName
		}
		return out
	}
	if got := list(); len(got) != 1 || !got[0].Primary || got[0].Position != 0 {
		t.Fatalf("a project with one repository = %+v", got)
	}

	steps := []struct {
		name         string
		method, path string
		body         string
		want         int
	}{
		{"link mobile", http.MethodPost, base, body(map[string]any{"repository_id": mobile}), http.StatusCreated},
		{"link web", http.MethodPost, base, body(map[string]any{"repository_id": web}), http.StatusCreated},
		{"link mobile twice", http.MethodPost, base, body(map[string]any{"repository_id": mobile}), http.StatusConflict},
		{"link one another project has (D190)", http.MethodPost, base, body(map[string]any{"repository_id": linkedElsewhere}), http.StatusCreated},
		{"link nothing", http.MethodPost, base, `{}`, http.StatusBadRequest},
		{"link an unknown repository", http.MethodPost, base, body(map[string]any{"repository_id": uuid.New()}), http.StatusNotFound},
		{"link into an unknown project", http.MethodPost, srv.URL + "/api/projects/nope/repositories", body(map[string]any{"repository_id": web}), http.StatusNotFound},
		{"order missing one", http.MethodPut, base + "/order", body(map[string]any{"ids": []uuid.UUID{app, web}}), http.StatusBadRequest},
		{"order not JSON", http.MethodPut, base + "/order", `nope`, http.StatusBadRequest},
		{"order", http.MethodPut, base + "/order", body(map[string]any{"ids": []uuid.UUID{web, app, mobile, linkedElsewhere}}), http.StatusOK},
		{"unlink the primary", http.MethodDelete, base + "/" + app.String(), "", http.StatusConflict},
		{"unlink a stranger", http.MethodDelete, base + "/" + uuid.NewString(), "", http.StatusNotFound},
		{"unlink a bad id", http.MethodDelete, base + "/nope", "", http.StatusBadRequest},
		{"unlink web", http.MethodDelete, base + "/" + web.String(), "", http.StatusOK},
		{"unlink the shared one", http.MethodDelete, base + "/" + linkedElsewhere.String(), "", http.StatusOK},
	}
	for _, c := range steps {
		if code, b := flagsDo(t, c.method, c.path, testToken, c.body); code != c.want {
			t.Errorf("%s: %s %s = %d (%s), want %d", c.name, c.method, c.path, code, b, c.want)
		}
	}
	got := list()
	if want := []string{"misarescu/Goodreads-Clone-primary", "misarescu/GoodreadsCloneMobile"}; !slices.Equal(names(got), want) {
		t.Fatalf("repositories = %v, want %v", names(got), want)
	}
	if !got[0].Primary || got[1].Primary || got[1].Position != 1 || got[1].Provider != domain.GitProviderGitHub || got[1].ConnectionName != "GitHub" {
		t.Errorf("repositories = %+v", got)
	}

	// Every change is recorded with the person who made it, shown in the settings.
	var settings projectSettingsJSON
	if code := getJSON(t, srv.URL+"/api/projects/gc/settings", &settings); code != http.StatusOK {
		t.Fatalf("GET settings = %d", code)
	}
	var recorded []string
	for _, c := range settings.Changes {
		recorded = append(recorded, fmt.Sprintf("%s|%s", c.Setting, c.By))
	}
	for _, want := range []string{
		store.SettingRepositoryLinked + "|" + testActorName,
		store.SettingRepositoryOrder + "|" + testActorName,
		store.SettingRepositoryUnlinked + "|" + testActorName,
	} {
		if !slices.Contains(recorded, want) {
			t.Errorf("changes %v lack %s", recorded, want)
		}
	}

	// The project list carries every linked repository, in order, and still
	// the primary in repository.
	var projects []projectJSON
	if code := getJSON(t, srv.URL+"/api/projects", &projects); code != http.StatusOK {
		t.Fatalf("GET projects = %d", code)
	}
	for _, p := range projects {
		if p.KeyPrefix != "gc" {
			continue
		}
		if p.Repository != "misarescu/Goodreads-Clone-primary" || len(p.Repositories) != 2 ||
			!reflect.DeepEqual(p.Repositories[1], projectLinkJSON{ID: mobile, FullName: "misarescu/GoodreadsCloneMobile", BaseBranch: "main", Provider: domain.GitProviderGitHub, Position: 1, AlsoIn: []projectRefJSON{}}) {
			t.Errorf("project = %+v", p)
		}
	}
}

func projectIDOf(t *testing.T, st *store.Store, prefix string) uuid.UUID {
	t.Helper()
	projects, err := st.ListProjects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if p.KeyPrefix == prefix {
			return p.ID
		}
	}
	t.Fatalf("no project %s", prefix)
	return uuid.Nil
}

// D190: a repository is linked to a second project from its settings; the
// repositories list shows both projects once, and the project list says which
// other projects have each repository; unlinking it from one leaves the other;
// a project with no repository takes it as a member only when it is not the
// primary of another.
func TestRepositoryInSeveralProjectsAPI(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{
		Name: "GitHub", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		EncryptedCredential: []byte("enc"), CredentialHint: "ghp_...",
	})
	if err != nil {
		t.Fatal(err)
	}
	// proto is the primary of its own project (pro); gateway of gw. The test
	// project gc has no repository: its first link is its primary.
	proto := registerRepo(t, st, conn.ID, "acme/proto", "pro")
	gateway := registerRepo(t, st, conn.ID, "acme/gateway", "gw")
	own := freeRepo(t, st, conn.ID, "acme/gc-own", "gco")
	body := func(id uuid.UUID) string { b, _ := json.Marshal(map[string]any{"repository_id": id}); return string(b) }
	link := func(project string, id uuid.UUID) int {
		code, _ := flagsDo(t, http.MethodPost, srv.URL+"/api/projects/"+project+"/repositories", testToken, body(id))
		return code
	}

	if code := link("gc", proto); code != http.StatusConflict {
		t.Errorf("a project with no repository taking the primary of another = %d, want 409", code)
	}
	if code := link("gc", own); code != http.StatusCreated {
		t.Fatalf("link gc's own repository = %d", code)
	}
	for _, id := range []uuid.UUID{proto, gateway} {
		if code := link("gc", id); code != http.StatusCreated {
			t.Fatalf("link %s to gc as a member = %d", id, code)
		}
	}
	if code := link("gc", proto); code != http.StatusConflict {
		t.Errorf("link proto to gc twice = %d, want 409", code)
	}

	var repos []repositoryJSON
	if code := getJSON(t, srv.URL+"/api/repositories", &repos); code != http.StatusOK {
		t.Fatalf("GET repositories = %d", code)
	}
	listed := map[string][]string{}
	for _, r := range repos {
		for _, p := range r.Projects {
			listed[r.FullName] = append(listed[r.FullName], p.KeyPrefix)
		}
	}
	got := listed["acme/proto"]
	slices.Sort(got)
	if !slices.Equal(got, []string{"gc", "pro"}) {
		t.Errorf("acme/proto is in projects %v, want gc and pro, once each", got)
	}
	for _, r := range repos {
		if r.FullName == "acme/proto" {
			for _, p := range r.Projects {
				if p.KeyPrefix == "pro" != p.Primary {
					t.Errorf("acme/proto in %s: primary = %v", p.KeyPrefix, p.Primary)
				}
			}
		}
	}

	var projects []projectJSON
	if code := getJSON(t, srv.URL+"/api/projects", &projects); code != http.StatusOK {
		t.Fatalf("GET projects = %d", code)
	}
	for _, p := range projects {
		for _, r := range p.Repositories {
			if r.FullName == "acme/proto" && (len(r.AlsoIn) != 1 || r.Primary == (p.KeyPrefix == "gc")) {
				t.Errorf("%s lists acme/proto as %+v, want also in the other project", p.KeyPrefix, r)
			}
		}
	}

	if code, b := flagsDo(t, http.MethodDelete, srv.URL+"/api/projects/gc/repositories/"+gateway.String(), testToken, ""); code != http.StatusOK {
		t.Errorf("unlink the shared repository from gc = %d: %s", code, b)
	}
	if code := getJSON(t, srv.URL+"/api/repositories", &repos); code != http.StatusOK {
		t.Fatal(code)
	}
	for _, r := range repos {
		if r.FullName == "acme/gateway" && (len(r.Projects) != 1 || r.Projects[0].KeyPrefix != "gw" || !r.Projects[0].Primary) {
			t.Errorf("acme/gateway after the unlink = %+v, want the primary of gw alone", r.Projects)
		}
	}
}
