package argocd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/gitops"
	"github.com/misarescu/frankie/internal/drivers/gitopstest"
)

const releaseSHA = "1234567890abcdef1234567890abcdef12345678"

// argoServer mimics the part of Argo CD's API the driver reads.
type argoServer struct {
	*httptest.Server
	mu        sync.Mutex
	code      int
	body      string
	requests  []string // path and query
	authHeads []string
}

func newArgo(t *testing.T) *argoServer {
	t.Helper()
	a := &argoServer{code: http.StatusOK, body: `{}`}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.requests = append(a.requests, r.URL.RequestURI())
		a.authHeads = append(a.authHeads, r.Header.Get("Authorization"))
		w.WriteHeader(a.code)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *argoServer) answer(code int, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.code, a.body = code, body
}

func (a *argoServer) seen() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// app is Argo CD's answer for an Application.
func app(sync, health string, images []string, op string) string {
	b, _ := json.Marshal(map[string]any{"status": map[string]any{
		"sync":           map[string]any{"status": sync},
		"health":         map[string]any{"status": health},
		"summary":        map[string]any{"images": images},
		"operationState": json.RawMessage(op),
	}})
	return string(b)
}

const (
	oldImage = "ghcr.io/misarescu/goodreads-clone:sha-a44235f"
	newImage = "ghcr.io/misarescu/goodreads-clone:sha-1234567"
)

func creds(a *argoServer) drivers.Credentials {
	return drivers.StaticCredentials{"argocd-stg": {Name: "argocd-stg", Kind: drivers.CredentialArgoCD, Endpoint: a.URL + "/", Secret: "tok-123"}}
}

func request() drivers.Request {
	return drivers.Request{
		Stage:      drivers.Stage{Name: "staging", Config: json.RawMessage(goodConfig)},
		Subject:    drivers.Subject{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA, ReleaseID: uuid.New()},
		Deployment: drivers.Deployment{ID: uuid.New(), State: drivers.EmptyState},
	}
}

