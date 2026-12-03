package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
)

type signal struct {
	workflowID, runID, name string
	arg                     any
}

type fakeSignaler struct {
	sent []signal
	err  error
}

func (f *fakeSignaler) SignalWorkflow(_ context.Context, workflowID, runID, name string, arg any) error {
	f.sent = append(f.sent, signal{workflowID, runID, name, arg})
	return f.err
}

// pendingGate opens a human gate on the test run.
func pendingGate(t *testing.T, st *store.Store, run domain.Run) domain.StepRun {
	t.Helper()
	step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: "approve", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenApproval(t.Context(), store.NewApproval{StepRunID: step.ID, Reason: "protected paths changed",
		ChangeRequestURL: "https://github.com/o/r/pull/5", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return step
}

func postDecision(t *testing.T, url, contentType, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestApprovalsInbox(t *testing.T) {
	st, srv, run, _ := testServer(t)
	step := pendingGate(t, st, run)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/approvals", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got []approvalJSON
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].StepRunID != step.ID || got[0].IssueKey != "gc-1" || got[0].Step != "approve" ||
		got[0].ChangeRequestURL != "https://github.com/o/r/pull/5" || got[0].RunID != run.ID {
		t.Errorf("inbox = %+v", got)
	}
}

// M17, D211: the inbox carries what the release agent proposed for a gate, and
// nothing for a gate it proposed nothing for.
func TestApprovalsInboxReturnsAdvice(t *testing.T) {
	st, srv, run, _ := testServer(t)
	step := pendingGate(t, st, run)
	inbox := func() approvalJSON {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/approvals", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var got []approvalJSON
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || len(got) != 1 {
			t.Fatalf("inbox = %+v, %v", got, err)
		}
		return got[0]
	}
	if got := inbox(); got.Advice != nil {
		t.Errorf("advice on a gate with none: %+v", got.Advice)
	}
	at := time.Now().UTC().Truncate(time.Second)
	if _, err := st.SetApprovalAdvice(t.Context(), step.ID, domain.Advice{By: "agent:release-agent", Decision: domain.AdviceAdvance, Reason: "Staging passed.", At: at}); err != nil {
		t.Fatal(err)
	}
	got := inbox()
	if got.Advice == nil || got.Advice.Decision != "advance" || got.Advice.Reason != "Staging passed." || got.Advice.By != "agent:release-agent" || !got.Advice.At.Equal(at) {
		t.Errorf("advice = %+v", got.Advice)
	}
	if got.Reason != "protected paths changed" {
		t.Errorf("the advice replaced the gate's reason: %q", got.Reason)
	}
}

// FR-WF-3: a decision reaches the run's workflow as a signal.
func TestDecideGateSignalsTheWorkflow(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	step := pendingGate(t, st, run)
	url := srv.URL + "/api/gates/" + step.ID.String() + "/decision"

	if code := postDecision(t, url, "application/json", `{"decision":"approve","comment":" ok ","by":"alice"}`); code != http.StatusAccepted {
		t.Fatalf("status = %d", code)
	}
	if len(sig.sent) != 1 {
		t.Fatalf("signals = %+v", sig.sent)
	}
	got := sig.sent[0]
	want := workflow.HumanDecision{StepRunID: step.ID.String(), Approved: true, By: testActorName, Comment: "ok"}
	if got.workflowID != run.TemporalWorkflowID || got.name != workflow.HumanDecisionSignal || got.arg != want {
		t.Errorf("signal = %+v", got)
	}
}

func TestDecideGateRejects(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	step := pendingGate(t, st, run)
	url := srv.URL + "/api/gates/" + step.ID.String() + "/decision"
	tests := []struct {
		name, url, contentType, body string
		want                         int
	}{
		{"form post from another site", url, "application/x-www-form-urlencoded", "decision=approve", http.StatusUnsupportedMediaType},
		{"unknown decision", url, "application/json", `{"decision":"maybe"}`, http.StatusBadRequest},
		{"unknown field", url, "application/json", `{"decision":"approve","force":true}`, http.StatusBadRequest},
		{"bad id", srv.URL + "/api/gates/nope/decision", "application/json", `{"decision":"approve"}`, http.StatusBadRequest},
		{"no such gate", srv.URL + "/api/gates/" + domain.NewID().String() + "/decision", "application/json", `{"decision":"approve"}`, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if code := postDecision(t, tt.url, tt.contentType, tt.body); code != tt.want {
				t.Errorf("status = %d, want %d", code, tt.want)
			}
		})
	}
	if len(sig.sent) != 0 {
		t.Errorf("signals sent for invalid requests: %+v", sig.sent)
	}

	t.Run("already decided", func(t *testing.T) {
		if _, err := st.DecideApproval(t.Context(), step.ID, domain.ApprovalRejected, "bob", ""); err != nil {
			t.Fatal(err)
		}
		if code := postDecision(t, url, "application/json", `{"decision":"approve"}`); code != http.StatusConflict {
			t.Errorf("status = %d, want 409", code)
		}
	})
}

func TestDecideGateWithoutWorkflows(t *testing.T) {
	t.Run("no signaler", func(t *testing.T) {
		st, srv, run, _ := testServer(t)
		step := pendingGate(t, st, run)
		if code := postDecision(t, srv.URL+"/api/gates/"+step.ID.String()+"/decision", "application/json", `{"decision":"reject"}`); code != http.StatusServiceUnavailable {
			t.Errorf("status = %d", code)
		}
	})
	t.Run("signal fails", func(t *testing.T) {
		st, srv, run, _ := testServerWith(t, &fakeSignaler{err: errors.New("workflow not found")})
		step := pendingGate(t, st, run)
		if code := postDecision(t, srv.URL+"/api/gates/"+step.ID.String()+"/decision", "application/json", `{"decision":"reject"}`); code != http.StatusBadGateway {
			t.Errorf("status = %d", code)
		}
	})
}

// M6 (D92): a gate before a merge also takes "request-changes", with a
// comment; other gates only approve or reject.
func TestDecideGateRequestChanges(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	plain := pendingGate(t, st, run)
	step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: "merge-approval", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenApproval(t.Context(), store.NewApproval{StepRunID: step.ID, Reason: "merge?", ExpiresAt: time.Now().Add(time.Hour),
		CanRequestChanges: true}); err != nil {
		t.Fatal(err)
	}
	url := func(id uuid.UUID) string { return srv.URL + "/api/gates/" + id.String() + "/decision" }

	if code := postDecision(t, url(step.ID), "application/json", `{"decision":"request-changes"}`); code != http.StatusBadRequest {
		t.Errorf("without a comment: %d", code)
	}
	if code := postDecision(t, url(plain.ID), "application/json", `{"decision":"request-changes","comment":"x"}`); code != http.StatusBadRequest {
		t.Errorf("on a gate that cannot take it: %d", code)
	}
	if len(sig.sent) != 0 {
		t.Fatalf("signals sent for refused requests: %+v", sig.sent)
	}
	if code := postDecision(t, url(step.ID), "application/json", `{"decision":"request-changes","comment":"keep both routes","by":"ana"}`); code != http.StatusAccepted {
		t.Fatalf("status = %d", code)
	}
	want := workflow.HumanDecision{StepRunID: step.ID.String(), By: testActorName, Comment: "keep both routes", Action: workflow.DecisionRequestChanges}
	if len(sig.sent) != 1 || sig.sent[0].arg != want {
		t.Errorf("signal = %+v", sig.sent)
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/approvals", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var inbox []approvalJSON
	_ = json.NewDecoder(resp.Body).Decode(&inbox)
	can := map[string]bool{}
	for _, a := range inbox {
		can[a.Step] = a.CanRequestChanges
	}
	if !can["merge-approval"] || can["approve"] {
		t.Errorf("inbox says %v", can)
	}
}
