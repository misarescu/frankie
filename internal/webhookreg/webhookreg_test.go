package webhookreg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/gitlab"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// hostFake is a provider's hooks API: hooks by repository, and a repository
// that forbids creating them.
type hostFake struct {
	mu        sync.Mutex
	hooks     map[string][]map[string]any // repo -> hooks as sent
	forbidden map[string]bool
	nextID    int
	gitlab    bool
}

func (h *hostFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	path := r.URL.EscapedPath()
	repo, rest := "", ""
	if h.gitlab {
		p := strings.TrimPrefix(path, "/api/v4/projects/")
		repo, rest, _ = strings.Cut(p, "/hooks")
		repo = strings.ReplaceAll(repo, "%2F", "/")
	} else {
		p := strings.TrimPrefix(path, "/repos/")
		owner, p, _ := strings.Cut(p, "/")
		name, rest2, _ := strings.Cut(p, "/hooks")
		repo, rest = owner+"/"+name, rest2
	}
	if h.forbidden[repo] {
		http.Error(w, `{"message":"Resource not accessible"}`, http.StatusForbidden)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(h.hooks[repo])
	case http.MethodPost:
		h.nextID++
		body["id"] = h.nextID
		h.hooks[repo] = append(h.hooks[repo], body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": h.nextID})
	default: // PATCH, PUT
		id := strings.TrimPrefix(rest, "/")
		for i, hk := range h.hooks[repo] {
			if idString(hk["id"]) == id {
				body["id"] = hk["id"]
				h.hooks[repo][i] = body
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 0})
	}
}

func idString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// secretOf is the secret the fake host holds for the repository's only hook.
func (h *hostFake) secretOf(t *testing.T, repo string) string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.hooks[repo]) != 1 {
		t.Fatalf("%s has %d hooks, want 1", repo, len(h.hooks[repo]))
	}
	hk := h.hooks[repo][0]
	if h.gitlab {
		return hk["token"].(string)
	}
	return hk["config"].(map[string]any)["secret"].(string)
}

type staticProviders map[uuid.UUID]connectors.Provider

func (s staticProviders) ProviderForRecord(c store.GitConnectionRecord) (connectors.Provider, error) {
	if p, ok := s[c.ID]; ok {
		return p, nil
	}
	return nil, errors.New("no provider")
}

type rig struct {
	reg    *Registrar
	st     *store.Store
	gh, gl *hostFake
	ghConn store.GitConnectionRecord
	glConn store.GitConnectionRecord
}