func decode(t *testing.T, s drivers.State) gitops.State {
	t.Helper()
	var st gitops.State
	if err := json.Unmarshal(s, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// M17, D208: publishing commits the release's tag, is harmless on retry and
// asks Argo CD to refresh; rolling back commits the previous tag.
func TestPublishAndRollback(t *testing.T) {
	g := gitopstest.New()
	a := newArgo(t)
	d := drivers.Checked(New(g, creds(a), a.Client()))
	r := request()

	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	st := decode(t, s)
	if st.Commit != "c1" || st.Tag != "sha-1234567" || st.PreviousTag != "sha-a44235f" || g.Tag(t) != "sha-1234567" {
		t.Errorf("state = %+v, pinned %s", st, g.Tag(t))
	}
	if msg := g.Head().Message; !strings.Contains(msg, "Frankie-Deployment: "+r.Deployment.ID.String()) {
		t.Errorf("commit message lacks the marker:\n%s", msg)
	}
	if got := a.seen(); !slices.Equal(got, []string{"/api/v1/applications/goodreads-stg?refresh=normal"}) {
		t.Errorf("argo cd saw %v, want one refresh", got)
	}
	if h := a.authHeads[0]; h != "Bearer tok-123" {
		t.Errorf("authorization = %q", h)
	}

	// A retry with the state changes nothing; a retry that lost it finds the commit.
	r.Deployment.State = s
	if again, err := d.Publish(t.Context(), r); err != nil || decode(t, again) != st || g.Writes != 1 {
		t.Errorf("republish = %s, %v, %d writes", again, err, g.Writes)
	}
	lost := r
	lost.Deployment.State = drivers.EmptyState
	if again, err := d.Publish(t.Context(), lost); err != nil || decode(t, again) != st || g.Writes != 1 {
		t.Errorf("republish without state = %s, %v, %d writes", again, err, g.Writes)
	}

	s, err = d.Rollback(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if rb := decode(t, s); rb.RevertCommit != "c2" || g.Tag(t) != "sha-a44235f" || !strings.Contains(g.Head().Message, "Reverts c1") {
		t.Errorf("rollback state = %+v, pinned %s, message %q", rb, g.Tag(t), g.Head().Message)
	}
}

// A rollback never undoes a later change.
func TestRollbackWhenMovedOn(t *testing.T) {
	g := gitopstest.New()
	a := newArgo(t)
	d := drivers.Checked(New(g, creds(a), a.Client()))
	r := request()
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	g.Pin(t, "sha-7777777")
	r.Deployment.State = s
	if _, err := d.Rollback(t.Context(), r); !errors.Is(err, gitops.ErrMovedOn) || g.Tag(t) != "sha-7777777" {
		t.Errorf("rollback = %v, pinned %s; want ErrMovedOn and the later tag kept", err, g.Tag(t))
	}
}

// A credential that is missing or of another kind fails for good, before
// anything is committed.
func TestCredentialErrors(t *testing.T) {
	g := gitopstest.New()
	a := newArgo(t)
	other := drivers.StaticCredentials{"argocd-stg": {Name: "argocd-stg", Kind: drivers.CredentialRegistry, Endpoint: "ghcr.io", Secret: "x"}}
	for name, cs := range map[string]drivers.Credentials{"missing": drivers.StaticCredentials{}, "wrong kind": other, "none": nil} {
		d := drivers.Checked(New(g, cs, a.Client()))
		if _, err := d.Publish(t.Context(), request()); !errors.Is(err, drivers.ErrInvalidConfig) || g.Writes != 0 {
			t.Errorf("%s: Publish = %v after %d writes, want ErrInvalidConfig and no commit", name, err, g.Writes)
		}
		if _, err := d.Status(t.Context(), request()); !errors.Is(err, drivers.ErrInvalidConfig) {
			t.Errorf("%s: Status = %v, want ErrInvalidConfig", name, err)
		}
	}
}

func TestValidateConfig(t *testing.T) {
	d := New(gitopstest.New(), nil, nil)
	if err := d.ValidateConfig(t.Context(), json.RawMessage(goodConfig)); err != nil {
		t.Errorf("ValidateConfig(good) = %v", err)
	}
	if err := d.ValidateConfig(t.Context(), json.RawMessage(`{"repo":"x"}`)); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("ValidateConfig(bad) = %v", err)
	}
	if c := d.Capabilities(); !c.Rollback || !c.Health || c.Preview || c.Progressive || d.Name() != "argocd" {
		t.Errorf("capabilities = %+v", c)
	}
	if _, err := d.Promote(t.Context(), request(), drivers.RolloutStep{Name: "x"}); !errors.Is(err, drivers.ErrUnsupported) {
		t.Errorf("Promote = %v, want ErrUnsupported", err)
	}
}

// What Argo CD reports decides the stage's phase.
func TestStatus(t *testing.T) {
	a := newArgo(t)
	d := drivers.Checked(New(gitopstest.New(), creds(a), a.Client()))
	r := request()
	r.Deployment.State = json.RawMessage(`{"commit":"c1","tag":"sha-1234567","previousTag":"sha-a44235f"}`)

	tests := []struct {
		name  string
		body  string
		phase drivers.Phase
		msg   string
	}{
		{"synced, healthy, our image", app("Synced", "Healthy", []string{newImage}, `{}`), drivers.PhaseReady, "sync Synced, health Healthy"},
		{"older image still running", app("Synced", "Healthy", []string{oldImage}, `{}`), drivers.PhaseProgressing, "waiting for " + newImage},
		{"out of sync", app("OutOfSync", "Healthy", []string{oldImage}, `{}`), drivers.PhaseProgressing, "sync OutOfSync"},
		{"rolling out", app("Synced", "Progressing", []string{newImage}, `{}`), drivers.PhaseProgressing, "health Progressing"},
		{"degraded with our image", app("Synced", "Degraded", []string{newImage}, `{}`), drivers.PhaseFailed, "degraded"},
		{"degraded with the old image", app("Synced", "Degraded", []string{oldImage}, `{}`), drivers.PhaseProgressing, "health Degraded"},
		{"sync of our commit failed", app("OutOfSync", "Missing", nil, `{"phase":"Failed","message":"one or more objects failed to apply","syncResult":{"revision":"c1"}}`), drivers.PhaseFailed, "sync of c1 failed: one or more"},
		{"sync error of our commit", app("OutOfSync", "Missing", nil, `{"phase":"Error","syncResult":{"revision":"c1"}}`), drivers.PhaseFailed, "error"},
		{"sync of another commit failed", app("OutOfSync", "Healthy", []string{oldImage}, `{"phase":"Failed","syncResult":{"revision":"c0"}}`), drivers.PhaseProgressing, "sync OutOfSync"},
		{"nothing reported yet", `{}`, drivers.PhaseProgressing, "sync none, health none, images none"},
	}
	for _, tt := range tests {
		a.answer(http.StatusOK, tt.body)
		st, err := d.Status(t.Context(), r)
		if err != nil || st.Phase != tt.phase || !strings.Contains(st.Message, tt.msg) {
			t.Errorf("%s: status = %+v, %v; want %s containing %q", tt.name, st, err, tt.phase, tt.msg)
		}
	}
	if got := a.seen(); got[0] != "/api/v1/applications/goodreads-stg" {
		t.Errorf("status asked for %q, want the application without a refresh", got[0])
	}
}

// 401, 403 and 404 are the stage's config; the rest is worth a retry.
func TestStatusErrors(t *testing.T) {
	a := newArgo(t)
	d := drivers.Checked(New(gitopstest.New(), creds(a), a.Client()))
	for _, code := range []int{401, 403, 404} {
		a.answer(code, `{"error":"nope tok-123"}`)
		_, err := d.Status(t.Context(), request())
		if !errors.Is(err, drivers.ErrInvalidConfig) || strings.Contains(err.Error(), "tok-123") {
			t.Errorf("%d: %v, want ErrInvalidConfig without the token", code, err)
		}
	}
	for _, code := range []int{500, 502, 503} {
		a.answer(code, `oops`)
		if _, err := d.Status(t.Context(), request()); err == nil || errors.Is(err, drivers.ErrInvalidConfig) {
			t.Errorf("%d: %v, want a retryable error", code, err)
		}
	}
	a.answer(200, `<html>`)
	if _, err := d.Status(t.Context(), request()); err == nil || errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("non-JSON: %v, want a retryable error", err)
	}
	a.Close()
	if _, err := d.Status(t.Context(), request()); err == nil || errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("unreachable: %v, want a retryable error", err)
	}
}

// M15, D180: other repositories of the release are not deployed by the stage.
func TestStatusNotDeployed(t *testing.T) {
	a := newArgo(t)
	a.answer(200, app("Synced", "Healthy", []string{newImage}, `{}`))
	d := drivers.Checked(New(gitopstest.New(), creds(a), a.Client()))
	r := request()
	r.Subject.Commits = []drivers.Commit{{Repo: r.Subject.Repo, SHA: releaseSHA}, {Repo: "misarescu/GoodreadsCloneMobile", SHA: "feedface00000000000000000000000000000000"}}
	st, err := d.Status(t.Context(), r)
	if err != nil || st.Phase != drivers.PhaseReady || !slices.Equal(st.NotDeployed, []string{"misarescu/GoodreadsCloneMobile"}) {
		t.Errorf("status = %+v, %v", st, err)
	}
}
