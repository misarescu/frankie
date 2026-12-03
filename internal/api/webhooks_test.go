package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/webhookreg"
)

// fakeGitHubHooks is GitHub's repository hooks API for the repositories it knows.
type fakeGitHubHooks struct {
	mu        sync.Mutex
	secrets   map[string]string // repo -> secret of its hook
	forbidden map[string]bool
	lastConn  string
}

func (f *fakeGitHubHooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	if len(parts) < 3 || parts[2] != "hooks" {
		http.NotFound(w, r)
		return
	}
	repo := parts[0] + "/" + parts[1]
	if f.forbidden[repo] {
		http.Error(w, `{"message":"Resource not accessible by personal access token"}`, http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if _, ok := f.secrets[repo]; ok {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 5, "config": map[string]any{"url": f.urlOf(r)}}})
			return
		}
		_, _ = w.Write([]byte(`[]`))
	default:
		var body struct {
			Config map[string]any `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.secrets[repo], _ = body.Config["secret"].(string)
		_, _ = w.Write([]byte(`{"id":5}`))
	}
}

func (f *fakeGitHubHooks) urlOf(*http.Request) string {
	return "https://hooks.example.com/hooks/" + f.lastConn
}

func (f *fakeGitHubHooks) secret(repo string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[repo]
}

// D155: the admin API rotates a connection's secret and registers its
// repositories' webhooks with the connection's own credential.
func TestWebhookAdminAPI(t *testing.T) {
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok := createUserWithToken(t, st, "admin", "secret-pass-1", domain.PresetAdmin)
	_, memberTok := createUserWithToken(t, st, "member", "secret-pass-2", domain.PresetMember)

	hooks := &fakeGitHubHooks{secrets: map[string]string{}, forbidden: map[string]bool{"acme/locked": true}}
	ghSrv := httptest.NewServer(hooks)
	defer ghSrv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rtr := router.New(st, box, nil)
	reg := &webhookreg.Registrar{Store: st, Providers: rtr, Secrets: box, PublicURL: "https://hooks.example.com", Log: log}
	mux := http.NewServeMux()
	(&Server{Store: st, Log: log, Router: rtr, Secrets: box, Webhooks: reg}).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	doReq := func(tok, method, path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, bytes.NewReader(nil))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, data
	}

	enc, _ := box.Encrypt([]byte("pat"))
	gh, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, BaseURL: ghSrv.URL, APIURL: ghSrv.URL, EncryptedCredential: enc})
	if err != nil {
		t.Fatal(err)
	}
	hooks.lastConn = gh.ID.String()
	for i, repo := range []string{"acme/widgets", "acme/locked"} {
		if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: gh.ID, FullName: repo,
			ProjectName: repo, ProjectKeyPrefix: "gh" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}
	bb, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "Bitbucket", Provider: domain.GitProviderBitbucket,
		AuthType: domain.AuthTypeToken, EncryptedCredential: enc})
	if err != nil {
		t.Fatal(err)
	}

	base := "/api/connections/" + gh.ID.String()
	for _, p := range []string{"/webhook-secret", "/webhooks/register"} {
		if status, _ := doReq(memberTok, http.MethodPost, base+p); status != http.StatusForbidden {
			t.Errorf("member POST %s = %d, want 403", p, status)
		}
	}
	if status, _ := doReq(adminTok, http.MethodPost, "/api/connections/"+uuid.NewString()+"/webhooks/register"); status != http.StatusNotFound {
		t.Errorf("unknown connection = %d, want 404", status)
	}
	for _, p := range []string{"/webhook-secret", "/webhooks/register"} {
		if status, _ := doReq(adminTok, http.MethodPost, "/api/connections/"+bb.ID.String()+p); status != http.StatusUnprocessableEntity {
			t.Errorf("bitbucket POST %s = %d, want 422", p, status)
		}
	}

	var before []struct {
		ID               uuid.UUID `json:"id"`
		WebhookSupported bool      `json:"webhook_supported"`
		WebhookSecretSet bool      `json:"webhook_secret_set"`
		WebhookURL       string    `json:"webhook_url"`
		WebhookAutomatic bool      `json:"webhook_automatic"`
	}
	_, body := doReq(adminTok, http.MethodGet, "/api/connections")
	if err := json.Unmarshal(body, &before); err != nil {
		t.Fatal(err)
	}
	for _, c := range before {
		switch c.ID {
		case gh.ID:
			if !c.WebhookSupported || c.WebhookSecretSet || c.WebhookURL != "https://hooks.example.com/hooks/"+gh.ID.String() || !c.WebhookAutomatic {
				t.Errorf("github connection before = %+v", c)
			}
		case bb.ID:
			if c.WebhookSupported || c.WebhookURL != "" {
				t.Errorf("bitbucket connection = %+v, want no webhook support", c)
			}
		}
	}

	// Register now: the repository the credential cannot reach is its own error.
	status, body := doReq(adminTok, http.MethodPost, base+"/webhooks/register")
	if status != http.StatusOK {
		t.Fatalf("register = %d: %s", status, body)
	}
	var out struct {
		DeliveryURL  string `json:"delivery_url"`
		Repositories []struct {
			FullName string `json:"full_name"`
			Status   string `json:"status"`
			Message  string `json:"message"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.DeliveryURL != "https://hooks.example.com/hooks/"+gh.ID.String() || len(out.Repositories) != 2 {
		t.Fatalf("register response = %s", body)
	}
	for _, r := range out.Repositories {
		switch r.FullName {
		case "acme/widgets":
			if r.Status != "registered" {
				t.Errorf("widgets = %+v", r)
			}
		case "acme/locked":
			if r.Status != "error" || !strings.Contains(r.Message, "403") {
				t.Errorf("locked = %+v, want a 403 error", r)
			}
		}
	}
	if strings.Contains(string(body), `"secret"`) {
		t.Errorf("registering showed the secret: %s", body)
	}
	first := hooks.secret("acme/widgets")
	if first == "" {
		t.Fatal("no hook was registered at the provider")
	}

	// Settings reads the last result per repository and whether a secret is set.
	_, body = doReq(adminTok, http.MethodGet, "/api/repositories")
	var repos []struct {
		FullName string `json:"full_name"`
		Webhook  *struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"webhook"`
	}
	if err := json.Unmarshal(body, &repos); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, r := range repos {
		if r.Webhook == nil {
			continue
		}
		seen++
		if (r.FullName == "acme/locked") != (r.Webhook.Status == "error") {
			t.Errorf("repository %s webhook = %+v", r.FullName, r.Webhook)
		}
	}
	if seen != 2 {
		t.Errorf("%d repositories show a webhook result, want 2", seen)
	}
	_, body = doReq(adminTok, http.MethodGet, "/api/connections")
	if !strings.Contains(string(body), `"webhook_secret_set":true`) || strings.Contains(string(body), first) {
		t.Errorf("connections after registering: %s", body)
	}

	// Rotate: a new secret, shown once, and the hook updated with it.
	status, body = doReq(adminTok, http.MethodPost, base+"/webhook-secret")
	if status != http.StatusOK {
		t.Fatalf("rotate = %d: %s", status, body)
	}
	var rot struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(body, &rot)
	if rot.Secret == "" || rot.Secret == first || hooks.secret("acme/widgets") != rot.Secret {
		t.Errorf("rotate: secret %q, old %q, provider's %q", rot.Secret, first, hooks.secret("acme/widgets"))
	}
	if _, body = doReq(adminTok, http.MethodGet, "/api/connections"); strings.Contains(string(body), rot.Secret) {
		t.Error("the secret is readable after it was shown once")
	}
}

// Without webhooks.publicURL, registering is refused and rotating still hands
// out the secret for the provider's settings.
func TestWebhookAdminAPIWithoutPublicURL(t *testing.T) {
	st := storetest.New(t)
	box, _ := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	_, adminTok := createUserWithToken(t, st, "admin", "secret-pass-1", domain.PresetAdmin)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rtr := router.New(st, box, nil)
	mux := http.NewServeMux()
	(&Server{Store: st, Log: log, Router: rtr, Secrets: box,
		Webhooks: &webhookreg.Registrar{Store: st, Providers: rtr, Secrets: box, Log: log}}).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	enc, _ := box.Encrypt([]byte("pat"))
	gl, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitLab", Provider: domain.GitProviderGitLab,
		AuthType: domain.AuthTypeToken, EncryptedCredential: enc})
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/connections/"+gl.ID.String()+path, nil)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if status, body := post("/webhooks/register"); status != http.StatusConflict || !strings.Contains(body, "publicURL") {
		t.Errorf("register = %d %s, want 409 naming webhooks.publicURL", status, body)
	}
	status, body := post("/webhook-secret")
	if status != http.StatusOK || !strings.Contains(body, `"secret":"`) || !strings.Contains(body, "register_error") {
		t.Errorf("rotate = %d %s, want a secret and a register_error", status, body)
	}
}