func newRig(t *testing.T, publicURL string) *rig {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{st: st,
		gh: &hostFake{hooks: map[string][]map[string]any{}, forbidden: map[string]bool{}},
		gl: &hostFake{hooks: map[string][]map[string]any{}, forbidden: map[string]bool{}, gitlab: true}}
	ghSrv, glSrv := httptest.NewServer(r.gh), httptest.NewServer(r.gl)
	t.Cleanup(ghSrv.Close)
	t.Cleanup(glSrv.Close)
	mk := func(name string, p domain.GitProviderKind, auth domain.ConnectionAuthType, repos ...string) store.GitConnectionRecord {
		in := store.NewGitConnection{Name: name, Provider: p, AuthType: auth, EncryptedCredential: []byte("enc")}
		if auth == domain.AuthTypeGitHubApp {
			id := int64(1)
			in.AppID, in.InstallationID = &id, &id
		}
		c, err := st.CreateGitConnection(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		for i, repo := range repos {
			prefix := name + string(rune('a'+i))
			if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: c.ID, FullName: repo, ProjectName: repo, ProjectKeyPrefix: strings.ToLower(prefix)}); err != nil {
				t.Fatal(err)
			}
		}
		c, err = st.GetGitConnection(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	r.ghConn = mk("gh", domain.GitProviderGitHub, domain.AuthTypeToken, "acme/widgets", "acme/gadgets")
	r.glConn = mk("gl", domain.GitProviderGitLab, domain.AuthTypeToken, "grp/widgets")
	app := mk("ghapp", domain.GitProviderGitHub, domain.AuthTypeGitHubApp, "app/repo")
	bb := mk("bb", domain.GitProviderBitbucket, domain.AuthTypeToken, "ws/repo")
	r.reg = &Registrar{Store: st, Secrets: box, PublicURL: publicURL, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Providers: staticProviders{
			r.ghConn.ID: github.NewClient("pat", ghSrv.URL),
			r.glConn.ID: gitlab.NewClient("pat", glSrv.URL, ""),
			app.ID:      github.NewClient("pat", ghSrv.URL),
			bb.ID:       github.NewClient("pat", ghSrv.URL),
		}}
	return r
}

func TestRegisterCreatesThenUpdates(t *testing.T) {
	r := newRig(t, "https://hooks.example.com/")
	ctx := t.Context()

	res, err := r.reg.Register(ctx, r.ghConn)
	if err != nil || len(res) != 2 {
		t.Fatalf("Register = %+v, %v; want a result per repository", res, err)
	}
	for _, x := range res {
		if x.Status != store.WebhookRegistered || !x.Created || x.HookID == "" {
			t.Errorf("first registration of %s = %+v, want created", x.FullName, x)
		}
	}
	first := r.gh.secretOf(t, "acme/widgets")
	if first == "" || first != r.gh.secretOf(t, "acme/gadgets") {
		t.Errorf("the repositories of one connection share its secret, got %q", first)
	}
	hk := r.gh.hooks["acme/widgets"][0]["config"].(map[string]any)
	if hk["url"] != "https://hooks.example.com/hooks/"+r.ghConn.ID.String() {
		t.Errorf("hook URL = %v, want <publicURL>/hooks/<connection id>", hk["url"])
	}

	// Again: nothing is created, the secret is the same.
	res, err = r.reg.Register(ctx, r.ghConn)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range res {
		if x.Status != store.WebhookRegistered || x.Created {
			t.Errorf("second registration of %s = %+v, want updated", x.FullName, x)
		}
	}
	if len(r.gh.hooks["acme/widgets"]) != 1 || r.gh.secretOf(t, "acme/widgets") != first {
		t.Error("registering twice duplicated the hook or changed the secret")
	}

	// The store keeps the last result per repository for Settings.
	got, _ := r.st.ListRepositoryWebhooks(ctx)
	if len(got) != 2 {
		t.Errorf("stored results = %+v, want 2", got)
	}
}

func TestRegisterGitLab(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	res, err := r.reg.Register(t.Context(), r.glConn)
	if err != nil || len(res) != 1 || !res[0].Created {
		t.Fatalf("Register = %+v, %v", res, err)
	}
	if r.gl.secretOf(t, "grp/widgets") == "" {
		t.Error("gitlab hook has no token")
	}
}

// A credential lacking permission on one repository is that repository's error.
func TestRegisterReportsPerRepositoryErrors(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	r.gh.forbidden["acme/gadgets"] = true
	res, err := r.reg.Register(t.Context(), r.ghConn)
	if err != nil {
		t.Fatalf("Register failed as a whole: %v", err)
	}
	by := map[string]RepoResult{}
	for _, x := range res {
		by[x.FullName] = x
	}
	if by["acme/widgets"].Status != store.WebhookRegistered {
		t.Errorf("widgets = %+v, want registered", by["acme/widgets"])
	}
	if g := by["acme/gadgets"]; g.Status != store.WebhookError || !strings.Contains(g.Message, "403") {
		t.Errorf("gadgets = %+v, want a 403 error", g)
	}
	stored, _ := r.st.ListRepositoryWebhooks(t.Context())
	var errs int
	for _, s := range stored {
		if s.Status == store.WebhookError && strings.Contains(s.Message, "403") {
			errs++
		}
	}
	if errs != 1 {
		t.Errorf("stored %d error results, want 1: %+v", errs, stored)
	}

	// Once the permission is there, the next call fixes the repository.
	delete(r.gh.forbidden, "acme/gadgets")
	if _, err := r.reg.Register(t.Context(), r.ghConn); err != nil {
		t.Fatal(err)
	}
	stored, _ = r.st.ListRepositoryWebhooks(t.Context())
	for _, s := range stored {
		if s.Status != store.WebhookRegistered || s.Message != "" {
			t.Errorf("after the fix: %+v", s)
		}
	}
}

func TestRotateRegistersWithTheNewSecret(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	if _, err := r.reg.Register(t.Context(), r.ghConn); err != nil {
		t.Fatal(err)
	}
	old := r.gh.secretOf(t, "acme/widgets")
	rot, err := r.reg.Rotate(t.Context(), r.ghConn)
	if err != nil || rot.RegisterError != "" || len(rot.Repositories) != 2 {
		t.Fatalf("Rotate = %+v, %v", rot, err)
	}
	if rot.Secret == "" || rot.Secret == old {
		t.Errorf("rotated secret = %q, old %q; want a new one", rot.Secret, old)
	}
	if got := r.gh.secretOf(t, "acme/widgets"); got != rot.Secret {
		t.Error("the provider's hook still has the old secret")
	}
	stored, _ := r.st.GetWebhookSecret(t.Context(), r.ghConn.ID)
	plain, err := r.reg.Secrets.Decrypt(stored.Encrypted)
	if err != nil || string(plain) != rot.Secret {
		t.Error("the stored secret is not the rotated one")
	}
	if len(r.gh.hooks["acme/widgets"]) != 1 {
		t.Error("rotating duplicated the hook")
	}
}

func TestRotateWithoutAPublicURLStillStoresTheSecret(t *testing.T) {
	r := newRig(t, "")
	rot, err := r.reg.Rotate(t.Context(), r.ghConn)
	if err != nil || rot.Secret == "" || !strings.Contains(rot.RegisterError, "publicURL") {
		t.Fatalf("Rotate = %+v, %v; want a secret and a register error naming webhooks.publicURL", rot, err)
	}
	if stored, _ := r.st.GetWebhookSecret(t.Context(), r.ghConn.ID); len(stored.Encrypted) == 0 {
		t.Error("secret not stored")
	}
	if _, err := r.reg.Register(t.Context(), r.ghConn); !errors.Is(err, ErrNoPublicURL) {
		t.Errorf("Register without publicURL err = %v, want ErrNoPublicURL", err)
	}
	if got := r.reg.DeliveryURL(r.ghConn.ID); got != "" {
		t.Errorf("DeliveryURL = %q, want empty", got)
	}
}

func TestBitbucketAndAppsAreNotRegistered(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	conns, _ := r.st.ListGitConnections(t.Context())
	for _, c := range conns {
		switch c.Name {
		case "bb":
			if _, err := r.reg.Register(t.Context(), c); !errors.Is(err, ErrUnsupported) {
				t.Errorf("bitbucket Register err = %v, want ErrUnsupported", err)
			}
			if _, err := r.reg.Rotate(t.Context(), c); !errors.Is(err, ErrUnsupported) {
				t.Errorf("bitbucket Rotate err = %v, want ErrUnsupported", err)
			}
		case "ghapp":
			if _, err := r.reg.Register(t.Context(), c); err == nil {
				t.Error("a GitHub App connection was registered per repository")
			}
			rot, err := r.reg.Rotate(t.Context(), c)
			if err != nil || rot.Secret == "" || rot.RegisterError == "" {
				t.Errorf("app Rotate = %+v, %v; want a secret to set in the App and an explanation", rot, err)
			}
		}
	}
}

// D155: with a public URL, the control plane makes every connection it can
// register ready without anyone asking.
func TestReconcileRegistersEveryConnection(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		r.gh.secretOf(t, repo)
	}
	r.gl.secretOf(t, "grp/widgets")
	conns, _ := r.st.ListGitConnections(t.Context())
	for _, c := range conns {
		want := c.Name == "gh" || c.Name == "gl"
		if c.WebhookSecretSet() != want {
			t.Errorf("connection %s secret set = %v, want %v", c.Name, c.WebhookSecretSet(), want)
		}
	}
	// A second pass changes nothing.
	before := r.gh.secretOf(t, "acme/widgets")
	if err := r.reg.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.gh.secretOf(t, "acme/widgets") != before || len(r.gh.hooks["acme/widgets"]) != 1 {
		t.Error("the second pass rotated the secret or duplicated a hook")
	}
}

func TestReconcileNeedsAPublicURL(t *testing.T) {
	r := newRig(t, "")
	if err := r.reg.Reconcile(t.Context()); !errors.Is(err, ErrNoPublicURL) {
		t.Errorf("Reconcile err = %v, want ErrNoPublicURL", err)
	}
}

func TestRunReconcilesOnStart(t *testing.T) {
	r := newRig(t, "https://hooks.example.com")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.reg.Run(ctx, time.Hour)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := r.st.ListRepositoryWebhooks(t.Context()); len(got) == 3 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Run did not register the webhooks on start")
}
