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

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

type verifyCredEnv struct {
	t       *testing.T
	st      *store.Store
	box     *secrets.Box
	logs    *bytes.Buffer
	srv     *httptest.Server
	project domain.Project // gc: the members below belong to it
	other   domain.Project // zz: created after them, they are not members
	admin   string
	member  string
	viewer  string
}

func newVerifyCredEnv(t *testing.T, withKey bool) *verifyCredEnv {
	t.Helper()
	e := &verifyCredEnv{t: t, st: storetest.New(t), logs: &bytes.Buffer{}}
	e.box, _ = secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	var err error
	if e.project, err = e.st.CreateProject(t.Context(), "misarescu/gc", "gc"); err != nil {
		t.Fatal(err)
	}
	_, e.admin = createUserWithToken(t, e.st, "admin", "secret-pass-1", domain.PresetAdmin)
	_, e.member = createUserWithToken(t, e.st, "member", "secret-pass-2", domain.PresetMember)
	_, e.viewer = createUserWithToken(t, e.st, "viewer", "secret-pass-3", domain.PresetViewer)
	if e.other, err = e.st.CreateProject(t.Context(), "misarescu/zz", "zz"); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: e.st, Log: slog.New(slog.NewTextHandler(e.logs, nil))}
	if withKey {
		s.Secrets = e.box
	}
	mux := http.NewServeMux()
	s.Register(mux)
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *verifyCredEnv) do(tok, method, path, body string) (int, string) {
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

func (e *verifyCredEnv) path(project string, rest ...string) string {
	return "/api/projects/" + project + "/verify/credentials" + strings.Join(rest, "")
}

func (e *verifyCredEnv) create(project, body string) verifyCredentialJSON {
	e.t.Helper()
	status, out := e.do(e.admin, http.MethodPost, e.path(project), body)
	if status != http.StatusCreated {
		e.t.Fatalf("POST = %d: %s", status, out)
	}
	var c verifyCredentialJSON
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

const (
	verifyUserBody = `{"target":"staging","name":"GOODREADS_USER","secret":"ana@example.com"}`
	verifyPassBody = `{"target":"staging","name":"GOODREADS_PASSWORD","secret":" correct horse battery 7c1d"}`
)

func TestVerifyCredentialsAPILifecycle(t *testing.T) { // M20, D247
	e := newVerifyCredEnv(t, true)
	user := e.create("gc", verifyUserBody)
	pass := e.create("gc", verifyPassBody)
	if user.Target != "staging" || user.Name != "GOODREADS_USER" || user.SecretHint != "••••.com" || user.CreatedBy == "" || user.UpdatedBy == "" {
		t.Fatalf("user = %+v", user)
	}
	if pass.SecretHint != "••••7c1d" {
		t.Fatalf("pass hint = %q", pass.SecretHint)
	}

	// The secret is stored sealed, kept as given, and no response, list or log
	// carries it.
	row, err := e.st.GetVerifyCredential(t.Context(), pass.ID)
	if err != nil || bytes.Contains(row.SealedSecret, []byte("correct horse")) || row.ProjectID != e.project.ID {
		t.Fatalf("stored credential = %+v, %v", row, err)
	}
	if plain, err := e.box.Decrypt(row.SealedSecret); err != nil || string(plain) != " correct horse battery 7c1d" {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}
	for _, tok := range []string{e.admin, e.member} {
		status, out := e.do(tok, http.MethodGet, e.path("gc"), "")
		if status != http.StatusOK || strings.Contains(out, "correct horse") || strings.Contains(out, "ana@example") || strings.Contains(out, "sealed") {
			t.Fatalf("list = %d: %s", status, out)
		}
		var list []verifyCredentialJSON
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 2 || list[0].Name != "GOODREADS_PASSWORD" || list[1].Name != "GOODREADS_USER" {
			t.Fatalf("list = %s, %v (want two by name)", out, err)
		}
	}
	if status, out := e.do(e.admin, http.MethodGet, e.path("gc")+"?target=prod-smoke", ""); status != http.StatusOK || strings.TrimSpace(out) != "[]" {
		t.Fatalf("list of another target = %d: %s", status, out)
	}
	if status, _ := e.do(e.admin, http.MethodGet, e.path("gc")+"?target=Bad", ""); status != http.StatusBadRequest {
		t.Errorf("list of a bad target = %d, want 400", status)
	}
	if strings.Contains(e.logs.String(), "correct horse") || strings.Contains(e.logs.String(), "ana@example") {
		t.Fatalf("a secret reached the log: %s", e.logs.String())
	}

	// A person with settings rotates the secret; the hint follows it.
	status, out := e.do(e.member, http.MethodPut, e.path("gc", "/", pass.ID.String()), `{"secret":"another-pass-0042"}`)
	if status != http.StatusOK || !strings.Contains(out, "••••0042") || strings.Contains(out, "another-pass") {
		t.Fatalf("PUT = %d: %s", status, out)
	}
	row, _ = e.st.GetVerifyCredential(t.Context(), pass.ID)
	if plain, _ := e.box.Decrypt(row.SealedSecret); string(plain) != "another-pass-0042" || row.UpdatedBy != "member" {
		t.Fatalf("rotated = %q by %q", plain, row.UpdatedBy)
	}
	// Naming the same target and name again is fine.
	if status, out := e.do(e.admin, http.MethodPut, e.path("gc", "/", pass.ID.String()), `{"target":"staging","name":"GOODREADS_PASSWORD","secret":"x-0001"}`); status != http.StatusOK {
		t.Errorf("PUT with the same target and name = %d: %s", status, out)
	}

	if status, out := e.do(e.admin, http.MethodDelete, e.path("gc", "/", user.ID.String()), ""); status != http.StatusOK {
		t.Fatalf("DELETE = %d: %s", status, out)
	}
	if status, _ := e.do(e.admin, http.MethodDelete, e.path("gc", "/", user.ID.String()), ""); status != http.StatusNotFound {
		t.Fatalf("second DELETE = %d, want 404", status)
	}
	if status, _ := e.do(e.admin, http.MethodPut, e.path("gc", "/", user.ID.String()), `{"secret":"x"}`); status != http.StatusNotFound {
		t.Fatalf("PUT of a deleted credential = %d, want 404", status)
	}
}

func TestVerifyCredentialsAPIValidation(t *testing.T) { // M20, D247
	e := newVerifyCredEnv(t, true)
	body := func(mod string) string {
		i := strings.Index(mod, "|")
		return strings.Replace(verifyUserBody, mod[:i], mod[i+1:], 1)
	}
	for name, tc := range map[string]string{
		"target with capitals": body(`staging|Staging`),
		"target with a space":  body(`staging|stag ing`),
		"empty target":         body(`staging|`),
		"target too long":      body(`staging|` + strings.Repeat("a", 41)),
		"name in lowercase":    body(`GOODREADS_USER|goodreads_user`),
		"name with a dash":     body(`GOODREADS_USER|GOODREADS-USER`),
		"name starting digit":  body(`GOODREADS_USER|1USER`),
		"empty name":           body(`GOODREADS_USER|`),
		"name too long":        body(`GOODREADS_USER|A` + strings.Repeat("B", 64)),
		"no secret":            body(`,"secret":"ana@example.com"|`),
		"blank secret":         body(`ana@example.com|   `),
		"secret with NUL":      body(`ana@example.com|a\u0000b`),
		"secret too long":      body(`ana@example.com|` + strings.Repeat("x", maxVerifySecret+1)),
	} {
		if status, out := e.do(e.admin, http.MethodPost, e.path("gc"), tc); status != http.StatusBadRequest {
			t.Errorf("%s: POST = %d (%s), want 400", name, status, out)
		}
	}
	if status, _ := e.do(e.admin, http.MethodPost, e.path("gc"), `{`); status != http.StatusBadRequest {
		t.Errorf("invalid JSON = %d, want 400", status)
	}
	if status, _ := e.do(e.admin, http.MethodPost, e.path("nope"), verifyUserBody); status != http.StatusNotFound && status != http.StatusForbidden {
		t.Errorf("POST to an unknown project = %d, want 404 or 403", status)
	}
	if list, _ := e.st.ListVerifyCredentials(t.Context(), e.project.ID, ""); len(list) != 0 {
		t.Fatalf("rejected requests stored %d credentials", len(list))
	}

	c := e.create("gc", verifyUserBody)
	if status, _ := e.do(e.admin, http.MethodPost, e.path("gc"), verifyUserBody); status != http.StatusConflict {
		t.Fatalf("duplicate name on a target = %d, want 409", status)
	}
	// The same name on another target, or in another project, is another credential.
	e.create("gc", strings.Replace(verifyUserBody, "staging", "prod-smoke", 1))
	e.create("zz", verifyUserBody)

	path := e.path("gc", "/", c.ID.String())
	for name, tc := range map[string]string{
		"rename":         `{"name":"OTHER","secret":"x"}`,
		"retarget":       `{"target":"prod-smoke","secret":"x"}`,
		"no secret":      `{}`,
		"empty secret":   `{"secret":""}`,
		"blank secret":   `{"secret":"  "}`,
		"invalid JSON":   `{`,
		"secret too big": `{"secret":"` + strings.Repeat("x", maxVerifySecret+1) + `"}`,
	} {
		if status, out := e.do(e.admin, http.MethodPut, path, tc); status != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d (%s), want 400", name, status, out)
		}
	}
	if status, _ := e.do(e.admin, http.MethodPut, e.path("gc", "/not-a-uuid"), `{"secret":"x"}`); status != http.StatusBadRequest {
		t.Errorf("PUT bad id = %d, want 400", status)
	}
	row, _ := e.st.GetVerifyCredential(t.Context(), c.ID)
	if plain, _ := e.box.Decrypt(row.SealedSecret); string(plain) != "ana@example.com" {
		t.Fatalf("a refused update changed the secret to %q", plain)
	}
}

// A credential belongs to its project: another project's id is not found, and
// a person sees and changes only the projects they hold project.settings in.
func TestVerifyCredentialsAPIAuthorization(t *testing.T) { // M20, D247, D187, D188
	e := newVerifyCredEnv(t, true)
	c := e.create("gc", verifyUserBody)
	zz := e.create("zz", verifyUserBody)
	path := e.path("gc", "/", c.ID.String())

	// A viewer lacks project.settings.
	if status, _ := e.do(e.viewer, http.MethodGet, e.path("gc"), ""); status != http.StatusForbidden {
		t.Errorf("viewer GET = %d, want 403", status)
	}
	if status, _ := e.do(e.viewer, http.MethodPost, e.path("gc"), verifyPassBody); status != http.StatusForbidden {
		t.Errorf("viewer POST = %d, want 403", status)
	}
	if status, _ := e.do(e.viewer, http.MethodPut, path, `{"secret":"x"}`); status != http.StatusForbidden {
		t.Errorf("viewer PUT = %d, want 403", status)
	}
	if status, _ := e.do(e.viewer, http.MethodDelete, path, ""); status != http.StatusForbidden {
		t.Errorf("viewer DELETE = %d, want 403", status)
	}
	// The member holds project.settings in gc, and is no member of zz.
	if status, _ := e.do(e.member, http.MethodGet, e.path("zz"), ""); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Errorf("member GET of another project = %d, want 403 or 404", status)
	}
	if status, _ := e.do(e.member, http.MethodDelete, e.path("zz", "/", zz.ID.String()), ""); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Errorf("member DELETE in another project = %d, want 403 or 404", status)
	}
	if status, _ := e.do("", http.MethodGet, e.path("gc"), ""); status != http.StatusUnauthorized {
		t.Errorf("anonymous GET = %d, want 401", status)
	}
	// A credential of zz is not reachable through gc, even for an administrator.
	if status, _ := e.do(e.admin, http.MethodDelete, e.path("gc", "/", zz.ID.String()), ""); status != http.StatusNotFound {
		t.Errorf("DELETE of another project's credential through gc = %d, want 404", status)
	}
	if status, _ := e.do(e.admin, http.MethodPut, e.path("gc", "/", zz.ID.String()), `{"secret":"x"}`); status != http.StatusNotFound {
		t.Errorf("PUT of another project's credential through gc = %d, want 404", status)
	}
	if _, err := e.st.GetVerifyCredential(t.Context(), zz.ID); err != nil {
		t.Errorf("zz's credential: %v", err)
	}
	if _, err := e.st.GetVerifyCredential(t.Context(), uuid.New()); err == nil {
		t.Error("an unknown credential exists")
	}
	if list, _ := e.st.ListVerifyCredentials(t.Context(), e.project.ID, ""); len(list) != 1 || list[0].ID != c.ID {
		t.Fatalf("a refused request changed gc's credentials: %+v", list)
	}
}

func TestVerifyCredentialsAPIWithoutKey(t *testing.T) { // M20, D247
	e := newVerifyCredEnv(t, false)
	if status, _ := e.do(e.admin, http.MethodPost, e.path("gc"), verifyUserBody); status != http.StatusServiceUnavailable {
		t.Fatalf("POST without a credentials key = %d, want 503", status)
	}
	if status, _ := e.do(e.admin, http.MethodGet, e.path("gc"), ""); status != http.StatusOK {
		t.Fatalf("GET without a credentials key = %d, want 200", status)
	}
}
