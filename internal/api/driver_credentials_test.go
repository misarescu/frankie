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

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

type driverCredEnv struct {
	t      *testing.T
	st     *store.Store
	box    *secrets.Box
	logs   *bytes.Buffer
	srv    *httptest.Server
	admin  string
	member string
	viewer string
}

func newDriverCredEnv(t *testing.T, withKey bool) *driverCredEnv {
	t.Helper()
	e := &driverCredEnv{t: t, st: storetest.New(t), logs: &bytes.Buffer{}}
	e.box, _ = secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	_, e.admin = createUserWithToken(t, e.st, "admin", "secret-pass-1", domain.PresetAdmin)
	_, e.member = createUserWithToken(t, e.st, "member", "secret-pass-2", domain.PresetMember)
	_, e.viewer = createUserWithToken(t, e.st, "viewer", "secret-pass-3", domain.PresetViewer)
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

func (e *driverCredEnv) do(tok, method, path, body string) (int, string) {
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

func (e *driverCredEnv) create(body string) driverCredentialJSON {
	e.t.Helper()
	status, out := e.do(e.admin, http.MethodPost, "/api/driver-credentials", body)
	if status != http.StatusCreated {
		e.t.Fatalf("POST = %d: %s", status, out)
	}
	var c driverCredentialJSON
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

const (
	argoBody = `{"name":"stage-argocd","kind":"argocd","endpoint":"https://argocd.example.com/","secret":"argo-super-secret-9f3a"}`
	regBody  = `{"name":"ghcr","kind":"oci-registry","endpoint":"GHCR.io","username":"bot","secret":"ghp-registry-secret-77c1"}`
)

func TestDriverCredentialsAPILifecycle(t *testing.T) { // M17, D207
	e := newDriverCredEnv(t, true)
	argo := e.create(argoBody)
	reg := e.create(regBody)
	if argo.Endpoint != "https://argocd.example.com" || argo.Username != "" || argo.SecretHint != "••••9f3a" || argo.CreatedBy == "" {
		t.Fatalf("argocd = %+v", argo)
	}
	if reg.Endpoint != "ghcr.io" || reg.Username != "bot" || reg.SecretHint != "••••77c1" {
		t.Fatalf("registry = %+v", reg)
	}

	// The secret is stored sealed, and no response, list or log carries it.
	row, err := e.st.GetDriverCredential(t.Context(), reg.ID)
	if err != nil || bytes.Contains(row.SealedSecret, []byte("ghp-registry-secret")) {
		t.Fatalf("stored secret is not sealed: %v", err)
	}
	if plain, err := e.box.Decrypt(row.SealedSecret); err != nil || string(plain) != "ghp-registry-secret-77c1" {
		t.Fatalf("sealed secret opens to %q, %v", plain, err)
	}
	for _, tok := range []string{e.admin, e.member, e.viewer} {
		status, out := e.do(tok, http.MethodGet, "/api/driver-credentials", "")
		if status != http.StatusOK || strings.Contains(out, "super-secret") || strings.Contains(out, "registry-secret") || strings.Contains(out, "secret_sealed") {
			t.Fatalf("list = %d: %s", status, out)
		}
		var list []driverCredentialJSON
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 2 || list[0].Name != "ghcr" {
			t.Fatalf("list = %s, %v (want two by name)", out, err)
		}
	}
	if strings.Contains(e.logs.String(), "secret-") {
		t.Fatalf("a secret reached the log: %s", e.logs.String())
	}

	// An update without a secret keeps it and its hint.
	status, out := e.do(e.admin, http.MethodPut, "/api/driver-credentials/"+reg.ID.String(), `{"endpoint":"registry.example.com:5000","username":"bot2"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d: %s", status, out)
	}
	var upd driverCredentialJSON
	_ = json.Unmarshal([]byte(out), &upd)
	if upd.Endpoint != "registry.example.com:5000" || upd.Username != "bot2" || upd.SecretHint != "••••77c1" || strings.Contains(out, "registry-secret") {
		t.Fatalf("updated = %s", out)
	}
	row, _ = e.st.GetDriverCredential(t.Context(), reg.ID)
	if plain, _ := e.box.Decrypt(row.SealedSecret); string(plain) != "ghp-registry-secret-77c1" {
		t.Fatalf("secret after update without one = %q", plain)
	}
	// A given secret replaces it and its hint.
	status, out = e.do(e.admin, http.MethodPut, "/api/driver-credentials/"+reg.ID.String(), `{"secret":"new-token-0042"}`)
	if status != http.StatusOK || !strings.Contains(out, "••••0042") {
		t.Fatalf("PUT secret = %d: %s", status, out)
	}
	row, _ = e.st.GetDriverCredential(t.Context(), reg.ID)
	if plain, _ := e.box.Decrypt(row.SealedSecret); string(plain) != "new-token-0042" {
		t.Fatalf("rotated secret = %q", plain)
	}

	if status, out = e.do(e.admin, http.MethodDelete, "/api/driver-credentials/"+argo.ID.String(), ""); status != http.StatusOK {
		t.Fatalf("DELETE = %d: %s", status, out)
	}
	if status, _ = e.do(e.admin, http.MethodDelete, "/api/driver-credentials/"+argo.ID.String(), ""); status != http.StatusNotFound {
		t.Fatalf("second DELETE = %d, want 404", status)
	}
	if status, _ = e.do(e.admin, http.MethodPut, "/api/driver-credentials/"+argo.ID.String(), `{}`); status != http.StatusNotFound {
		t.Fatalf("PUT of a deleted credential = %d, want 404", status)
	}
}

func TestDriverCredentialsAPIValidation(t *testing.T) { // M17, D207
	e := newDriverCredEnv(t, true)
	argo := func(mod string) string {
		return strings.Replace(argoBody, mod[:strings.Index(mod, "|")], mod[strings.Index(mod, "|")+1:], 1)
	}
	reg := func(mod string) string {
		return strings.Replace(regBody, mod[:strings.Index(mod, "|")], mod[strings.Index(mod, "|")+1:], 1)
	}
	for name, tc := range map[string]string{
		"unknown kind":            argo(`"kind":"argocd"|"kind":"ssh"`),
		"name with capitals":      argo(`stage-argocd|Stage`),
		"name with a space":       argo(`stage-argocd|stage argocd`),
		"empty name":              argo(`stage-argocd|`),
		"name starts with a dash": argo(`stage-argocd|-stage`),
		"argocd without scheme":   argo(`https://argocd.example.com/|argocd.example.com`),
		"argocd with a path":      argo(`https://argocd.example.com/|https://argocd.example.com/argo`),
		"argocd with credentials": argo(`https://argocd.example.com/|https://u:p@argocd.example.com`),
		"argocd with a query":     argo(`https://argocd.example.com/|https://argocd.example.com/?x=1`),
		"argocd ftp":              argo(`https://argocd.example.com/|ftp://argocd.example.com`),
		"argocd no secret":        argo(`,"secret":"argo-super-secret-9f3a"|`),
		"argocd blank secret":     argo(`argo-super-secret-9f3a|  `),
		"secret with whitespace":  argo(`argo-super-secret-9f3a|argo secret`),
		"registry with scheme":    reg(`GHCR.io|https://ghcr.io`),
		"registry with a path":    reg(`GHCR.io|ghcr.io/misarescu`),
		"registry no username":    reg(`"username":"bot",|`),
		"registry no endpoint":    reg(`GHCR.io|`),
		"registry bad port":       reg(`GHCR.io|ghcr.io:port`),
	} {
		if status, out := e.do(e.admin, http.MethodPost, "/api/driver-credentials", tc); status != http.StatusBadRequest {
			t.Errorf("%s: POST = %d (%s), want 400", name, status, out)
		}
	}
	if list, _ := e.st.ListDriverCredentials(t.Context()); len(list) != 0 {
		t.Fatalf("rejected requests stored %d credentials", len(list))
	}

	a := e.create(argoBody)
	if status, _ := e.do(e.admin, http.MethodPost, "/api/driver-credentials", argoBody); status != http.StatusConflict {
		t.Fatalf("duplicate name = %d, want 409", status)
	}
	path := "/api/driver-credentials/" + a.ID.String()
	for name, body := range map[string]string{
		"kind change":   `{"kind":"oci-registry"}`,
		"rename":        `{"name":"other"}`,
		"bad endpoint":  `{"endpoint":"https://argocd.example.com/path"}`,
		"empty secret":  `{"secret":""}`,
		"invalid JSON":  `{`,
		"secret spaces": `{"secret":"a b"}`,
	} {
		if status, out := e.do(e.admin, http.MethodPut, path, body); status != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d (%s), want 400", name, status, out)
		}
	}
	// An update that names the same name and kind is fine.
	if status, out := e.do(e.admin, http.MethodPut, path, `{"name":"stage-argocd","kind":"argocd","endpoint":"http://argocd.stages.svc"}`); status != http.StatusOK {
		t.Errorf("PUT same name and kind = %d: %s", status, out)
	}
	if status, _ := e.do(e.admin, http.MethodPut, "/api/driver-credentials/not-a-uuid", `{}`); status != http.StatusBadRequest {
		t.Errorf("PUT bad id = %d, want 400", status)
	}
}

func TestDriverCredentialsAPIAuthorization(t *testing.T) { // M17, D207, D146
	e := newDriverCredEnv(t, true)
	c := e.create(argoBody)
	path := "/api/driver-credentials/" + c.ID.String()
	for who, tok := range map[string]string{"member": e.member, "viewer": e.viewer} {
		if status, _ := e.do(tok, http.MethodPost, "/api/driver-credentials", regBody); status != http.StatusForbidden {
			t.Errorf("%s POST = %d, want 403", who, status)
		}
		if status, _ := e.do(tok, http.MethodPut, path, `{"endpoint":"http://x"}`); status != http.StatusForbidden {
			t.Errorf("%s PUT = %d, want 403", who, status)
		}
		if status, _ := e.do(tok, http.MethodDelete, path, ""); status != http.StatusForbidden {
			t.Errorf("%s DELETE = %d, want 403", who, status)
		}
	}
	if status, _ := e.do("", http.MethodGet, "/api/driver-credentials", ""); status != http.StatusUnauthorized {
		t.Errorf("anonymous GET = %d, want 401", status)
	}
	if list, _ := e.st.ListDriverCredentials(t.Context()); len(list) != 1 || list[0].Endpoint != "https://argocd.example.com" {
		t.Fatalf("a refused write changed the credentials: %+v", list)
	}
}

func TestDriverCredentialsAPIWithoutKey(t *testing.T) { // M17, D207
	e := newDriverCredEnv(t, false)
	if status, _ := e.do(e.admin, http.MethodPost, "/api/driver-credentials", argoBody); status != http.StatusServiceUnavailable {
		t.Fatalf("POST without a credentials key = %d, want 503", status)
	}
	if status, _ := e.do(e.admin, http.MethodGet, "/api/driver-credentials", ""); status != http.StatusOK {
		t.Fatalf("GET without a credentials key = %d, want 200", status)
	}
}
