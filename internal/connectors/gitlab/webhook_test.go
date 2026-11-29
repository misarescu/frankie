package gitlab

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

func glHeaders(token, event, uuid string) http.Header {
	h := http.Header{}
	h.Set("X-Gitlab-Token", token)
	h.Set("X-Gitlab-Event", event)
	if uuid != "" {
		h.Set("X-Gitlab-Event-UUID", uuid)
	}
	return h
}

// Payload shapes are trimmed from real GitLab deliveries.
func TestDecodeWebhook(t *testing.T) {
	const secret = "tok"
	tests := []struct {
		name, event, body string
		want              []domain.ProviderHint
	}{
		{"issue", "Issue Hook", `{"object_kind":"issue","project":{"path_with_namespace":"grp/sub/widgets"},"object_attributes":{"iid":3,"action":"open","description":"ignored"}}`,
			[]domain.ProviderHint{{Repo: "grp/sub/widgets", Kind: domain.HintIssue, Number: 3}}},
		{"confidential issue", "Confidential Issue Hook", `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":4}}`,
			[]domain.ProviderHint{{Repo: "grp/widgets", Kind: domain.HintIssue, Number: 4}}},
		{"merge request", "Merge Request Hook", `{"object_kind":"merge_request","project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":9,"last_commit":{"id":"abc123"}}}`,
			[]domain.ProviderHint{{Repo: "grp/widgets", Kind: domain.HintChangeRequest, Number: 9, SHA: "abc123"}}},
		{"pipeline", "Pipeline Hook", `{"object_kind":"pipeline","project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"id":31,"sha":"def456","status":"success"}}`,
			[]domain.ProviderHint{{Repo: "grp/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"job", "Job Hook", `{"object_kind":"build","sha":"def456","project":{"path_with_namespace":"grp/widgets"}}`,
			[]domain.ProviderHint{{Repo: "grp/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"job without a project object", "Job Hook", `{"object_kind":"build","sha":"def456","repository":{"homepage":"https://gitlab.example.com/grp/widgets"}}`,
			[]domain.ProviderHint{{Repo: "grp/widgets", Kind: domain.HintCI, SHA: "def456"}}},
		{"push reports nothing", "Push Hook", `{"object_kind":"push","project":{"path_with_namespace":"grp/widgets"}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeWebhook([]byte(secret), glHeaders(secret, tt.event, "uuid-1"), []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != "uuid-1" {
				t.Errorf("delivery ID = %q, want uuid-1", got.ID)
			}
			if len(got.Hints) != len(tt.want) || (len(tt.want) == 1 && got.Hints[0] != tt.want[0]) {
				t.Errorf("hints = %+v, want %+v", got.Hints, tt.want)
			}
		})
	}
}

func TestDecodeWebhookDeliveryID(t *testing.T) {
	const body = `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":3}}`
	h := glHeaders("tok", "Issue Hook", "")
	h.Set("Idempotency-Key", "idem-1")
	got, err := DecodeWebhook([]byte("tok"), h, []byte(body))
	if err != nil || got.ID != "idem-1" {
		t.Fatalf("with Idempotency-Key: %+v, %v", got, err)
	}
	a, _ := DecodeWebhook([]byte("tok"), glHeaders("tok", "Issue Hook", ""), []byte(body))
	b, _ := DecodeWebhook([]byte("tok"), glHeaders("tok", "Issue Hook", ""), []byte(body))
	if a.ID == "" || a.ID != b.ID || !strings.HasPrefix(a.ID, "body-") {
		t.Errorf("without either header the ID is the body's digest, got %q and %q", a.ID, b.ID)
	}
}

func TestDecodeWebhookRejects(t *testing.T) {
	const body = `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":3}}`
	for name, tc := range map[string]struct {
		secret string
		header http.Header
		body   string
		want   error
	}{
		"wrong token":     {"tok", glHeaders("nope", "Issue Hook", "u"), body, connectors.ErrBadSignature},
		"no token":        {"tok", glHeaders("", "Issue Hook", "u"), body, connectors.ErrBadSignature},
		"empty secret":    {"", glHeaders("", "Issue Hook", "u"), body, connectors.ErrBadSignature},
		"unreadable":      {"tok", glHeaders("tok", "Issue Hook", "u"), "{", connectors.ErrMalformedWebhook},
		"no project":      {"tok", glHeaders("tok", "Issue Hook", "u"), `{"object_attributes":{"iid":3}}`, connectors.ErrMalformedWebhook},
		"prefix of token": {"tok", glHeaders("to", "Issue Hook", "u"), body, connectors.ErrBadSignature},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeWebhook([]byte(tc.secret), tc.header, []byte(tc.body)); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

type fakeProjectHooks struct {
	existing []map[string]any
	calls    []string
	sent     map[string]any
}

func (f *fakeProjectHooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.Method+" "+r.URL.EscapedPath())
	switch {
	case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/grp%2Fwidgets/hooks":
		_ = json.NewEncoder(w).Encode(f.existing)
	case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/grp%2Fwidgets/hooks":
		_ = json.NewDecoder(r.Body).Decode(&f.sent)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":88}`))
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.EscapedPath(), "/api/v4/projects/grp%2Fwidgets/hooks/"):
		_ = json.NewDecoder(r.Body).Decode(&f.sent)
		_, _ = w.Write([]byte(`{"id":5}`))
	default:
		http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
	}
}

func TestEnsureWebhookCreates(t *testing.T) {
	f := &fakeProjectHooks{existing: []map[string]any{{"id": 2, "url": "https://elsewhere.example/hook"}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	spec := connectors.HookSpec{URL: "https://hooks.example.com/hooks/abc", Secret: "tok"}
	res, err := NewClient("pat", srv.URL, "").EnsureWebhook(t.Context(), "grp/widgets", spec)
	if err != nil || !res.Created || res.ID != "88" {
		t.Fatalf("result = %+v, %v; want created 88", res, err)
	}
	for _, k := range []string{"issues_events", "merge_requests_events", "pipeline_events", "job_events"} {
		if f.sent[k] != true {
			t.Errorf("%s = %v, want true", k, f.sent[k])
		}
	}
	if f.sent["url"] != spec.URL || f.sent["token"] != "tok" || f.sent["push_events"] != false {
		t.Errorf("created hook = %+v", f.sent)
	}
}

func TestEnsureWebhookUpdatesTheHookWithTheSameURL(t *testing.T) {
	f := &fakeProjectHooks{existing: []map[string]any{
		{"id": 2, "url": "https://elsewhere.example/hook"},
		{"id": 5, "url": "https://hooks.example.com/hooks/abc"},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := NewClient("pat", srv.URL, "").EnsureWebhook(t.Context(), "grp/widgets", connectors.HookSpec{URL: "https://hooks.example.com/hooks/abc", Secret: "rotated"})
	if err != nil || res.Created || res.ID != "5" {
		t.Fatalf("result = %+v, %v; want updated 5", res, err)
	}
	if got := f.calls[len(f.calls)-1]; got != "PUT /api/v4/projects/grp%2Fwidgets/hooks/5" {
		t.Errorf("last call = %q", got)
	}
	if f.sent["token"] != "rotated" {
		t.Errorf("updated hook kept the old token: %+v", f.sent)
	}
}

func TestEnsureWebhookForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := NewClient("pat", srv.URL, "").EnsureWebhook(t.Context(), "grp/widgets", connectors.HookSpec{URL: "https://h.example/hooks/a", Secret: "s"})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusForbidden {
		t.Fatalf("err = %v, want a 403 StatusError", err)
	}
}
