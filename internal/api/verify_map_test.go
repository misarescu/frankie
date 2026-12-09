package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
)

// mapWriter is the project's tracker as the API writes to it: it records the
// issue and keeps it, as the writer does.
type mapWriter struct {
	st    *store.Store
	wrote []issuewrite.Request
}

func (w *mapWriter) Write(ctx context.Context, req issuewrite.Request) (issuewrite.Result, error) {
	w.wrote = append(w.wrote, req)
	is, err := w.st.CreateIssue(ctx, store.NewIssue{ProjectID: req.ProjectID, Type: req.Type, Title: req.Title, Spec: req.Body, Labels: req.Labels,
		Status: domain.IssueDraft, CreatedBy: req.CreatedBy, SourceRef: "ref-" + uuid.NewString()})
	return issuewrite.Result{Issue: is}, err
}

func mapServer(t *testing.T, files map[string]string) (*store.Store, string, *mapWriter) {
	t.Helper()
	w := &mapWriter{}
	repo := &editorRepo{files: files}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		w.st = s.Store
		s.IssueWriter = w
		s.Editor = &configedit.Editor{Repo: repo, Issues: s.Store, Models: func(context.Context) (configedit.Models, error) { return configedit.Models{}, nil }}
	})
	return st, srv.URL + "/api/projects/" + queueProject(t, st).KeyPrefix + "/verify/map", w
}

// M20, D251: a member asks for the map from the Verify page: the issue is
// written with the verify-map label, made ready and requested to start, and the
// answer names it; asking again while it is open is a conflict.
func TestStartVerifyMap_M20(t *testing.T) {
	st, url, w := mapServer(t, map[string]string{".factory/config.yaml": verifyTestConfig})
	var got startVerifyMapResponse
	if code := postDecode(t, url, `{}`, &got); code != http.StatusAccepted || got.Key == "" || got.Kind != "map" {
		t.Fatalf("start = %d %+v", code, got)
	}
	if len(w.wrote) != 1 || w.wrote[0].Title != "Write the Verify feature map" || !slices.Contains(w.wrote[0].Labels, domain.LabelVerifyMap) || w.wrote[0].CreatedBy != testActorName {
		t.Fatalf("wrote %+v", w.wrote)
	}
	is, err := st.GetIssueByKey(t.Context(), got.Key)
	if err != nil {
		t.Fatal(err)
	}
	if is.Status != domain.IssueReady || is.StartRequestedAt == nil {
		t.Errorf("issue = %+v, want ready and requested to start", is)
	}
	if code := postDecode(t, url, `{"kind":"map"}`, nil); code != http.StatusConflict {
		t.Errorf("a second request = %d, want 409 while the first is open", code)
	}
	if len(w.wrote) != 1 {
		t.Errorf("wrote %d issues", len(w.wrote))
	}
}

// With a map, the same endpoint writes the maintenance issue instead, and the
// map's own request is refused; without one, maintenance is.
func TestStartVerifyMapKinds_M20(t *testing.T) {
	mapped := map[string]string{".factory/config.yaml": verifyTestConfig, ".factory/verify/README.md": "# map", ".factory/verify/features/a.md": "a"}
	_, url, w := mapServer(t, mapped)
	if code := postDecode(t, url, `{"kind":"map"}`, nil); code != http.StatusConflict {
		t.Errorf("map of a mapped project = %d, want 409", code)
	}
	var got startVerifyMapResponse
	if code := postDecode(t, url, `{"kind":"maintain"}`, &got); code != http.StatusAccepted || got.Kind != "maintain" {
		t.Fatalf("maintain = %d %+v", code, got)
	}
	if len(w.wrote) != 1 || !slices.Contains(w.wrote[0].Labels, domain.LabelVerifyMaintain) || !strings.HasPrefix(w.wrote[0].Title, "Update") {
		t.Errorf("wrote %+v", w.wrote)
	}

	_, url, w = mapServer(t, map[string]string{".factory/config.yaml": verifyTestConfig})
	if code := postDecode(t, url, `{"kind":"maintain"}`, nil); code != http.StatusConflict || len(w.wrote) != 0 {
		t.Errorf("maintain without a map = %d, wrote %d", code, len(w.wrote))
	}
	if code := postDecode(t, url, `{"kind":"other"}`, nil); code != http.StatusBadRequest {
		t.Errorf("an unknown kind = %d, want 400", code)
	}
}

// frk-30, D286: a maintenance issue written from the endpoint carries the
// proven changes, with an absolute evidence link built from the web UI's
// origin, and marks them read with its own key so the next update does not
// repeat them.
func TestStartVerifyMapFeedsProvenChanges_frk30(t *testing.T) {
	w := &mapWriter{}
	repo := &editorRepo{files: map[string]string{
		".factory/config.yaml":          verifyTestConfig,
		".factory/verify/README.md":     "# map",
		".factory/verify/features/a.md": "a",
	}}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{PublicURL: "https://frankie.example.org"}, func(s *Server) {
		w.st = s.Store
		s.IssueWriter = w
		s.Editor = &configedit.Editor{Repo: repo, Issues: s.Store, Models: func(context.Context) (configedit.Models, error) { return configedit.Models{}, nil }}
	})
	p := queueProject(t, st)
	rel := mustAPIRelease(t, st, p)
	v, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel.ID,
		BudgetUSD: 3, TemporalWorkflowID: "verify/x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartVerifyRun(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	ev, err := st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "verify/x/1.png", Kind: domain.EvidenceScreenshot,
		ContentType: "image/png", SizeBytes: 10, Caption: "board"})
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "Move a card", Status: domain.IssueMerged, CreatedBy: "frankie"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordVerifyChanges(t.Context(), []store.NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: is.ID,
		Status: domain.ChangeVerified, Notes: "works", Steps: []string{"open the board", "drag a card"}, EvidenceIDs: []uuid.UUID{ev.ID}}}); err != nil {
		t.Fatal(err)
	}

	url := srv.URL + "/api/projects/" + p.KeyPrefix + "/verify/map"
	var got startVerifyMapResponse
	if code := postDecode(t, url, `{"kind":"maintain"}`, &got); code != http.StatusAccepted {
		t.Fatalf("start maintain = %d %+v", code, got)
	}
	body := w.wrote[0].Body
	for _, want := range []string{"### " + is.Key + ": Move a card", "1. open the board", "2. drag a card",
		"https://frankie.example.org/api/verify/evidence/" + ev.ID.String()} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	unmapped, err := st.ListUnmappedVerifiedChanges(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(unmapped) != 0 {
		t.Errorf("unmapped changes = %+v, want the proof marked with %s", unmapped, got.Key)
	}
}

// A project with no verify target has nothing to prove the map against.
func TestStartVerifyMapNeedsATarget_M20(t *testing.T) {
	_, url, w := mapServer(t, map[string]string{".factory/config.yaml": "stages: []\n"})
	if code := postDecode(t, url, `{}`, nil); code != http.StatusConflict || len(w.wrote) != 0 {
		t.Errorf("no targets = %d, wrote %d", code, len(w.wrote))
	}
}

// Only a person who may run Verify asks for it.
func TestStartVerifyMapPermission_M20(t *testing.T) {
	st, url, w := mapServer(t, map[string]string{".factory/config.yaml": verifyTestConfig})
	_, viewer := createUserWithToken(t, st, "viewer2", "viewer password 2", domain.PresetViewer)
	if code, _ := flagsDo(t, http.MethodPost, url, viewer, `{}`); code != http.StatusForbidden || len(w.wrote) != 0 {
		t.Errorf("a viewer's request = %d, wrote %d", code, len(w.wrote))
	}
}
