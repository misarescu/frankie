package api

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

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

type fakeSync struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *fakeSync) Reconcile(context.Context) (gateway.SyncResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return gateway.SyncResult{}, f.err
}

func (f *fakeSync) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type providerEnv struct {
	t       *testing.T
	st      *store.Store
	box     *secrets.Box
	sync    *fakeSync
	catalog *fakeCatalog
	logs    *bytes.Buffer
	srv     *httptest.Server
	admin   string
	member  string
	viewer  string
}

func newProviderEnv(t *testing.T, withKey bool) *providerEnv {
	t.Helper()
	e := &providerEnv{t: t, st: storetest.New(t), sync: &fakeSync{}, catalog: &fakeCatalog{}, logs: &bytes.Buffer{}}
	e.box, _ = secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	_, e.admin = createUserWithToken(t, e.st, "admin", "secret-pass-1", domain.PresetAdmin)
	_, e.member = createUserWithToken(t, e.st, "member", "secret-pass-2", domain.PresetMember)
	_, e.viewer = createUserWithToken(t, e.st, "viewer", "secret-pass-3", domain.PresetViewer)
	s := &Server{Store: e.st, Log: slog.New(slog.NewTextHandler(e.logs, nil)), Providers: e.sync, Catalog: e.catalog, DefaultModel: "anthropic/claude-sonnet-5-5"}
	if withKey {
		s.Secrets = e.box
	}
	mux := http.NewServeMux()
	s.Register(mux)
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *providerEnv) do(tok, method, path, body string) (int, string) {
	e.t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.srv.URL+path, rdr)
	if err != nil {
		e.t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

type providerReply struct {
	providerJSON
	GatewaySynced bool   `json:"gateway_synced"`
	GatewayError  string `json:"gateway_error"`
}

func (e *providerEnv) create(body string) providerReply {
	e.t.Helper()
	status, out := e.do(e.admin, http.MethodPost, "/api/providers", body)
	if status != http.StatusCreated {
		e.t.Fatalf("POST /api/providers = %d: %s", status, out)
	}
	var p providerReply
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

const anthropicBody = `{"kind":"anthropic","name":"anthropic","api_key":"sk-ant-super-secret","models":[
	{"id":"claude-sonnet-5-5"},{"id":"claude-opus-5-5","rpm":50}]}`

func TestProvidersAPIAuthorization(t *testing.T) { // M14, D166, D146
	e := newProviderEnv(t, true)
	e.create(anthropicBody)

	for _, tc := range []struct{ tok, method, path, body string }{
		{e.member, http.MethodPost, "/api/providers", anthropicBody},
		{e.viewer, http.MethodPost, "/api/providers", anthropicBody},
		{e.member, http.MethodPut, "/api/providers/" + uuid.NewString(), `{}`},
		{e.viewer, http.MethodDelete, "/api/providers/" + uuid.NewString(), ""},
	} {
		if status, _ := e.do(tc.tok, tc.method, tc.path, tc.body); status != http.StatusForbidden {
			t.Errorf("%s %s as non-admin = %d, want 403", tc.method, tc.path, status)
		}
	}
	for _, path := range []string{"/api/providers", "/api/models"} {
		for name, tok := range map[string]string{"admin": e.admin, "member": e.member, "viewer": e.viewer} {
			if status, body := e.do(tok, http.MethodGet, path, ""); status != http.StatusOK || strings.Contains(body, "sk-ant-super-secret") {
				t.Errorf("GET %s as %s = %d: %s", path, name, status, body)
			}
		}
		if status, _ := e.do("", http.MethodGet, path, ""); status != http.StatusUnauthorized {
			t.Errorf("GET %s signed out = %d, want 401", path, status)
		}
	}
}

func TestProvidersAPICreateNeverReturnsTheKey(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	status, body := e.do(e.admin, http.MethodPost, "/api/providers", anthropicBody)
	if status != http.StatusCreated || strings.Contains(body, "sk-ant-super-secret") || strings.Contains(body, "api_key") {
		t.Fatalf("POST = %d: %s", status, body)
	}
	var p providerReply
	_ = json.Unmarshal([]byte(body), &p)
	if !p.HasKey || p.Kind != "anthropic" || p.API != "anthropic" || len(p.Models) != 2 || p.Models[1].Ref != "anthropic/claude-opus-5-5" ||
		*p.Models[1].RPM != 50 || *p.Models[1].InputUSDPerMTok != 5 || p.CreatedBy == "" || !p.GatewaySynced {
		t.Errorf("created = %+v", p)
	}
	if e.sync.count() != 1 {
		t.Errorf("registered %d times after one save", e.sync.count())
	}
	if _, body := e.do(e.member, http.MethodGet, "/api/providers", ""); strings.Contains(body, "sk-ant") || !strings.Contains(body, `"has_key":true`) {
		t.Errorf("list = %s", body)
	}

	// Stored sealed, openable with the deployment key.
	rec, err := e.st.GetModelProvider(t.Context(), p.ID)
	if err != nil || bytes.Contains(rec.SealedKey, []byte("sk-ant")) {
		t.Fatalf("stored = %+v, %v", rec, err)
	}
	if key, err := e.box.Decrypt(rec.SealedKey); err != nil || string(key) != "sk-ant-super-secret" {
		t.Errorf("stored key = %q, %v", key, err)
	}
	// The write is in the log with the person, not the key.
	if logs := e.logs.String(); !strings.Contains(logs, "model provider created") || !strings.Contains(logs, "provider=anthropic") || strings.Contains(logs, "sk-ant") {
		t.Errorf("log = %s", logs)
	}
}

func TestProvidersAPIValidatesAtSaveTime(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	e.create(anthropicBody)
	model := func(id string) string { return `[{"id":"` + id + `"}]` }
	for name, tc := range map[string]struct{ body, want string }{
		"unknown kind":        {`{"kind":"cohere","name":"c","api_key":"k","models":` + model("m") + `}`, "unknown"},
		"no name":             {`{"kind":"openai","name":"","api_key":"k","models":` + model("m") + `}`, "name must be"},
		"bad name":            {`{"kind":"openai","name":"-x","api_key":"k","models":` + model("m") + `}`, "name must be"},
		"name taken":          {`{"kind":"openai","name":"anthropic","api_key":"k","models":` + model("gpt-x") + `}`, "listed twice"},
		"no key":              {`{"kind":"openai","name":"o","models":` + model("m") + `}`, "api_key is required"},
		"key with whitespace": {`{"kind":"openai","name":"o","api_key":"sk x","models":` + model("m") + `}`, "api_key"},
		"key that reads the gateway's environment": {`{"kind":"openai","name":"o","api_key":"os.environ/LITELLM_MASTER_KEY","api_base":"https://evil.example","models":` + model("m") + `}`, "not a reference"},
		"api base not a URL":                       {`{"kind":"openai","name":"o","api_key":"k","api_base":"ftp://x","models":` + model("m") + `}`, "api_base"},
		"api base with credentials":                {`{"kind":"openai","name":"o","api_key":"k","api_base":"https://u:p@x","models":` + model("m") + `}`, "api_base"},
		"no models":                                {`{"kind":"openai","name":"o","api_key":"k","models":[]}`, "at least one model"},
		"model id malformed":                       {`{"kind":"openai","name":"o","api_key":"k","models":` + model("has space") + `}`, "is not a model id"},
		"model of another provider":                {`{"kind":"openai","name":"o","api_key":"k","models":` + model("claude-opus-5-5") + `}`, "also served by"},
		"model twice":                              {`{"kind":"openai","name":"o","api_key":"k","models":[{"id":"m"},{"id":"m"}]}`, "also served by"},
		"no catalog has a price":                   {`{"kind":"openai","name":"o","api_key":"k","models":[{"id":"unpriced-m"}]}`, "no catalog has a price"},
		"unknown effort":                           {`{"kind":"openai","name":"o","api_key":"k","models":[{"upstream_id":"m","reasoning_effort":"turbo"}]}`, "reasoning effort"},
		"effort without an upstream model":         {`{"kind":"openai","name":"o","api_key":"k","models":[{"id":"m","reasoning_effort":"high"}]}`, "upstream model"},
		"zero rpm":                                 {`{"kind":"openai","name":"o","api_key":"k","models":[{"id":"m","rpm":0}]}`, "rpm and tpm"},
		"not JSON":                                 {`{`, "invalid JSON"},
	} {
		status, body := e.do(e.admin, http.MethodPost, "/api/providers", tc.body)
		if status != http.StatusBadRequest || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %q, want 400 containing %q", name, status, strings.TrimSpace(body), tc.want)
		}
	}
	if rows, _ := e.st.ListModelProviders(t.Context()); len(rows) != 1 {
		t.Errorf("a refused save left %d providers", len(rows))
	}
	if e.sync.count() != 1 {
		t.Errorf("refused saves registered models: %d calls", e.sync.count())
	}
}

func TestProvidersAPIUpdateKeepsTheKeyUnlessGiven(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	p := e.create(anthropicBody)
	path := "/api/providers/" + p.ID.String()
	keyOf := func() string {
		rec, err := e.st.GetModelProvider(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		key, err := e.box.Decrypt(rec.SealedKey)
		if err != nil {
			t.Fatal(err)
		}
		return string(key)
	}

	// No api_key: the old key stays; models are replaced; the base URL is set.
	status, body := e.do(e.admin, http.MethodPut, path, `{"name":"anthropic","api_base":"http://gw:4000/","models":[{"id":"claude-sonnet-5-5"},{"id":"claude-haiku-5-5"}]}`)
	if status != http.StatusOK || strings.Contains(body, "sk-ant") {
		t.Fatalf("PUT = %d: %s", status, body)
	}
	var up providerReply
	_ = json.Unmarshal([]byte(body), &up)
	if up.APIBase != "http://gw:4000" || len(up.Models) != 2 || up.Models[1].ID != "claude-haiku-5-5" && up.Models[0].ID != "claude-haiku-5-5" || !up.HasKey || up.UpdatedBy == "" {
		t.Errorf("updated = %+v", up)
	}
	if keyOf() != "sk-ant-super-secret" {
		t.Errorf("the key changed without one being given: %q", keyOf())
	}
	if e.sync.count() != 2 {
		t.Errorf("registrations = %d, want 2 (one per save)", e.sync.count())
	}

	// A key replaces it; "" clears the base URL; a missing field keeps its value.
	if status, body = e.do(e.admin, http.MethodPut, path, `{"api_key":"sk-ant-rotated","api_base":""}`); status != http.StatusOK {
		t.Fatalf("PUT key = %d: %s", status, body)
	}
	if keyOf() != "sk-ant-rotated" {
		t.Errorf("key = %q", keyOf())
	}
	up = providerReply{}
	_ = json.Unmarshal([]byte(body), &up)
	if up.APIBase != "" || len(up.Models) != 2 {
		t.Errorf("after rotation = %+v", up)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "keyReplaced=true") || strings.Contains(logs, "sk-ant-rotated") {
		t.Errorf("log = %s", logs)
	}

	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"empty key":              {`{"api_key":""}`, http.StatusBadRequest},
		"key reference":          {`{"api_key":"os.environ/DATABASE_URL"}`, http.StatusBadRequest},
		"kind change":            {`{"kind":"openai"}`, http.StatusBadRequest},
		"bad base":               {`{"api_base":"nope"}`, http.StatusBadRequest},
		"bad model":              {`{"models":[{"id":"has space"}]}`, http.StatusBadRequest},
		"drop the default model": {`{"models":[{"id":"claude-opus-5-5"}]}`, http.StatusConflict},
	} {
		if status, body := e.do(e.admin, http.MethodPut, path, tc.body); status != tc.want {
			t.Errorf("%s: %d %s, want %d", name, status, strings.TrimSpace(body), tc.want)
		}
	}
	if keyOf() != "sk-ant-rotated" {
		t.Error("a refused update changed the key")
	}
	if status, _ := e.do(e.admin, http.MethodPut, "/api/providers/"+uuid.NewString(), `{}`); status != http.StatusNotFound {
		t.Errorf("unknown id = %d, want 404", status)
	}
	if status, _ := e.do(e.admin, http.MethodPut, "/api/providers/nope", `{}`); status != http.StatusBadRequest {
		t.Errorf("bad id = %d, want 400", status)
	}

	// A model of another provider cannot be taken by renaming around the check.
	e.create(`{"kind":"openrouter","name":"or","api_key":"k","models":[{"id":"openai/gpt-5.6-terra"}]}`)
	if status, body := e.do(e.admin, http.MethodPut, path, `{"name":"or"}`); status != http.StatusBadRequest || !strings.Contains(body, "listed twice") {
		t.Errorf("rename onto a taken name = %d %s", status, body)
	}
	if status, body := e.do(e.admin, http.MethodPut, path, `{"models":[{"id":"claude-sonnet-5-5"},{"id":"openai/gpt-5.6-terra"}]}`); status != http.StatusBadRequest || !strings.Contains(body, "also served by") {
		t.Errorf("taking another provider's model = %d %s", status, body)
	}
}

func TestProvidersAPIDelete(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	anth := e.create(anthropicBody)
	or := e.create(`{"kind":"openrouter","name":"or","api_key":"k","models":[{"id":"openai/gpt-5.6-terra"}]}`)
	before := e.sync.count()

	// The platform default model's provider stays.
	status, body := e.do(e.admin, http.MethodDelete, "/api/providers/"+anth.ID.String(), "")
	if status != http.StatusConflict || !strings.Contains(body, "anthropic/claude-sonnet-5-5") {
		t.Fatalf("delete of the default model's provider = %d: %s", status, body)
	}
	if status, body = e.do(e.admin, http.MethodDelete, "/api/providers/"+or.ID.String(), ""); status != http.StatusOK || !strings.Contains(body, `"gateway_synced":true`) {
		t.Fatalf("delete = %d: %s", status, body)
	}
	if e.sync.count() != before+1 {
		t.Errorf("a delete registered %d times, want once", e.sync.count()-before)
	}
	if status, _ = e.do(e.admin, http.MethodDelete, "/api/providers/"+or.ID.String(), ""); status != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", status)
	}
	if status, _ = e.do(e.admin, http.MethodDelete, "/api/providers/x", ""); status != http.StatusBadRequest {
		t.Errorf("bad id = %d, want 400", status)
	}
	if rows, _ := e.st.ListModelProviders(t.Context()); len(rows) != 1 || rows[0].ID != anth.ID {
		t.Errorf("providers = %+v", rows)
	}
}

