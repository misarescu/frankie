package webhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/gitlab"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

const (
	ghSecret = "github-secret"
	glSecret = "gitlab-secret"
)

type rig struct {
	st       *store.Store
	srv      *httptest.Server
	github   uuid.UUID
	gitlab   uuid.UUID
	bitbuck  uuid.UUID
	noSecret uuid.UUID
	logs     *syncBuffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, p domain.GitProviderKind, repo, prefix, secret string) uuid.UUID {
		c, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: name, Provider: p, AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc")})
		if err != nil {
			t.Fatal(err)
		}
		if repo != "" {
			if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: c.ID, FullName: repo, ProjectName: name, ProjectKeyPrefix: prefix}); err != nil {
				t.Fatal(err)
			}
		}
		if secret != "" {
			enc, err := box.Encrypt([]byte(secret))
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetWebhookSecret(t.Context(), c.ID, enc); err != nil {
				t.Fatal(err)
			}
		}
		return c.ID
	}
	r := &rig{st: st, logs: &syncBuffer{}}
	r.github = mk("gh", domain.GitProviderGitHub, "acme/widgets", "wid", ghSecret)
	r.gitlab = mk("gl", domain.GitProviderGitLab, "grp/widgets", "grw", glSecret)
	r.bitbuck = mk("bb", domain.GitProviderBitbucket, "ws/widgets", "bbw", "bitbucket-secret")
	r.noSecret = mk("gh2", domain.GitProviderGitHub, "acme/nosecret", "nos", "")
	rec := &Receiver{Store: st, Secrets: box, Log: slog.New(slog.NewTextHandler(r.logs, nil)), Decoders: map[domain.GitProviderKind]connectors.WebhookDecoder{
		domain.GitProviderGitHub: github.DecodeWebhook, domain.GitProviderGitLab: gitlab.DecodeWebhook}}
	r.srv = httptest.NewServer(rec.Handler())
	t.Cleanup(r.srv.Close)
	return r
}

// syncBuffer collects the receiver's log, written from the server's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// D155: an operator sees each delivery the receiver recorded, with what it
// hinted, and not a replay as a second one.
func TestRecordedDeliveriesAreLogged(t *testing.T) {
	r := newRig(t)
	body := `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":3}}`
	r.gitlab1(t, "uuid-logged", "Issue Hook", body)
	r.gitlab1(t, "uuid-logged", "Issue Hook", body)
	logs := r.logs.String()
	if n := strings.Count(logs, "webhook: recorded"); n != 1 {
		t.Fatalf("%d recorded lines, want 1; log:\n%s", n, logs)
	}
	for _, want := range []string{"provider=gitlab", "repo=grp/widgets", "kind=issue", "delivery=uuid-logged"} {
		if !strings.Contains(logs, want) {
			t.Errorf("recorded line lacks %q; log:\n%s", want, logs)
		}
	}
}

