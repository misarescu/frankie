package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

type fakeReverter struct {
	started []activities.RevertIssueInput
	err     error
}

func (f *fakeReverter) StartRevert(_ context.Context, in activities.RevertIssueInput) error {
	f.started = append(f.started, in)
	return f.err
}

// mergeTestIssue merges the test run's issue through change request #201.
func mergeTestIssue(t *testing.T, st *store.Store, run domain.Run, mergeSHA string) (domain.Issue, domain.ChangeRequest) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.TransitionRun(ctx, run.ID, domain.ExecRunning, domain.ExecSucceeded); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionIssue(ctx, run.IssueID, domain.IssueRunning, domain.IssueQueued); err != nil {
		t.Fatal(err)
	}
	cr, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: run.IssueID, RunID: run.ID, Repo: "misarescu/Goodreads-Clone", Number: 201,
		ProviderRef: "https://github.com/misarescu/Goodreads-Clone/pull/201", Branch: "agent/gc-1/search", HeadSHA: "h"})
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.RecordChangeRequestMerged(ctx, cr.ID, mergeSHA)
	if err != nil {
		t.Fatal(err)
	}
	return is, cr
}

// D228: a member reverts a merged issue: the revert of its change request
// starts with who asked and why; one that cannot be made is refused.
func TestRevertIssue(t *testing.T) {
	rv := &fakeReverter{}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Reverter = rv })
	is, _ := st.GetIssue(t.Context(), run.IssueID)
	url := srv.URL + "/api/issues/" + is.Key + "/revert"

	if code := postDecode(t, url, `{"reason":"breaks search"}`, nil); code != http.StatusConflict {
		t.Errorf("revert of a running issue = %d, want 409", code)
	}
	is, cr := mergeTestIssue(t, st, run, "m3rge")
	if code := postDecode(t, url, `{"reason":"  "}`, nil); code != http.StatusConflict {
		t.Errorf("revert without a reason = %d, want 409", code)
	}
	if code := postDecode(t, url, `{"reason":"`+strings.Repeat("x", maxRevertReason+1)+`"}`, nil); code != http.StatusBadRequest {
		t.Errorf("revert with a long reason = %d, want 400", code)
	}
	if code := postDecode(t, srv.URL+"/api/issues/gc-99/revert", `{"reason":"x"}`, nil); code != http.StatusNotFound {
		t.Errorf("revert of an unknown issue = %d, want 404", code)
	}
	if len(rv.started) != 0 {
		t.Fatalf("started %+v before a valid request", rv.started)
	}

	var got revertResponse
	if code := postDecode(t, url, `{"reason":" breaks search "}`, &got); code != http.StatusAccepted {
		t.Fatalf("revert = %d", code)
	}
	if got.Key != is.Key || got.Number != 201 || got.ProviderRef != cr.ProviderRef {
		t.Errorf("response = %+v", got)
	}
	want := activities.RevertIssueInput{IssueID: is.ID.String(), IssueKey: is.Key, ChangeRequestID: cr.ID.String(), Reason: "breaks search", By: testActorName}
	if len(rv.started) != 1 || rv.started[0] != want {
		t.Fatalf("started %+v, want %+v", rv.started, want)
	}

	rv.err = errors.New("temporal down")
	if code := postDecode(t, url, `{"reason":"x"}`, nil); code != http.StatusBadGateway {
		t.Errorf("revert that did not start = %d, want 502", code)
	}
}

// D228: without Temporal nothing is reverted.
func TestRevertIssueWithoutWorkflows(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is, _ := mergeTestIssue(t, st, run, "m3rge")
	if code := postDecode(t, srv.URL+"/api/issues/"+is.Key+"/revert", `{"reason":"x"}`, nil); code != http.StatusServiceUnavailable {
		t.Errorf("revert = %d, want 503", code)
	}
}
