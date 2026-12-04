package webhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/gitlab"
	"github.com/misarescu/frankie/internal/connectors/linear"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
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

// Tracker connections (M19, D238). The decoders are fakes: a delivery is
// signed when its X-Test-Secret header is the secret the receiver passes, its
// body is the comma-separated scopes it changed, and "bad" is unreadable.
const (
	jiraTokenSecret = "jira-token-secret"
	jiraAppSecret   = "jira-oauth-app-secret"
)

type trackerRig struct {
	st                                              *store.Store
	srv                                             *httptest.Server
	jiraToken, jiraOAuth, linearNoDecoder, noSecret uuid.UUID
}

func newTrackerRig(t *testing.T) *trackerRig {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(v string) []byte {
		enc, err := box.Encrypt([]byte(v))
		if err != nil {
			t.Fatal(err)
		}
		return enc
	}
	mk := func(name, kind, auth, secret, projectKey, scope string) uuid.UUID {
		c, err := st.CreateTrackerConnection(t.Context(), store.NewTrackerConnection{Name: name, Kind: kind, AuthType: auth, SealedCredential: []byte("enc")})
		if err != nil {
			t.Fatal(err)
		}
		if secret != "" {
			if err := st.SetTrackerWebhookSecret(t.Context(), c.ID, seal(secret)); err != nil {
				t.Fatal(err)
			}
		}
		if scope != "" {
			p, err := st.CreateProject(t.Context(), name, projectKey)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: scope}, "test"); err != nil {
				t.Fatal(err)
			}
		}
		return c.ID
	}
	r := &trackerRig{st: st}
	r.jiraToken = mk("jira-token", "jira", "token", jiraTokenSecret, "jt", "FS")
	r.jiraOAuth = mk("jira-oauth", "jira", "oauth", "", "jo", "OPS") // signed with the OAuth app's client secret
	r.linearNoDecoder = mk("linear", "linear", "token", "linear-secret", "ln", "ENG")
	r.noSecret = mk("jira-nosecret", "jira", "token", "", "jn", "NOS")
	if _, err := st.UpsertTrackerOAuthApp(t.Context(), "jira", "client-id", seal(jiraAppSecret), "test"); err != nil {
		t.Fatal(err)
	}
	decode := func(secret []byte, h http.Header, body []byte) (tracker.Delivery, error) {
		if h.Get("X-Test-Secret") != string(secret) {
			return tracker.Delivery{}, connectors.ErrBadSignature
		}
		switch string(body) {
		case "bad":
			return tracker.Delivery{}, connectors.ErrMalformedWebhook
		case "ping":
			return tracker.Delivery{ID: h.Get("X-Delivery")}, nil
		}
		return tracker.Delivery{ID: h.Get("X-Delivery"), Scopes: strings.Split(string(body), ",")}, nil
	}
	rec := &Receiver{Store: st, Secrets: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Decoders:        map[domain.GitProviderKind]connectors.WebhookDecoder{},
		TrackerDecoders: map[tracker.Kind]tracker.Decoder{tracker.KindJira: decode}}
	r.srv = httptest.NewServer(rec.Handler())
	t.Cleanup(r.srv.Close)
	return r
}

