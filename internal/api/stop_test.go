package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

type fakeCanceler struct{ canceled []string }

func (f *fakeCanceler) CancelWorkflow(_ context.Context, workflowID, _ string) error {
	f.canceled = append(f.canceled, workflowID)
	return nil
}

// D226: stopping a running issue cancels its run's workflow and marks the
// issue stopped; an issue that is not running is refused and nothing stops.
func TestStopIssues(t *testing.T) {
	c := &fakeCanceler{}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Canceler = c })
	ctx := t.Context()
	is, _ := st.GetIssue(ctx, run.IssueID)

	if code := postDecode(t, srv.URL+"/api/issues/stop", `{"keys":["`+is.Key+`","gc-99"]}`, nil); code != http.StatusNotFound {
		t.Errorf("stop of an unknown issue = %d, want 404", code)
	}

	var got stopResponse
	if code := postDecode(t, srv.URL+"/api/issues/stop", `{"keys":["`+is.Key+`"]}`, &got); code != http.StatusOK {
		t.Fatalf("stop = %d", code)
	}
	if !slices.Equal(got.Stopped, []string{is.Key}) || !slices.Equal(c.canceled, []string{run.TemporalWorkflowID}) {
		t.Fatalf("stopped %v, canceled %v", got.Stopped, c.canceled)
	}
	is, _ = st.GetIssue(ctx, is.ID)
	r, _ := st.GetRun(ctx, run.ID)
	if is.StoppedBy != testActorName || r.StopRequestedBy != testActorName {
		t.Errorf("issue stopped by %q, run stop requested by %q; want %q", is.StoppedBy, r.StopRequestedBy, testActorName)
	}

	// Once its run ended it is ready, and a second stop is refused.
	if _, err := st.TransitionRun(ctx, run.ID, domain.ExecRunning, domain.ExecCanceled); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionIssue(ctx, is.ID, domain.IssueRunning, domain.IssueReady); err != nil {
		t.Fatal(err)
	}
	if code := postDecode(t, srv.URL+"/api/issues/stop", `{"keys":["`+is.Key+`"]}`, nil); code != http.StatusConflict {
		t.Errorf("stop of a ready issue = %d, want 409", code)
	}
	if code := postDecode(t, srv.URL+"/api/issues/stop", `{"keys":[]}`, nil); code != http.StatusBadRequest {
		t.Errorf("stop of nothing = %d, want 400", code)
	}
}

// D226: without Temporal nothing is stopped.
func TestStopIssuesWithoutWorkflows(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is, _ := st.GetIssue(t.Context(), run.IssueID)
	if code := postDecode(t, srv.URL+"/api/issues/stop", `{"keys":["`+is.Key+`"]}`, nil); code != http.StatusServiceUnavailable {
		t.Errorf("stop = %d, want 503", code)
	}
	if is, _ = st.GetIssue(t.Context(), is.ID); is.StoppedAt != nil {
		t.Error("stopped without workflows")
	}
}
