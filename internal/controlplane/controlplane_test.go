package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/providers"
	"github.com/misarescu/frankie/internal/store/storetest"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func get(t *testing.T, url string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

const testAPIToken = "api-token-0123456789abcdef0123456789"

func TestRunMigratesAndServes(t *testing.T) {
	dbURL := storetest.DatabaseURL(t)
	api, git := listen(t), listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			DatabaseURL: dbURL,
			GitProxyKey: []byte("0123456789abcdef0123456789abcdef"),
			APIToken:    testAPIToken,
			Repos:       []RepoConfig{{Name: "misarescu/toy", Upstream: "https://github.com/misarescu/toy.git", KeyPrefix: "toy", BaseBranch: "main"}},
		}, Listeners{API: api, GitProxy: git}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	apiURL, gitURL := "http://"+api.Addr().String(), "http://"+git.Addr().String()
	deadline := time.Now().Add(30 * time.Second)
	for get(t, apiURL+"/readyz") != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("control plane never became ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code := get(t, apiURL+"/healthz"); code != http.StatusOK {
		t.Errorf("healthz = %d", code)
	}
	if code := get(t, apiURL+"/version"); code != http.StatusOK {
		t.Errorf("version = %d", code)
	}
	// D146: both reads and writes under /api/* require authentication.
	if code := get(t, apiURL+"/api/runs"); code != http.StatusUnauthorized {
		t.Errorf("GET /api/runs without auth = %d, want 401", code)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, apiURL+"/api/gates/00000000-0000-0000-0000-000000000000/decision", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("write without auth = %d, want 401", resp.StatusCode)
	}

	// Migrations ran: the schema exists.
	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM information_schema.tables WHERE table_name IN ('issues','runs','events')`).Scan(&tables); err != nil || tables != 3 {
		t.Errorf("tables = %d, %v; want 3", tables, err)
	}
	// The configured repo became a project.
	var prefix string
	if err := conn.QueryRow(t.Context(), `SELECT key_prefix FROM projects WHERE name = 'misarescu/toy'`).Scan(&prefix); err != nil || prefix != "toy" {
		t.Errorf("project prefix = %q, %v", prefix, err)
	}
	_ = conn.Close(t.Context())

	// The git proxy is mounted and demands a token.
	if code := get(t, gitURL+"/git/misarescu/toy.git/info/refs?service=git-upload-pack"); code != http.StatusUnauthorized {
		t.Errorf("git proxy without token = %d, want 401", code)
	}
	if code := get(t, apiURL+"/git/misarescu/toy.git/info/refs?service=git-upload-pack"); code != http.StatusNotFound {
		t.Errorf("git proxy on the API port = %d, want 404 (only the git proxy port serves it)", code)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run after cancel: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestRunGivesUpOnUnreachableDatabase(t *testing.T) {
	err := Run(t.Context(), Config{
		DatabaseURL: "postgres://x:y@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		GitProxyKey: []byte("0123456789abcdef0123456789abcdef"),
		APIToken:    testAPIToken,
		DBWait:      time.Second,
	}, Listeners{API: listen(t), GitProxy: listen(t)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "database not reachable") {
		t.Errorf("err = %v", err)
	}
}

func TestRunRejectsBadConfig(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := Run(t.Context(), Config{GitProxyKey: []byte("short")}, Listeners{}, quiet); err == nil {
		t.Error("short signing key accepted")
	}
	if err := Run(t.Context(), Config{GitProxyKey: []byte("0123456789abcdef0123456789abcdef"), APIToken: "short", Auth: AuthConfig{PreviewMode: true}}, Listeners{}, quiet); err == nil {
		t.Error("short preview API token accepted")
	}
	if err := Run(t.Context(), Config{GitProxyKey: []byte("0123456789abcdef0123456789abcdef"), APIToken: testAPIToken,
		Auth: AuthConfig{PreviewMode: true, PublicURL: "https://frankie.example.com"}}, Listeners{}, quiet); err == nil {
		t.Error("previewMode with publicURL accepted")
	}
	if err := Run(t.Context(), Config{GitProxyKey: []byte("0123456789abcdef0123456789abcdef"), APIToken: testAPIToken,
		Repos: []RepoConfig{{Name: "a/b", Upstream: "git@github.com:a/b.git", KeyPrefix: "ab"}}}, Listeners{}, quiet); err == nil {
		t.Error("ssh upstream accepted")
	}
	if err := Run(t.Context(), Config{GitProxyKey: []byte("0123456789abcdef0123456789abcdef"), CredentialsKey: []byte("short")}, Listeners{}, quiet); err == nil {
		t.Error("short credentials key accepted")
	}
	// M20, D245: an S3 store without keys stops the start.
	if err := Run(t.Context(), Config{GitProxyKey: []byte("0123456789abcdef0123456789abcdef"),
		ObjectStore: objectstore.Config{Kind: "s3", Endpoint: "https://s3.fr-par.scw.cloud", Region: "fr-par", Bucket: "frankie-evidence-xmischu"}}, Listeners{}, quiet); err == nil {
		t.Error("an s3 object store without keys accepted")
	}
	for _, badUpstream := range []string{"git@github.com:a/b.git", "ssh://git@github.com/a/b.git", "https://user:pass@github.com/a/b.git", ""} {
		if err := Run(t.Context(), Config{
			GitProxyKey:    []byte("0123456789abcdef0123456789abcdef"),
			CredentialsKey: []byte("fedcba9876543210fedcba9876543210"),
			Repos:          []RepoConfig{{Name: "a/b", Upstream: badUpstream, KeyPrefix: "ab"}},
		}, Listeners{}, quiet); err == nil {
			t.Errorf("invalid seed upstream %q accepted when credentials key is set", badUpstream)
		}
	}
}

func TestRunSeedsHelmReposOnceAndSurvivesRestart(t *testing.T) {
	dbURL := storetest.DatabaseURL(t)
	cfg := Config{
		DatabaseURL:    dbURL,
		GitProxyKey:    []byte("0123456789abcdef0123456789abcdef"),
		CredentialsKey: []byte("fedcba9876543210fedcba9876543210"),
		GitHubToken:    "ghp_test_token_1234",
		Repos: []RepoConfig{
			{Name: "misarescu/frankie", Upstream: "https://github.com/misarescu/frankie.git", KeyPrefix: "frk", BaseBranch: "main"},
		},
	}

	startOnce := func(runCfg Config) {
		apiLis, gitLis := listen(t), listen(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, runCfg, Listeners{API: apiLis, GitProxy: gitLis}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		}()
		apiURL := "http://" + apiLis.Addr().String()
		deadline := time.Now().Add(30 * time.Second)
		for get(t, apiURL+"/readyz") != http.StatusOK {
			if time.Now().After(deadline) {
				cancel()
				t.Fatal("control plane never became ready")
			}
			time.Sleep(100 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel: %v", err)
		}
	}

	// First boot seeds Helm repo into Postgres.
	startOnce(cfg)

	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var repoCount int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM repositories WHERE full_name = 'misarescu/frankie'`).Scan(&repoCount); err != nil || repoCount != 1 {
		t.Fatalf("seeded repo count = %d, %v; want 1", repoCount, err)
	}

	// Second boot WITHOUT Helm repos still keeps the repository in Postgres.
	cfgNoRepos := cfg
	cfgNoRepos.Repos = nil
	startOnce(cfgNoRepos)
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM repositories WHERE full_name = 'misarescu/frankie'`).Scan(&repoCount); err != nil || repoCount != 1 {
		t.Fatalf("repo count after removing Helm repos = %d, %v; want 1", repoCount, err)
	}
}

// liteLLMModels is a gateway that keeps the models posted to it, as LiteLLM
// does with store_model_in_db.
type liteLLMModels struct {
	mu     sync.Mutex
	models map[string]map[string]any
}

func (g *liteLLMModels) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	id := ""
	if mi, ok := body["model_info"].(map[string]any); ok {
		id, _ = mi["id"].(string)
	}
	switch r.URL.Path {
	case "/model/info":
		data := []map[string]any{}
		for id, m := range g.models {
			data = append(data, map[string]any{"model_name": m["model_name"], "model_info": map[string]any{"id": id}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	case "/model/new":
		g.models[id] = body
		_, _ = w.Write([]byte(`{}`))
	default:
		_, _ = w.Write([]byte(`{}`))
	}
}

func (g *liteLLMModels) names() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, m := range g.models {
		out = append(out, m["model_name"].(string)+"="+m["litellm_params"].(map[string]any)["api_key"].(string))
	}
	slices.Sort(out)
	return out
}

// M14, D166: llmGateway.providers seed the table once with the key their Secret
// holds; the control plane registers the models with the gateway at boot, and
// again with a gateway that lost its database, with no provider in the config.
func TestRunSeedsProvidersOnceAndRegistersThem(t *testing.T) {
	dbURL := storetest.DatabaseURL(t)
	gw := &liteLLMModels{models: map[string]map[string]any{}}
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()
	cfg := Config{
		DatabaseURL:      dbURL,
		GitProxyKey:      []byte("0123456789abcdef0123456789abcdef"),
		CredentialsKey:   []byte("fedcba9876543210fedcba9876543210"),
		GatewayAdminURL:  gwSrv.URL,
		GatewayMasterKey: "sk-master",
		ProviderSeeds: []providers.Seed{{Name: "anthropic", Kind: "anthropic", Key: "sk-ant-seed",
			Models: []providers.SeedModel{{ID: "claude-sonnet-5-5"}}}},
	}
	boot := func(c Config) (stop func()) {
		apiLis, gitLis := listen(t), listen(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, c, Listeners{API: apiLis, GitProxy: gitLis}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		}()
		return func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run after cancel: %v", err)
			}
		}
	}
	waitFor := func(want []string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !slices.Equal(gw.names(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("gateway models = %v, want %v", gw.names(), want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	stop := boot(cfg)
	waitFor([]string{"claude-sonnet-5-5=sk-ant-seed"})
	stop()

	// The gateway's database is lost and the Helm values no longer list the
	// provider: the table still has it, and the next boot registers it again.
	gw.mu.Lock()
	gw.models = map[string]map[string]any{}
	gw.mu.Unlock()
	cfg.ProviderSeeds = nil
	stop = boot(cfg)
	waitFor([]string{"claude-sonnet-5-5=sk-ant-seed"})
	stop()
}

func TestSeedReposRejectsNonHTTPUpstream(t *testing.T) {
	dbURL := storetest.DatabaseURL(t)
	cfg := Config{
		DatabaseURL:    dbURL,
		GitProxyKey:    []byte("0123456789abcdef0123456789abcdef"),
		CredentialsKey: []byte("fedcba9876543210fedcba9876543210"),
		GitHubToken:    "ghp_test_token_1234",
		Repos: []RepoConfig{
			{Name: "misarescu/frankie", Upstream: "git@github.com:misarescu/frankie.git", KeyPrefix: "frk", BaseBranch: "main"},
		},
	}
	err := Run(t.Context(), cfg, Listeners{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("Run accepted non-http(s) Helm seed upstream")
	}
}

// M14, D166, D169: the editor checks models against the providers as they are
// when it validates, so one added in the UI validates with no restart.
func TestEditorModelsReadsProvidersEachTime(t *testing.T) {
	src := &laterProviders{}
	models := editorModels(Models{Default: "anthropic/claude-sonnet-5-5", Providers: src})

	got, err := models(t.Context())
	if err != nil || len(got.Providers) != 0 || got.Default != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("no provider: %+v, %v", got, err)
	}
	src.ps = config.Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}
	if got, err = models(t.Context()); err != nil || !got.Providers.Serves("anthropic/claude-sonnet-5-5") {
		t.Fatalf("after a provider is added: %+v, %v", got, err)
	}
	src.ps = nil
	if got, _ = models(t.Context()); len(got.Providers) != 0 {
		t.Errorf("a removed provider is still served: %+v", got.Providers)
	}
	src.err = errors.New("database down")
	if _, err = models(t.Context()); err == nil || !strings.Contains(err.Error(), "model providers") {
		t.Errorf("err = %v", err)
	}

	// Without a source, the editor warns and leaves the model checks out.
	got, err = editorModels(Models{Default: "anthropic/claude-sonnet-5-5"})(t.Context())
	if err != nil || len(got.Providers) != 0 {
		t.Errorf("no source: %+v, %v", got, err)
	}
}

// M20, D245: the startup log says where evidence goes, and never the keys.
func TestLogObjectStore(t *testing.T) {
	for _, tc := range []struct {
		cfg  objectstore.Config
		want []string
	}{
		{objectstore.Config{Kind: "fs", Dir: "/var/lib/frankie/objects"}, []string{"object store", "kind=fs", "dir=/var/lib/frankie/objects"}},
		{objectstore.Config{Kind: "s3", Endpoint: "https://s3.fr-par.scw.cloud", Region: "fr-par", Bucket: "b-evidence", AccessKey: "AKEY1", SecretKey: "SKEY2"},
			[]string{"kind=s3", "bucket=b-evidence", "region=fr-par"}},
		{objectstore.Config{}, []string{"kind=none", "not kept"}},
	} {
		var buf strings.Builder
		logObjectStore(slog.New(slog.NewTextHandler(&buf, nil)), tc.cfg)
		for _, w := range tc.want {
			if !strings.Contains(buf.String(), w) {
				t.Errorf("%+v: log %q lacks %q", tc.cfg, buf.String(), w)
			}
		}
		if strings.Contains(buf.String(), "AKEY1") || strings.Contains(buf.String(), "SKEY2") {
			t.Errorf("log leaks keys: %s", buf.String())
		}
	}
}

// M20, D245: a configured object store is opened at startup.
func TestRunOpensFSObjectStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "objects")
	api, git := listen(t), listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			DatabaseURL: storetest.DatabaseURL(t),
			GitProxyKey: []byte("0123456789abcdef0123456789abcdef"),
			APIToken:    testAPIToken,
			ObjectStore: objectstore.Config{Kind: "fs", Dir: dir},
		}, Listeners{API: api, GitProxy: git}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	deadline := time.Now().Add(30 * time.Second)
	for get(t, "http://"+api.Addr().String()+"/readyz") != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("control plane never became ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Errorf("the object store's directory was not created: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run after cancel: %v", err)
	}
}

// getJSON reads a JSON answer from the API of a running control plane.
func getJSON(t *testing.T, url string, header http.Header) (int, any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// M20.1 (D266): a light Frankie preview runs without Temporal, a gateway or
// agents, applies the committed seed once, and serves the UI's data to the
// preview user with no sign-in, across a restart.
func TestRunLightPreviewServesTheSeededUI(t *testing.T) {
	dbURL := storetest.DatabaseURL(t)
	cfg := Config{
		DatabaseURL:    dbURL,
		GitProxyKey:    []byte("0123456789abcdef0123456789abcdef"),
		CredentialsKey: []byte("fedcba9876543210fedcba9876543210"),
		SeedDir:        filepath.Join("..", "..", "deploy", "seed", "frankie-preview"),
		Auth:           AuthConfig{PreviewUser: true},
		Repos: []RepoConfig{
			{Name: "misarescu/frankie", Upstream: "https://example.invalid/misarescu/frankie.git", KeyPrefix: "frk", BaseBranch: "main"},
			{Name: "misarescu/other", Upstream: "https://example.invalid/misarescu/other.git", KeyPrefix: "oth", BaseBranch: "main"},
		},
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	boot := func(t *testing.T, check func(apiURL string)) {
		t.Helper()
		apiLis, gitLis := listen(t), listen(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg, Listeners{API: apiLis, GitProxy: gitLis}, quiet) }()
		apiURL := "http://" + apiLis.Addr().String()
		deadline := time.Now().Add(60 * time.Second)
		for get(t, apiURL+"/readyz") != http.StatusOK {
			if time.Now().After(deadline) {
				cancel()
				t.Fatal("control plane never became ready")
			}
			select {
			case err := <-done:
				t.Fatalf("Run stopped before it was ready: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
		}
		check(apiURL)
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel: %v", err)
		}
	}

	issueCount := func(t *testing.T, apiURL string) int {
		t.Helper()
		code, body := getJSON(t, apiURL+"/api/issues?project=misarescu%2Ffrankie", nil)
		list, _ := body.([]any)
		if code != http.StatusOK {
			t.Fatalf("GET /api/issues = %d", code)
		}
		return len(list)
	}

	var first int
	boot(t, func(apiURL string) {
		code, body := getJSON(t, apiURL+"/api/auth/me", http.Header{"X-Frankie-User": {"Ada"}})
		me, _ := body.(map[string]any)
		if code != http.StatusOK || me["admin"] != true || me["user"].(map[string]any)["display_name"] != "Ada" {
			t.Fatalf("GET /api/auth/me = %d %v, want the preview administrator named Ada", code, body)
		}
		if first = issueCount(t, apiURL); first < 18 {
			t.Errorf("seeded issues = %d, want at least 18", first)
		}
		for _, path := range []string{"/api/projects", "/api/runs", "/api/approvals", "/api/releases?project=misarescu%2Ffrankie",
			"/api/projects/frk/merge-queue", "/api/projects/frk/flags", "/api/projects/frk/verify", "/api/issues/frk-1", "/api/version"} {
			if code, _ := getJSON(t, apiURL+path, nil); code != http.StatusOK {
				t.Errorf("GET %s = %d, want 200 without Temporal", path, code)
			}
		}
		// What needs a workflow answers instead of crashing (the same as without Temporal today).
		resp, err := http.Post(apiURL+"/api/issues/start", "application/json", strings.NewReader(`{"keys":["frk-2"]}`)) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 500 {
			t.Errorf("POST /api/issues/start = %d, want an answer below 500", resp.StatusCode)
		}
	})

	// A restart finds the seed in place and does not apply it again.
	boot(t, func(apiURL string) {
		if n := issueCount(t, apiURL); n != first {
			t.Errorf("issues after a restart = %d, want %d", n, first)
		}
	})
}
