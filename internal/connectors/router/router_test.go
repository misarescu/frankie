package router

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

func TestRouterDispatchesAcrossProvidersAndFallbackRepo(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/commits/main":
			_, _ = w.Write([]byte("gh-app-sha"))
		case "/repos/org/app-cd/commits/main":
			_, _ = w.Write([]byte("gh-cd-sha"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	glSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/projects/grp%2Fsvc/repository/commits/main":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "gl-svc-sha"})
		case "/projects/grp%2Fsvc/issues/9":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid": 9, "title": "GL issue", "state": "opened",
				"web_url": "https://gitlab.example.com/grp/svc/-/issues/9",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer glSrv.Close()

	ghEnc, _ := box.Encrypt([]byte("gh-tok"))
	ghConn, err := st.CreateGitConnection(ctx, store.NewGitConnection{
		Name:                "GH",
		Provider:            domain.GitProviderGitHub,
		AuthType:            domain.AuthTypeToken,
		BaseURL:             "https://github.com",
		APIURL:              ghSrv.URL,
		EncryptedCredential: ghEnc,
	})
	if err != nil {
		t.Fatalf("CreateGitConnection(gh): %v", err)
	}
	if _, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{
		ConnectionID: ghConn.ID, FullName: "org/app", BaseBranch: "main", ProjectKeyPrefix: "app",
	}); err != nil {
		t.Fatalf("CreateRepository(gh): %v", err)
	}

	glEnc, _ := box.Encrypt([]byte("gl-tok"))
	glConn, err := st.CreateGitConnection(ctx, store.NewGitConnection{
		Name:                "GL",
		Provider:            domain.GitProviderGitLab,
		AuthType:            domain.AuthTypeToken,
		BaseURL:             "https://gitlab.example.com",
		APIURL:              glSrv.URL,
		EncryptedCredential: glEnc,
	})
	if err != nil {
		t.Fatalf("CreateGitConnection(gl): %v", err)
	}
	if _, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{
		ConnectionID: glConn.ID, FullName: "grp/svc", BaseBranch: "main", ProjectKeyPrefix: "svc",
	}); err != nil {
		t.Fatalf("CreateRepository(gl): %v", err)
	}

	r := New(st, box, nil)

	// Direct routing to GitHub and GitLab repositories.
	if sha, err := r.ResolveRef(ctx, "org/app", "main"); err != nil || sha != "gh-app-sha" {
		t.Fatalf("ResolveRef(gh) = %q, %v", sha, err)
	}
	if sha, err := r.ResolveRef(ctx, "grp/svc", "main"); err != nil || sha != "gl-svc-sha" {
		t.Fatalf("ResolveRef(gl) = %q, %v", sha, err)
	}

	// M17 D210: the release drivers learn each repository's git host.
	if k, err := r.RepoProviderKind(ctx, "org/app"); err != nil || k != domain.GitProviderGitHub {
		t.Fatalf("RepoProviderKind(gh) = %q, %v", k, err)
	}
	if k, err := r.RepoProviderKind(ctx, "grp/svc"); err != nil || k != domain.GitProviderGitLab {
		t.Fatalf("RepoProviderKind(gl) = %q, %v", k, err)
	}

	// Companion GitOps repo routed via WithFallbackRepo.
	cdCtx := connectors.WithFallbackRepo(ctx, "org/app")
	if sha, err := r.ResolveRef(cdCtx, "org/app-cd", "main"); err != nil || sha != "gh-cd-sha" {
		t.Fatalf("ResolveRef(fallback cd) = %q, %v", sha, err)
	}

	// The issue methods of the connection owning a repository (D230).
	host, err := r.IssueHostForRepo(ctx, "grp/svc")
	if err != nil {
		t.Fatalf("IssueHostForRepo(gl) = %v", err)
	}
	iss, err := host.Get(ctx, "https://gitlab.example.com/grp/svc/-/issues/9")
	if err != nil || iss.Number != 9 {
		t.Fatalf("Get(gitlab issue) = %+v, %v", iss, err)
	}

	// gitproxy.Resolver returns the right clone URL and basic auth per provider.
	up, err := r.Upstream(ctx, "grp/svc")
	if err != nil || up.URL.String() != "https://gitlab.example.com/grp/svc.git" {
		t.Fatalf("Upstream(gl) = %+v, %v", up.URL, err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, up.URL.String(), nil)
	up.Authorize(req)
	if u, p, ok := req.BasicAuth(); !ok || u != "oauth2" || p != "gl-tok" {
		t.Fatalf("Upstream auth = (%q, %q, %v)", u, p, ok)
	}
}

// M12 (D158): the preview checks' two calls reach the repository's own
// connection: GitLab's for a GitLab project.
func TestRouterDispatchesPreviewCheckCalls(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var posted string
	glSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/grp%2Fsvc/merge_requests":
			_, _ = w.Write([]byte(`[{"iid":4,"web_url":"https://gitlab.example.com/grp/svc/-/merge_requests/4","title":"t","sha":"h4","source_branch":"f","target_branch":"main","source_project_id":1,"target_project_id":1}]`))
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/grp%2Fsvc/statuses/h4":
			posted = r.URL.Path
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer glSrv.Close()
	enc, _ := box.Encrypt([]byte("gl-tok"))
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GL", Provider: domain.GitProviderGitLab, AuthType: domain.AuthTypeToken,
		BaseURL: "https://gitlab.example.com", APIURL: glSrv.URL, EncryptedCredential: enc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "grp/svc", BaseBranch: "main", ProjectKeyPrefix: "svc"}); err != nil {
		t.Fatal(err)
	}
	r := New(st, box, nil)
	crs, err := r.ListOpenChangeRequests(ctx, "grp/svc")
	if err != nil || len(crs) != 1 || crs[0].Number != 4 || crs[0].HeadSHA != "h4" || crs[0].Fork {
		t.Fatalf("ListOpenChangeRequests = %+v, %v", crs, err)
	}
	if err := r.SetCommitStatus(ctx, "grp/svc", "h4", domain.PreviewStatusContext, domain.CheckSuccess, "ok", ""); err != nil || posted == "" {
		t.Fatalf("SetCommitStatus: %v (posted %q)", err, posted)
	}
	if _, err := r.ListOpenChangeRequests(ctx, "not/registered"); err == nil {
		t.Error("an unregistered repository was listed")
	}
}