func ghSig(body string) string {
	mac := hmac.New(sha256.New, []byte(ghSecret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (r *rig) post(t *testing.T, conn uuid.UUID, body string, header map[string]string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.srv.URL+"/hooks/"+conn.String(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func (r *rig) github1(t *testing.T, id, event, body string) int {
	return r.post(t, r.github, body, map[string]string{"X-Hub-Signature-256": ghSig(body), "X-GitHub-Event": event, "X-GitHub-Delivery": id})
}

func (r *rig) gitlab1(t *testing.T, id, event, body string) int {
	return r.post(t, r.gitlab, body, map[string]string{"X-Gitlab-Token": glSecret, "X-Gitlab-Event": event, "X-Gitlab-Event-UUID": id})
}

func (r *rig) hints(t *testing.T, conn uuid.UUID) []domain.ProviderHint {
	t.Helper()
	h, err := r.st.ListProviderHints(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func hasHint(hs []domain.ProviderHint, kind domain.HintKind, number int, sha string) bool {
	for _, h := range hs {
		if h.Kind == kind && h.Number == number && h.SHA == sha {
			return true
		}
	}
	return false
}

// D152: a good GitHub delivery for an issue, a change request and a CI result each records a hint.
func TestGitHubDeliveriesRecordHints(t *testing.T) {
	r := newRig(t)
	for i, d := range []struct{ event, body string }{
		{"issues", `{"action":"opened","issue":{"number":12},"repository":{"full_name":"acme/widgets"}}`},
		{"pull_request", `{"action":"opened","pull_request":{"number":7,"head":{"sha":"abc123"}},"repository":{"full_name":"acme/widgets"}}`},
		{"check_run", `{"action":"completed","check_run":{"head_sha":"def456"},"repository":{"full_name":"acme/widgets"}}`},
	} {
		if code := r.github1(t, "g-"+string(rune('a'+i)), d.event, d.body); code != http.StatusOK {
			t.Fatalf("%s delivery = %d, want 200", d.event, code)
		}
	}
	got := r.hints(t, r.github)
	if len(got) != 3 || !hasHint(got, domain.HintIssue, 12, "") || !hasHint(got, domain.HintChangeRequest, 7, "abc123") || !hasHint(got, domain.HintCI, 0, "def456") {
		t.Errorf("hints = %+v, want an issue, a change request and a CI hint", got)
	}
}

// D152: the same for GitLab.
func TestGitLabDeliveriesRecordHints(t *testing.T) {
	r := newRig(t)
	for i, d := range []struct{ event, body string }{
		{"Issue Hook", `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":3}}`},
		{"Merge Request Hook", `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":9,"last_commit":{"id":"abc123"}}}`},
		{"Pipeline Hook", `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"sha":"def456"}}`},
	} {
		if code := r.gitlab1(t, "u-"+string(rune('a'+i)), d.event, d.body); code != http.StatusOK {
			t.Fatalf("%s delivery = %d, want 200", d.event, code)
		}
	}
	got := r.hints(t, r.gitlab)
	if len(got) != 3 || !hasHint(got, domain.HintIssue, 3, "") || !hasHint(got, domain.HintChangeRequest, 9, "abc123") || !hasHint(got, domain.HintCI, 0, "def456") {
		t.Errorf("hints = %+v, want an issue, a change request and a CI hint", got)
	}
}

func TestBadSignatureIsDropped(t *testing.T) {
	r := newRig(t)
	body := `{"issue":{"number":1},"repository":{"full_name":"acme/widgets"}}`
	if code := r.post(t, r.github, body, map[string]string{"X-Hub-Signature-256": "sha256=" + strings.Repeat("0", 64), "X-GitHub-Event": "issues", "X-GitHub-Delivery": "g"}); code != http.StatusUnauthorized {
		t.Errorf("github bad signature = %d, want 401", code)
	}
	if code := r.post(t, r.github, body, map[string]string{"X-GitHub-Event": "issues", "X-GitHub-Delivery": "g"}); code != http.StatusUnauthorized {
		t.Errorf("github unsigned = %d, want 401", code)
	}
	if code := r.post(t, r.gitlab, body, map[string]string{"X-Gitlab-Token": "wrong", "X-Gitlab-Event": "Issue Hook", "X-Gitlab-Event-UUID": "u"}); code != http.StatusUnauthorized {
		t.Errorf("gitlab bad token = %d, want 401", code)
	}
	if n := len(r.hints(t, r.github)) + len(r.hints(t, r.gitlab)); n != 0 {
		t.Errorf("%d hints recorded for unauthenticated deliveries", n)
	}
	// A dropped delivery's ID is not remembered: the real one still goes through.
	if code := r.github1(t, "g", "issues", body); code != http.StatusOK {
		t.Errorf("signed delivery after a bad one = %d, want 200", code)
	}
}

func TestReplayRecordsNoSecondHint(t *testing.T) {
	r := newRig(t)
	body := `{"action":"opened","issue":{"number":12},"repository":{"full_name":"acme/widgets"}}`
	for i := range 3 {
		if code := r.github1(t, "same-guid", "issues", body); code != http.StatusOK {
			t.Fatalf("delivery %d = %d, want 200 (a replay is answered 200 so the provider stops retrying)", i, code)
		}
	}
	if n := len(r.hints(t, r.github)); n != 1 {
		t.Errorf("%d hints after a replayed delivery, want 1", n)
	}
	body = `{"project":{"path_with_namespace":"grp/widgets"},"object_attributes":{"iid":3}}`
	r.gitlab1(t, "same-uuid", "Issue Hook", body)
	r.gitlab1(t, "same-uuid", "Issue Hook", body)
	if n := len(r.hints(t, r.gitlab)); n != 1 {
		t.Errorf("%d gitlab hints after a replay, want 1", n)
	}
}

func TestUnknownAndUnsupportedConnections(t *testing.T) {
	r := newRig(t)
	body := `{}`
	if code := r.post(t, uuid.New(), body, nil); code != http.StatusNotFound {
		t.Errorf("unknown connection = %d, want 404", code)
	}
	if code := r.post(t, r.bitbuck, body, nil); code != http.StatusNotFound {
		t.Errorf("bitbucket connection = %d, want 404", code)
	}
	if code := r.post(t, r.noSecret, body, nil); code != http.StatusNotFound {
		t.Errorf("connection without a secret = %d, want 404", code)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, r.srv.URL+"/hooks/not-a-uuid", strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("bad connection id = %d, want 404", resp.StatusCode)
	}
}

func TestIgnoredEventsRecordNothing(t *testing.T) {
	r := newRig(t)
	if code := r.github1(t, "p", "ping", `{"zen":"x","hook_id":1}`); code != http.StatusOK {
		t.Errorf("ping = %d, want 200", code)
	}
	if code := r.github1(t, "c", "issue_comment", `{"issue":{"number":1},"repository":{"full_name":"acme/widgets"}}`); code != http.StatusOK {
		t.Errorf("issue_comment = %d, want 200", code)
	}
	if n := len(r.hints(t, r.github)); n != 0 {
		t.Errorf("%d hints for ignored events", n)
	}
}

// Deliveries for a repository the connection does not have are accepted and not recorded.
func TestHintForAnotherRepositoryIsNotRecorded(t *testing.T) {
	r := newRig(t)
	if code := r.github1(t, "g", "issues", `{"issue":{"number":1},"repository":{"full_name":"someone/else"}}`); code != http.StatusOK {
		t.Errorf("delivery = %d, want 200", code)
	}
	if n := len(r.hints(t, r.github)); n != 0 {
		t.Errorf("%d hints for an unregistered repository", n)
	}
}

func TestOversizeBodyIsRefused(t *testing.T) {
	r := newRig(t)
	body := `{"pad":"` + strings.Repeat("a", MaxBody) + `"}`
	if code := r.github1(t, "big", "issues", body); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize = %d, want 413", code)
	}
}

func TestHealth(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"/healthz", "/readyz"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, r.srv.URL+p, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s = %d, want 200", p, resp.StatusCode)
		}
	}
}