func (r *trackerRig) post(t *testing.T, conn uuid.UUID, secret, delivery, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.srv.URL+"/hooks/"+conn.String(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Secret", secret)
	req.Header.Set("X-Delivery", delivery)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func (r *trackerRig) hints(t *testing.T, conn uuid.UUID) []domain.ProviderHint {
	t.Helper()
	h, err := r.st.ListTrackerProviderHints(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestTrackerDeliveryRecordsAHintForTheScope(t *testing.T) {
	r := newTrackerRig(t)
	if got := r.post(t, r.jiraToken, jiraTokenSecret, "d-1", "FS,UNUSED"); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	hints := r.hints(t, r.jiraToken)
	if len(hints) != 1 || hints[0].Scope != "FS" || hints[0].Kind != domain.HintIssue || hints[0].TrackerConnection != r.jiraToken.String() {
		t.Errorf("hints = %+v; want one issue hint for FS (a scope no project uses is dropped)", hints)
	}
	// A replay is answered 200 and recorded once.
	if got := r.post(t, r.jiraToken, jiraTokenSecret, "d-1", "FS"); got != http.StatusOK {
		t.Errorf("replay status = %d, want 200", got)
	}
	if hints := r.hints(t, r.jiraToken); len(hints) != 1 {
		t.Errorf("a replay recorded hints: %+v", hints)
	}
}

func TestTrackerDeliveryAnswers(t *testing.T) {
	r := newTrackerRig(t)
	tests := []struct {
		name   string
		conn   uuid.UUID
		secret string
		body   string
		want   int
	}{
		{"bad signature", r.jiraToken, "wrong", "FS", http.StatusUnauthorized},
		{"malformed", r.jiraToken, jiraTokenSecret, "bad", http.StatusBadRequest},
		{"a ping or an event Frankie does not use", r.jiraToken, jiraTokenSecret, "ping", http.StatusOK},
		{"unknown connection", uuid.New(), jiraTokenSecret, "FS", http.StatusNotFound},
		{"a kind with no decoder", r.linearNoDecoder, "linear-secret", "ENG", http.StatusNotFound},
		{"no secret yet", r.noSecret, "", "NOS", http.StatusNotFound},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.post(t, tc.conn, tc.secret, "a-"+string(rune('a'+i)), tc.body); got != tc.want {
				t.Errorf("status = %d, want %d", got, tc.want)
			}
		})
	}
	for _, c := range []uuid.UUID{r.jiraToken, r.linearNoDecoder, r.noSecret} {
		if hints := r.hints(t, c); len(hints) != 0 {
			t.Errorf("hints recorded for a refused delivery: %+v", hints)
		}
	}
}

// Atlassian signs the webhooks of an OAuth app with the app's client secret, so
// a Jira OAuth connection is checked with that and not with a secret of its own.
func TestJiraOAuthDeliveryIsCheckedWithTheAppSecret(t *testing.T) {
	r := newTrackerRig(t)
	if got := r.post(t, r.jiraOAuth, jiraTokenSecret, "o-1", "OPS"); got != http.StatusUnauthorized {
		t.Errorf("signed with a connection secret: status = %d, want 401", got)
	}
	if got := r.post(t, r.jiraOAuth, jiraAppSecret, "o-2", "OPS"); got != http.StatusOK {
		t.Fatalf("signed with the app secret: status = %d, want 200", got)
	}
	if hints := r.hints(t, r.jiraOAuth); len(hints) != 1 || hints[0].Scope != "OPS" {
		t.Errorf("hints = %+v, want one for OPS", hints)
	}
	if err := r.st.DeleteTrackerOAuthApp(t.Context(), "jira"); err != nil {
		t.Fatal(err)
	}
	if got := r.post(t, r.jiraOAuth, jiraAppSecret, "o-3", "OPS"); got != http.StatusNotFound {
		t.Errorf("without an OAuth app: status = %d, want 404", got)
	}
}

// A Linear OAuth connection's webhook is configured on its OAuth app in
// Linear; its deliveries verify with the signing secret pasted into Frankie,
// through the real Linear decoder (M19, D241).
func TestLinearOAuthDeliveryIsCheckedWithThePastedSecret(t *testing.T) {
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateTrackerConnection(t.Context(), store.NewTrackerConnection{Name: "linear-app", Kind: "linear", AuthType: "oauth", SealedCredential: []byte("enc")})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(t.Context(), "linear app", "la")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetProjectTracker(t.Context(), p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: "FL"}, "test"); err != nil {
		t.Fatal(err)
	}
	rec := &Receiver{Store: st, Secrets: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Decoders:        map[domain.GitProviderKind]connectors.WebhookDecoder{},
		TrackerDecoders: map[tracker.Kind]tracker.Decoder{tracker.KindLinear: linear.Connector{}.Decoder()}}
	srv := httptest.NewServer(rec.Handler())
	t.Cleanup(srv.Close)

	post := func(secret, delivery string) int {
		t.Helper()
		body := `{"action":"update","type":"Issue","webhookTimestamp":` + strconv.FormatInt(time.Now().UnixMilli(), 10) +
			`,"data":{"identifier":"FL-7","team":{"key":"FL"}}}`
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(body))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/hooks/"+c.ID.String(), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Linear-Signature", hex.EncodeToString(m.Sum(nil)))
		req.Header.Set("Linear-Delivery", delivery)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Until the secret is pasted the connection answers like an unknown one.
	if got := post("lin_wh_pasted", "l-0"); got != http.StatusNotFound {
		t.Errorf("before a secret is saved: status = %d, want 404", got)
	}
	sealed, err := box.Encrypt([]byte("lin_wh_pasted"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTrackerWebhookSecret(t.Context(), c.ID, sealed); err != nil {
		t.Fatal(err)
	}
	if got := post("lin_wh_other", "l-1"); got != http.StatusUnauthorized {
		t.Errorf("signed with another secret: status = %d, want 401", got)
	}
	if got := post("lin_wh_pasted", "l-2"); got != http.StatusOK {
		t.Fatalf("signed with the pasted secret: status = %d, want 200", got)
	}
	hints, err := st.ListTrackerProviderHints(t.Context(), c.ID)
	if err != nil || len(hints) != 1 || hints[0].Scope != "FL" || hints[0].Kind != domain.HintIssue {
		t.Errorf("hints = %+v, %v; want one issue hint for FL", hints, err)
	}
}