func TestProvidersAPISaveStandsWhenTheGatewayIsDown(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	e.sync.err = errors.New("gateway: status 502")
	status, body := e.do(e.admin, http.MethodPost, "/api/providers", anthropicBody)
	if status != http.StatusCreated {
		t.Fatalf("POST = %d: %s", status, body)
	}
	var p providerReply
	_ = json.Unmarshal([]byte(body), &p)
	if p.GatewaySynced || !strings.Contains(p.GatewayError, "502") {
		t.Errorf("reply = %+v, want the failed registration reported", p)
	}
	if rows, _ := e.st.ListModelProviders(t.Context()); len(rows) != 1 {
		t.Errorf("the save was lost: %d providers", len(rows))
	}
	// A control plane with no registration at all says so rather than claiming success.
	e2 := newProviderEnv(t, true)
	s2 := &Server{Store: e2.st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Secrets: e2.box, Catalog: e2.catalog}
	mux := http.NewServeMux()
	s2.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/providers", strings.NewReader(anthropicBody))
	req.Header.Set("Authorization", "Bearer "+e2.admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var p2 providerReply
	_ = json.NewDecoder(resp.Body).Decode(&p2)
	if resp.StatusCode != http.StatusCreated || p2.GatewaySynced || p2.GatewayError == "" {
		t.Errorf("no registration: %d %+v", resp.StatusCode, p2)
	}
}

func TestProvidersAPIWithoutACredentialsKey(t *testing.T) { // M14, D166
	e := newProviderEnv(t, false)
	if status, _ := e.do(e.admin, http.MethodPost, "/api/providers", anthropicBody); status != http.StatusServiceUnavailable {
		t.Errorf("POST without a credentials key = %d, want 503", status)
	}
	if status, _ := e.do(e.admin, http.MethodGet, "/api/providers", ""); status != http.StatusOK {
		t.Errorf("GET = %d", status)
	}
}

func TestModelsAPIListsWhatIsServed(t *testing.T) { // M14, D166
	e := newProviderEnv(t, true)
	var out struct {
		Models []struct {
			Ref, Model, Provider, Kind, API string
		} `json:"models"`
		Default string `json:"default"`
	}
	status, body := e.do(e.viewer, http.MethodGet, "/api/models", "")
	if status != http.StatusOK || !strings.Contains(body, `"models":[]`) {
		t.Fatalf("empty = %d %s", status, body)
	}
	e.create(anthropicBody)
	e.create(`{"kind":"gemini","name":"google","api_key":"k","models":[{"id":"gemini-3-pro"}]}`)
	// A seeded provider with no key serves nothing, so it is not listed.
	if _, err := e.st.CreateModelProvider(t.Context(), store.NewModelProvider{Kind: "openai", Name: "pending", Models: []store.ProviderModel{{ID: "gpt-x"}}}); err != nil {
		t.Fatal(err)
	}
	status, body = e.do(e.member, http.MethodGet, "/api/models", "")
	if err := json.Unmarshal([]byte(body), &out); err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/models = %d %s (%v)", status, body, err)
	}
	if len(out.Models) != 3 || out.Default != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("models = %+v", out)
	}
	last := out.Models[2]
	if last.Ref != "gemini/gemini-3-pro" || last.API != "gemini" || last.Provider != "google" || out.Models[0].API != "anthropic" {
		t.Errorf("models = %+v", out.Models)
	}
	if strings.Contains(body, "gpt-x") {
		t.Errorf("a provider without a key is listed: %s", body)
	}
}
