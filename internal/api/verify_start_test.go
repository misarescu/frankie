package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// fakeVerifier records the Verify runs it is asked to start.
type fakeVerifier struct {
	started []activities.VerifyStart
	id      uuid.UUID
	err     error
}

func (f *fakeVerifier) Start(_ context.Context, in activities.VerifyStart) (uuid.UUID, error) {
	f.started = append(f.started, in)
	if f.err != nil {
		return uuid.Nil, f.err
	}
	return f.id, nil
}

// M20, D249: a person with verify.run starts a Verify run of a target on
// demand; the answer is 202 with the run's id, and the run is asked for by the
// person, as an on-demand run, in the project the route names.
func TestStartVerifyRun_M20(t *testing.T) {
	v := &fakeVerifier{id: uuid.New()}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Verifier = v })
	is, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/api/projects/gc/verify/runs"

	var got startVerifyResponse
	if code := postDecode(t, url, `{"target":"staging"}`, &got); code != http.StatusAccepted || got.ID != v.id.String() {
		t.Fatalf("start = %d %+v, want 202 with %s", code, got, v.id)
	}
	want := activities.VerifyStart{ProjectID: is.ProjectID, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, By: testActorName}
	if len(v.started) != 1 || !reflect.DeepEqual(v.started[0], want) {
		t.Errorf("started %+v, want %+v", v.started, want)
	}

	for name, tc := range map[string]struct {
		url, body string
		want      int
	}{
		"no target":          {url, `{}`, http.StatusBadRequest},
		"a bad target name":  {url, `{"target":"Stage 1"}`, http.StatusBadRequest},
		"not JSON":           {url, `nope`, http.StatusBadRequest},
		"an unknown project": {srv.URL + "/api/projects/zz/verify/runs", `{"target":"staging"}`, http.StatusNotFound},
	} {
		if code := postDecode(t, tc.url, tc.body, nil); code != tc.want {
			t.Errorf("%s = %d, want %d", name, code, tc.want)
		}
	}
	if len(v.started) != 1 {
		t.Errorf("started %d runs; a refused request starts none", len(v.started))
	}
}

// Why a run is not started decides the answer: the target is not there (404),
// it may not be started this way (400), a run of it is active or the repository
// cannot start one (409), or the start itself failed (502).
func TestStartVerifyRunRefusals_M20(t *testing.T) {
	v := &fakeVerifier{}
	_, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Verifier = v })
	url := srv.URL + "/api/projects/gc/verify/runs"
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"an unknown target":   {fmt.Errorf("%w: %q", activities.ErrVerifyTargetUnknown, "qa"), http.StatusNotFound},
		"not on demand":       {fmt.Errorf("%w", activities.ErrVerifyNotOnDemand), http.StatusBadRequest},
		"a run is active":     {fmt.Errorf("%w: run x", activities.ErrVerifyTargetBusy), http.StatusConflict},
		"a config that fails": {fmt.Errorf("%w: yaml", activities.ErrVerifyConfig), http.StatusConflict},
		"the workflow fails":  {errors.New("temporal unavailable"), http.StatusBadGateway},
	} {
		v.err = tc.err
		code, body := flagsDo(t, http.MethodPost, url, testToken, `{"target":"staging"}`)
		if code != tc.want {
			t.Errorf("%s = %d (%s), want %d", name, code, body, tc.want)
		}
		if tc.want == http.StatusBadGateway && strings.Contains(string(body), "temporal") {
			t.Errorf("%s: the answer leaks the cause: %s", name, body)
		}
	}
}

func TestStartVerifyRunWithoutWorkflows_M20(t *testing.T) {
	_, srv, _, _ := testServer(t)
	if code := postDecode(t, srv.URL+"/api/projects/gc/verify/runs", `{"target":"staging"}`, nil); code != http.StatusServiceUnavailable {
		t.Errorf("start without workflows = %d, want 503", code)
	}
}

// verify.run is the permission of the route, held in the project it acts on:
// a member starts a run, a viewer and a person of another project may not, and
// a signed-out caller is not let in.
func TestStartVerifyRunPermission_M20(t *testing.T) {
	v := &fakeVerifier{id: uuid.New()}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Verifier = v })
	url := srv.URL + "/api/projects/gc/verify/runs"
	_, member := createUserWithToken(t, st, "mia", "a long password 1", domain.PresetMember)
	_, viewer := createUserWithToken(t, st, "vic", "a long password 1", domain.PresetViewer)
	_, outsider := createUserWithToken(t, st, "otto", "a long password 1", "")
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"a member":               {member, http.StatusAccepted},
		"a viewer":               {viewer, http.StatusForbidden},
		"a person of no project": {outsider, http.StatusForbidden},
		"nobody":                 {"", http.StatusUnauthorized},
	} {
		if code, body := flagsDo(t, http.MethodPost, url, tc.token, `{"target":"staging"}`); code != tc.want {
			t.Errorf("%s = %d (%s), want %d", name, code, body, tc.want)
		}
	}
	if len(v.started) != 1 {
		t.Errorf("started %d runs, want the member's one", len(v.started))
	}
}