// M14 (D169): a config change's commit reaches the repository's own
// connection: GitLab's for a GitLab project.
func TestRouterDispatchesCommitFiles(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var body string
	glSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/grp%2Fsvc/repository/commits":
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			_, _ = w.Write([]byte(`{"id":"c9"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer glSrv.Close()
	enc, _ := box.Encrypt([]byte("gl-tok"))
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GL", Provider: domain.GitProviderGitLab, AuthType: domain.AuthTypeToken,
		BaseURL: "https://gitlab.example.com", APIURL: glSrv.URL, EncryptedCredential: enc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "grp/svc", BaseBranch: "main", ProjectKeyPrefix: "svc"}); err != nil {
		t.Fatal(err)
	}
	r := New(st, box, nil)
	files := []domain.FileChange{{Path: ".factory/workflows/old.yaml", Delete: true}}
	sha, err := r.CommitFiles(ctx, "grp/svc", "agent/svc-1/x", "main", files, "Remove old")
	if err != nil || sha != "c9" || !strings.Contains(body, `"agent/svc-1/x"`) {
		t.Fatalf("CommitFiles = %q, %v (body %s)", sha, err, body)
	}
	if _, err := r.CommitFiles(ctx, "not/registered", "b", "main", files, "x"); err == nil {
		t.Error("an unregistered repository was written")
	}
}
