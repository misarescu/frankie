package api

import (
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
)

// M21 D276: a project's sizes per role are listed beside the suggestion from
// recent steps and the platform's cap; a member sets and resets one, a viewer
// reads, and a size over the cap or with a request above its limit is refused.
func TestProjectSizes_M21(t *testing.T) {
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		s.PodMax = sizing.Cap{CPU: resource.MustParse("2"), Memory: resource.MustParse("3Gi")}
	})
	ctx := t.Context()
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	url := srv.URL + "/api/projects/gc/sizes"

	// Five finished coder steps with every reading, and one without.
	for i := range 6 {
		sr, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: run.ID, StepID: "implement", Attempt: i + 1, Kind: domain.StepAgent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetStepRunStartup(ctx, sr.ID, store.StepStartupRecord{Role: "coder"}); err != nil {
			t.Fatal(err)
		}
		if i < 5 {
			res := domain.StepResources{PeakMemoryBytes: 1 << 30, CPUSeconds: 30, PeakCPUMillicores: 900}
			if _, err := st.SetStepRunResources(ctx, sr.ID, res); err != nil {
				t.Fatal(err)
			}
		}
		for _, tr := range [][2]domain.ExecStatus{{domain.ExecPending, domain.ExecRunning}, {domain.ExecRunning, domain.ExecSucceeded}} {
			if _, err := st.TransitionStepRun(ctx, sr.ID, tr[0], tr[1]); err != nil {
				t.Fatal(err)
			}
		}
	}

	var got roleSizesJSON
	if code := getJSON(t, url, &got); code != http.StatusOK {
		t.Fatalf("GET sizes = %d", code)
	}
	if got.Cap != (sizeCapJSON{CPU: "2", Memory: "3Gi"}) || got.MinSamples != sizing.MinSamples || len(got.Roles) != 1 {
		t.Fatalf("sizes = %+v; want the cap, the minimum and one role", got)
	}
	if r := got.Roles[0]; r.Role != "coder" || r.Current != nil || r.Samples != 5 || r.Suggested == nil || r.Suggested.Memory != "1280Mi" || r.Suggested.CPULimit != "1" {
		t.Errorf("coder row = %+v, suggested %+v; want 5 samples, 1280Mi and a 1 CPU limit", r, r.Suggested)
	}

	if code, _ := flagsDo(t, http.MethodGet, url, viewerTok, ""); code != http.StatusOK {
		t.Errorf("viewer GET sizes = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET sizes without a token = %d, want 401", code)
	}
	if code := getJSON(t, srv.URL+"/api/projects/nope/sizes", nil); code != http.StatusNotFound {
		t.Errorf("GET sizes of an unknown project = %d, want 404", code)
	}

	coder := url + "/coder"
	good := `{"cpuRequest":"500m","cpuLimit":"1","memory":"1280Mi"}`
	if code, _ := flagsDo(t, http.MethodPut, coder, viewerTok, good); code != http.StatusForbidden {
		t.Errorf("viewer PUT size = %d, want 403", code)
	}
	for name, tt := range map[string]struct{ body, want string }{
		"over the cpu cap":    {`{"cpuRequest":"500m","cpuLimit":"4","memory":"1Gi"}`, "above the platform's cap"},
		"over the memory":     {`{"cpuRequest":"500m","cpuLimit":"1","memory":"4Gi"}`, "above the platform's cap"},
		"request above limit": {`{"cpuRequest":"2","cpuLimit":"1","memory":"1Gi"}`, "above cpuLimit"},
		"not a quantity":      {`{"cpuRequest":"fast","cpuLimit":"1","memory":"1Gi"}`, "not a quantity"},
		"missing fields":      {`{}`, "not a quantity"},
	} {
		if code, body := flagsDo(t, http.MethodPut, coder, memberTok, tt.body); code != http.StatusUnprocessableEntity || !strings.Contains(string(body), tt.want) {
			t.Errorf("PUT size %s = %d %s, want 422 mentioning %q", name, code, body, tt.want)
		}
	}
	if code, _ := flagsDo(t, http.MethodPut, url+"/Bad_Role", memberTok, good); code != http.StatusBadRequest {
		t.Errorf("PUT size of a bad role name = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, srv.URL+"/api/projects/nope/sizes/coder", memberTok, good); code != http.StatusNotFound {
		t.Errorf("PUT size of an unknown project = %d, want 404", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Roles[0].Current != nil {
		t.Fatalf("a refused PUT changed the sizes: %d, %+v", code, got)
	}

	code, body := flagsDo(t, http.MethodPut, coder, memberTok, good)
	if code != http.StatusOK {
		t.Fatalf("member PUT size = %d: %s", code, body)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Roles[0].Current == nil || *got.Roles[0].Current != (sizing.Size{CPURequest: "500m", CPULimit: "1", Memory: "1280Mi"}) || got.Roles[0].UpdatedBy == "" {
		t.Fatalf("sizes after PUT = %d, %+v", code, got)
	}

	var settings projectSettingsJSON
	if code := getJSON(t, srv.URL+"/api/projects/gc/settings", &settings); code != http.StatusOK || len(settings.Changes) != 1 || settings.Changes[0].Setting != "pod_size.coder" || settings.Changes[0].To == "" {
		t.Errorf("settings after PUT = %d, %+v; want the change recorded", code, settings)
	}

	if code, _ := flagsDo(t, http.MethodDelete, coder, viewerTok, ""); code != http.StatusForbidden {
		t.Errorf("viewer DELETE size = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, coder, memberTok, ""); code != http.StatusOK {
		t.Fatalf("member DELETE size = %d", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, coder, memberTok, ""); code != http.StatusNotFound {
		t.Errorf("DELETE of a size that is not set = %d, want 404", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Roles[0].Current != nil {
		t.Errorf("sizes after DELETE = %d, %+v", code, got)
	}
}
