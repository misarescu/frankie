package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

func TestConnectionsAndRepositoriesAPI(t *testing.T) {
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	rtr := router.New(st, box, nil)

	_, adminTok := createUserWithToken(t, st, "admin", "secret-pass-1", domain.PresetAdmin)
	_, memberTok := createUserWithToken(t, st, "member", "secret-pass-2", domain.PresetMember)

	// Fake Bitbucket & GitLab servers for test/list/capability validation.
	bbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"username": "bb-bot"})
		case "/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{"full_name": "acme/rebase-app", "mainbranch": map[string]string{"name": "main"}},
					{"full_name": "acme/squash-app", "mainbranch": map[string]string{"name": "main"}},
				},
			})
		case "/repositories/acme/rebase-app/src/main/.factory/config.yaml":
			_, _ = w.Write([]byte("merge:\n  method: rebase\n"))
		case "/repositories/acme/squash-app/src/main/.factory/config.yaml":
			_, _ = w.Write([]byte("merge:\n  method: squash\nrelease:\n  agent: true\nstages:\n  - {name: preview, driver: flux-preview, url: \"http://p/pr-{changeRequest}\"}\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer bbSrv.Close()

	mux := http.NewServeMux()
	s := &Server{
		Store:   st,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Router:  rtr,
		Secrets: box,
	}
	s.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	doReq := func(tok, method, path, body string) (int, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = bytes.NewBufferString(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, data
	}

	// Non-admin is forbidden from connections and repositories endpoints.
	if status, _ := doReq(memberTok, http.MethodGet, "/api/connections", ""); status != http.StatusForbidden {
		t.Fatalf("member GET /api/connections = %d, want 403", status)
	}
	if status, _ := doReq(memberTok, http.MethodGet, "/api/repositories", ""); status != http.StatusForbidden {
		t.Fatalf("member GET /api/repositories = %d, want 403", status)
	}

	// Create a Bitbucket connection as admin; credential must NEVER appear in response.
	const secretCred = "ATBB_super_secret_token_9999"
	status, body := doReq(adminTok, http.MethodPost, "/api/connections", `{
		"name": "Bitbucket Cloud",
		"provider": "bitbucket",
		"auth_type": "token",
		"base_url": "https://bitbucket.org",
		"api_url": "`+bbSrv.URL+`",
		"username": "bb-bot",
		"credential": "`+secretCred+`"
	}`)
	if status != http.StatusCreated {
		t.Fatalf("POST /api/connections = %d: %s", status, body)
	}
	if strings.Contains(string(body), secretCred) {
		t.Fatalf("response leaked plaintext credential: %s", body)
	}
	var createdConn struct {
		ID             uuid.UUID `json:"id"`
		CredentialHint string    `json:"credential_hint"`
	}
	if err := json.Unmarshal(body, &createdConn); err != nil {
		t.Fatal(err)
	}
	if createdConn.CredentialHint == "" {
		t.Fatal("expected non-empty credential_hint")
	}

	// Test connection hits fake Bitbucket and succeeds.
	status, body = doReq(adminTok, http.MethodPost, "/api/connections/"+createdConn.ID.String()+"/test", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":true`) || !strings.Contains(string(body), "bb-bot") {
		t.Fatalf("POST /test = %d: %s", status, body)
	}

	// List remote repos from connection.
	status, body = doReq(adminTok, http.MethodGet, "/api/connections/"+createdConn.ID.String()+"/repositories", "")
	if status != http.StatusOK || !strings.Contains(string(body), "acme/squash-app") {
		t.Fatalf("GET /connections/{id}/repositories = %d: %s", status, body)
	}

	// Save-time key_prefix validation enforces D22 (2-10 lowercase alnum, leading letter).
	for _, badPrefix := range []string{"a", "abcdefghijk", "my-app", "my_app", "1ab"} {
		status, body = doReq(adminTok, http.MethodPost, "/api/repositories", `{
			"connection_id": "`+createdConn.ID.String()+`",
			"full_name": "acme/squash-app",
			"base_branch": "main",
			"key_prefix": "`+badPrefix+`"
		}`)
		if status != http.StatusBadRequest || !strings.Contains(string(body), "2-10 lowercase letters or digits") {
			t.Fatalf("POST /api/repositories (bad key_prefix=%q) = %d: %s", badPrefix, status, body)
		}
	}

	// Save-time capability check rejects rebase on Bitbucket.
	status, body = doReq(adminTok, http.MethodPost, "/api/repositories", `{
		"connection_id": "`+createdConn.ID.String()+`",
		"full_name": "acme/rebase-app",
		"base_branch": "main",
		"key_prefix": "reb"
	}`)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "rebase") {
		t.Fatalf("POST /api/repositories (unsupported rebase) = %d: %s", status, body)
	}

	// Compatible repo succeeds and returns warnings (annotated tags for release.agent).
	status, body = doReq(adminTok, http.MethodPost, "/api/repositories", `{
		"connection_id": "`+createdConn.ID.String()+`",
		"full_name": "acme/squash-app",
		"base_branch": "main",
		"key_prefix": "sqh"
	}`)
	if status != http.StatusCreated {
		t.Fatalf("POST /api/repositories = %d: %s", status, body)
	}
	var createdRepo struct {
		ID       uuid.UUID `json:"id"`
		Warnings []string  `json:"warnings"`
	}
	if err := json.Unmarshal(body, &createdRepo); err != nil {
		t.Fatal(err)
	}
	if len(createdRepo.Warnings) == 0 {
		t.Fatalf("expected provider capability warnings, got none: %s", body)
	}
	// M12 (D158): a project that asks for preview checks on a provider without commit statuses is told.
	if !strings.Contains(strings.Join(createdRepo.Warnings, "\n"), "previewChecks has no effect") {
		t.Errorf("warnings = %q; want one saying previewChecks has no effect on bitbucket", createdRepo.Warnings)
	}

	// GET /api/projects now includes the new project with provider metadata.
	status, body = doReq(adminTok, http.MethodGet, "/api/projects", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"provider":"bitbucket"`) {
		t.Fatalf("GET /api/projects = %d: %s", status, body)
	}

	// Deleting connection while repo exists returns 409 Conflict.
	if status, _ := doReq(adminTok, http.MethodDelete, "/api/connections/"+createdConn.ID.String(), ""); status != http.StatusConflict {
		t.Fatalf("DELETE in-use connection = %d, want 409", status)
	}

	// Delete repository, then delete connection.
	if status, body := doReq(adminTok, http.MethodDelete, "/api/repositories/"+createdRepo.ID.String(), ""); status != http.StatusNoContent {
		t.Fatalf("DELETE /api/repositories = %d: %s", status, body)
	}
	if status, body := doReq(adminTok, http.MethodDelete, "/api/connections/"+createdConn.ID.String(), ""); status != http.StatusNoContent {
		t.Fatalf("DELETE /api/connections = %d: %s", status, body)
	}

	// D181: every change is recorded with who made it, and the record outlives
	// the repository and the connection.
	if status, _ := doReq(memberTok, http.MethodGet, "/api/settings/changes", ""); status != http.StatusForbidden {
		t.Fatalf("member GET /api/settings/changes = %d, want 403", status)
	}
	status, body = doReq(adminTok, http.MethodGet, "/api/settings/changes", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/settings/changes = %d: %s", status, body)
	}
	var changes []struct {
		Kind    string         `json:"kind"`
		Subject string         `json:"subject"`
		Actor   string         `json:"actor"`
		Detail  map[string]any `json:"detail"`
	}
	if err := json.Unmarshal(body, &changes); err != nil {
		t.Fatal(err)
	}
	byKind := map[string]int{}
	for _, c := range changes {
		byKind[c.Kind]++
		if c.Actor != "admin" {
			t.Errorf("change %s actor = %q, want admin", c.Kind, c.Actor)
		}
		if c.Kind == "repository.deleted" && (c.Subject != "acme/squash-app" || len(c.Detail["projects"].([]any)) != 1) {
			t.Errorf("repository.deleted = %+v, want the full name and its project", c)
		}
	}
	for _, kind := range []string{"connection.created", "repository.created", "repository.deleted", "connection.deleted"} {
		if byKind[kind] != 1 {
			t.Errorf("changes of kind %s = %d, want 1 (all: %v)", kind, byKind[kind], byKind)
		}
	}
	if len(changes) == 0 || changes[0].Kind != "connection.deleted" {
		t.Errorf("newest change = %+v, want connection.deleted first", changes)
	}
}

// A connection and a repository tell when a delivery was last accepted (D155).
func TestConnectionsShowLastWebhookDelivery(t *testing.T) {
	st := storetest.New(t)
	_, tok := createUserWithToken(t, st, "admin", "secret-pass-1", domain.PresetAdmin)
	mux := http.NewServeMux()
	(&Server{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "App", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc")})
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"acme/hit", "acme/quiet"} {
		if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: name,
			ProjectName: name, ProjectKeyPrefix: "wh" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}

	get := func(path string, into any) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, b)
		}
	}
	var cs []struct {
		Last *time.Time `json:"webhook_last_delivery_at"`
	}
	get("/api/connections", &cs)
	if len(cs) != 1 || cs[0].Last != nil {
		t.Fatalf("before a delivery = %+v; want no timestamp", cs)
	}

	if _, err := st.RecordWebhookDelivery(t.Context(), store.WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub,
		DeliveryID: "d1", Hints: []domain.ProviderHint{{Repo: "acme/hit", Kind: domain.HintIssue, Number: 1}}}); err != nil {
		t.Fatal(err)
	}
	get("/api/connections", &cs)
	if len(cs) != 1 || cs[0].Last == nil || time.Since(*cs[0].Last) > time.Minute {
		t.Errorf("connection after a delivery = %+v; want a recent timestamp", cs)
	}
	var rs []struct {
		FullName string     `json:"full_name"`
		Last     *time.Time `json:"webhook_last_delivery_at"`
	}
	get("/api/repositories", &rs)
	if len(rs) != 2 {
		t.Fatalf("repositories = %+v", rs)
	}
	for _, r := range rs {
		if (r.FullName == "acme/hit") != (r.Last != nil) {
			t.Errorf("repository %s last delivery = %v", r.FullName, r.Last)
		}
	}
}

// linearTracker is a tracker connection's tracker that keeps sub-issues.
type linearTracker struct{ trackertest.Base }

func (linearTracker) Kind() tracker.Kind { return tracker.KindLinear }

// D213 (1), D234 (7): a project that takes its issues from a tracker connection
// is checked against that tracker's issue relations; a git host project is not.
func TestTrackerRelationsOfAProject(t *testing.T) {
	srv := &Server{Trackers: trackertest.Resolver{Tracker: linearTracker{trackertest.Base{ScopeName: "FL", Caps: tracker.Capabilities{SubIssues: true}}}}}
	got := srv.trackerRelations(t.Context(), uuid.New())
	if got == nil || got.Name != "linear" || !got.SubIssues {
		t.Errorf("relations = %+v, want linear with sub-issues", got)
	}
	srv = &Server{Trackers: trackertest.Resolver{Tracker: trackertest.Base{ScopeName: "o/r"}}}
	if got := srv.trackerRelations(t.Context(), uuid.New()); got != nil {
		t.Errorf("a git host project has relations %+v, want none: the host's own check applies", got)
	}
	srv = &Server{}
	if got := srv.trackerRelations(t.Context(), uuid.New()); got != nil {
		t.Errorf("without a tracker: %+v, want none", got)
	}
}
