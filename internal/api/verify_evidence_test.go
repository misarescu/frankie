package api

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/store"
)

// evidenceFx is a Verify run of project gc with its evidence in an object store
// on disk.
type evidenceFx struct {
	st      *store.Store
	url     string
	objects objectstore.Store
	vr      store.VerifyRun
	project domain.Project
}

func newEvidenceFx(t *testing.T, withStore bool) *evidenceFx {
	t.Helper()
	var objects objectstore.Store
	if withStore {
		fs, err := objectstore.NewFS(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		objects = fs
	}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Objects = objects })
	is, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetProject(t.Context(), is.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	vr, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, BudgetUSD: 3,
		TemporalWorkflowID: "verify/x", RequestedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return &evidenceFx{st: st, url: srv.URL, objects: objects, vr: vr, project: p}
}

// add keeps an object and records it as evidence of the run.
func (f *evidenceFx) add(t *testing.T, ext, contentType string, kind domain.EvidenceKind, data []byte) store.VerifyEvidence {
	t.Helper()
	id := uuid.New()
	key := "verify/" + f.vr.ID.String() + "/" + id.String() + "." + ext
	if f.objects != nil {
		if err := f.objects.Put(t.Context(), key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
			t.Fatal(err)
		}
	}
	e, err := f.st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{ID: id, VerifyRunID: f.vr.ID, ObjectKey: key, Kind: kind, ContentType: contentType,
		SizeBytes: int64(len(data)), Caption: "c"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *evidenceFx) get(t *testing.T, id, token string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/api/verify/evidence/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, b
}

// M20, D216, D249: evidence is streamed with the type it was kept as, and
// nothing the browser could run: it may not be sniffed into a page, and the
// page it would be has no script, form or frame.
func TestGetVerifyEvidence_M20(t *testing.T) {
	f := newEvidenceFx(t, true)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 100)...)
	img := f.add(t, "png", "image/png", domain.EvidenceScreenshot, png)
	text := f.add(t, "txt", "text/plain; charset=utf-8", domain.EvidenceResponse, []byte("<script>alert(1)</script>"))
	blob := f.add(t, "bin", "application/octet-stream", domain.EvidenceOther, []byte{0, 1, 2})

	for name, tc := range map[string]struct {
		e           store.VerifyEvidence
		data        []byte
		contentType string
		disposition string
	}{
		"an image":     {img, png, "image/png", "inline"},
		"text":         {text, []byte("<script>alert(1)</script>"), "text/plain; charset=utf-8", "inline"},
		"opaque bytes": {blob, []byte{0, 1, 2}, "application/octet-stream", "attachment"},
	} {
		code, h, body := f.get(t, tc.e.ID.String(), testToken)
		if code != http.StatusOK || !bytes.Equal(body, tc.data) {
			t.Errorf("%s = %d with %d bytes, want 200 with %d", name, code, len(body), len(tc.data))
			continue
		}
		if h.Get("Content-Type") != tc.contentType || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") ||
			!strings.HasPrefix(h.Get("Content-Disposition"), tc.disposition+";") || h.Get("Content-Length") == "" || !strings.Contains(h.Get("Cache-Control"), "private") {
			t.Errorf("%s headers = %v", name, h)
		}
	}
}

// What is not found is 404: an id that is not one, evidence that is not there,
// an object that is gone, and a deployment that keeps none.
func TestGetVerifyEvidenceNotFound_M20(t *testing.T) {
	f := newEvidenceFx(t, true)
	e := f.add(t, "txt", "text/plain; charset=utf-8", domain.EvidenceLog, []byte("log"))
	if err := f.objects.Delete(t.Context(), e.ObjectKey); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"not an id": "nope", "unknown evidence": uuid.NewString(), "a gone object": e.ID.String()} {
		if code, _, _ := f.get(t, id, testToken); code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", name, code)
		}
	}

	none := newEvidenceFx(t, false)
	kept := none.add(t, "txt", "text/plain; charset=utf-8", domain.EvidenceLog, []byte("log"))
	if code, _, _ := none.get(t, kept.ID.String(), testToken); code != http.StatusNotFound {
		t.Errorf("without an object store = %d, want 404", code)
	}
}

// A person sees the evidence of the projects they may see (project.view), and
// no other's.
func TestGetVerifyEvidencePermission_M20(t *testing.T) {
	f := newEvidenceFx(t, true)
	e := f.add(t, "txt", "text/plain; charset=utf-8", domain.EvidenceLog, []byte("log"))
	_, viewer := createUserWithToken(t, f.st, "vic", "a long password 1", domain.PresetViewer)
	_, outsider := createUserWithToken(t, f.st, "otto", "a long password 1", "")
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"an administrator":       {testToken, http.StatusOK},
		"a viewer":               {viewer, http.StatusOK},
		"a person of no project": {outsider, http.StatusForbidden},
		"nobody":                 {"", http.StatusUnauthorized},
	} {
		if code, _, _ := f.get(t, e.ID.String(), tc.token); code != tc.want {
			t.Errorf("%s = %d, want %d", name, code, tc.want)
		}
	}
}

// M20, D249: the agent run of a Verify run has no issue; it belongs to the
// run's project, a person who sees the project reads it, and its page names the
// Verify run and the target.
func TestVerifyAgentRunAccess_M20(t *testing.T) {
	f := newEvidenceFx(t, false)
	run, err := f.st.VerifyRunRun(t.Context(), store.NewRun{VerifyRunID: f.vr.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "verifier",
		TemporalWorkflowID: "verify/" + f.vr.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	_, viewer := createUserWithToken(t, f.st, "vic", "a long password 1", domain.PresetViewer)
	_, outsider := createUserWithToken(t, f.st, "otto", "a long password 1", "")
	url := f.url + "/api/runs/" + run.ID.String()
	if code, body := flagsDo(t, http.MethodGet, url, viewer, ""); code != http.StatusOK ||
		!strings.Contains(string(body), f.vr.ID.String()) || !strings.Contains(string(body), `"VerifyTarget":"staging"`) {
		t.Errorf("a viewer reads the run: %d %s", code, body)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, outsider, ""); code != http.StatusForbidden {
		t.Errorf("a person of no project reads the run: %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, testToken, ""); code != http.StatusOK {
		t.Errorf("an administrator reads the run: %d", code)
	}
}
