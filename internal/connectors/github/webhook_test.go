package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func headers(secret, body, event, id string) http.Header {
	h := http.Header{}
	h.Set("X-Hub-Signature-256", sign(secret, body))
	h.Set("X-GitHub-Event", event)
	if id != "" {
		h.Set("X-GitHub-Delivery", id)
	}
	return h
}

// Payload shapes are trimmed from real GitHub deliveries.
func TestDecodeWebhook(t *testing.T) {
	const secret = "s3cret"
	tests := []struct {
		name, event, body string
		want              []domain.ProviderHint
	}{
		{"issue opened", "issues", `{"action":"opened","issue":{"number":12,"title":"x","body":"ignored"},"repository":{"full_name":"acme/widgets"},"sender":{"login":"u"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintIssue, Number: 12}}},
		{"pull request synchronized", "pull_request", `{"action":"synchronize","number":7,"pull_request":{"number":7,"head":{"sha":"abc123","ref":"agent/x"}},"repository":{"full_name":"acme/widgets"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintChangeRequest, Number: 7, SHA: "abc123"}}},
		{"check run", "check_run", `{"action":"completed","check_run":{"head_sha":"def456","status":"completed","conclusion":"success"},"repository":{"full_name":"acme/widgets"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"check suite", "check_suite", `{"action":"completed","check_suite":{"head_sha":"def456"},"repository":{"full_name":"acme/widgets"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"status", "status", `{"sha":"def456","state":"success","repository":{"full_name":"acme/widgets"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"workflow run", "workflow_run", `{"action":"completed","workflow_run":{"head_sha":"def456"},"repository":{"full_name":"acme/widgets"}}`,
			[]domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"ping reports nothing", "ping", `{"zen":"Keep it logically awesome.","hook_id":1}`, nil},
		{"issue comment reports nothing", "issue_comment", `{"action":"created","issue":{"number":12},"repository":{"full_name":"acme/widgets"}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeWebhook([]byte(secret), headers(secret, tt.body, tt.event, "guid-1"), []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != "guid-1" {
				t.Errorf("delivery ID = %q, want guid-1", got.ID)
			}
			if len(got.Hints) != len(tt.want) || (len(tt.want) == 1 && got.Hints[0] != tt.want[0]) {
				t.Errorf("hints = %+v, want %+v", got.Hints, tt.want)
			}
		})
	}
}

func TestDecodeWebhookRejects(t *testing.T) {
	const body = `{"issue":{"number":1},"repository":{"full_name":"acme/widgets"}}`
	tests := []struct {
		name   string
		header func() http.Header
		body   string
		want   error
	}{
		{"wrong secret", func() http.Header { return headers("other", body, "issues", "g") }, body, connectors.ErrBadSignature},
		{"body changed after signing", func() http.Header { return headers("s", body, "issues", "g") }, body + " ", connectors.ErrBadSignature},
		{"no signature", func() http.Header { h := headers("s", body, "issues", "g"); h.Del("X-Hub-Signature-256"); return h }, body, connectors.ErrBadSignature},
		{"signature not hex", func() http.Header {
			h := headers("s", body, "issues", "g")
			h.Set("X-Hub-Signature-256", "sha256=zz")
			return h
		}, body, connectors.ErrBadSignature},
		{"sha1 signature only", func() http.Header {
			h := headers("s", body, "issues", "g")
			h.Set("X-Hub-Signature-256", "sha1=abcd")
			return h
		}, body, connectors.ErrBadSignature},
		{"no delivery ID", func() http.Header { return headers("s", body, "issues", "") }, body, connectors.ErrMalformedWebhook},
		{"unreadable body", func() http.Header { return headers("s", "{", "issues", "g") }, "{", connectors.ErrMalformedWebhook},
		{"no repository", func() http.Header { return headers("s", `{}`, "issues", "g") }, `{}`, connectors.ErrMalformedWebhook},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodeWebhook([]byte("s"), tt.header(), []byte(tt.body)); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := DecodeWebhook(nil, headers("", body, "issues", "g"), []byte(body)); !errors.Is(err, connectors.ErrBadSignature) {
		t.Errorf("empty secret accepted: %v", err)
	}
}

// fakeHooks serves GitHub's repository hooks API.
type fakeHooks struct {
	t        *testing.T
	existing []map[string]any
	calls    []string
	sent     map[string]any
}

func (f *fakeHooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/hooks":
		_ = json.NewEncoder(w).Encode(f.existing)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/hooks":
		_ = json.NewDecoder(r.Body).Decode(&f.sent)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":501}`))
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/hooks/"):
		_ = json.NewDecoder(r.Body).Decode(&f.sent)
		_, _ = w.Write([]byte(`{"id":77}`))
	default:
		http.Error(w, `{"message":"Resource not accessible by personal access token"}`, http.StatusForbidden)
	}
}

func TestEnsureWebhookCreates(t *testing.T) {
	f := &fakeHooks{t: t, existing: []map[string]any{{"id": 1, "config": map[string]any{"url": "https://elsewhere.example/hook"}}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	spec := connectors.HookSpec{URL: "https://hooks.example.com/hooks/abc", Secret: "s3cret"}
	res, err := NewClient("pat", srv.URL).EnsureWebhook(t.Context(), "acme/widgets", spec)
	if err != nil || !res.Created || res.ID != "501" {
		t.Fatalf("result = %+v, %v; want created 501", res, err)
	}
	cfg, _ := f.sent["config"].(map[string]any)
	if cfg["url"] != spec.URL || cfg["secret"] != "s3cret" || cfg["content_type"] != "json" || f.sent["name"] != "web" || f.sent["active"] != true {
		t.Errorf("created hook = %+v", f.sent)
	}
	events, _ := json.Marshal(f.sent["events"])
	if string(events) != `["issues","pull_request","check_run","check_suite","status","workflow_run"]` {
		t.Errorf("events = %s", events)
	}
}

func TestEnsureWebhookUpdatesTheHookWithTheSameURL(t *testing.T) {
	f := &fakeHooks{t: t, existing: []map[string]any{
		{"id": 1, "config": map[string]any{"url": "https://elsewhere.example/hook"}},
		{"id": 77, "config": map[string]any{"url": "https://HOOKS.example.com/hooks/abc/"}},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := NewClient("pat", srv.URL).EnsureWebhook(t.Context(), "acme/widgets", connectors.HookSpec{URL: "https://hooks.example.com/hooks/abc", Secret: "rotated"})
	if err != nil || res.Created || res.ID != "77" {
		t.Fatalf("result = %+v, %v; want updated 77", res, err)
	}
	if got := f.calls[len(f.calls)-1]; got != "PATCH /repos/acme/widgets/hooks/77" {
		t.Errorf("last call = %q; calls %v", got, f.calls)
	}
	if cfg, _ := f.sent["config"].(map[string]any); cfg["secret"] != "rotated" {
		t.Errorf("updated hook kept the old secret: %+v", f.sent)
	}
}

// A credential without the permission is an error of that repository.
func TestEnsureWebhookForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by personal access token"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := NewClient("pat", srv.URL).EnsureWebhook(t.Context(), "acme/widgets", connectors.HookSpec{URL: "https://h.example/hooks/a", Secret: "s"})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusForbidden {
		t.Fatalf("err = %v, want a 403 StatusError", err)
	}
}

func TestEnsureWebhookRefusesAnApp(t *testing.T) {
	c := &Client{appSource: &appTokenSource{}}
	if _, err := c.EnsureWebhook(t.Context(), "acme/widgets", connectors.HookSpec{URL: "https://h.example/hooks/a", Secret: "s"}); err == nil {
		t.Fatal("a GitHub App client registered a repository webhook")
	}
}
