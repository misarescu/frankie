package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// triaged makes the issue ready and gives it a triage of a run that picked
// refactor, awaiting a person when confirm is set (M21, D270).
func triaged(t *testing.T, st *store.Store, is domain.Issue, confirm bool) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.TransitionIssue(ctx, is.ID, domain.IssueDraft, domain.IssueReady); err != nil {
		t.Fatal(err)
	}
	r, err := st.CreateRun(ctx, store.NewRun{IssueID: is.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "triage@1", TemporalWorkflowID: "triage-" + is.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(ctx, r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	cands := []domain.TriageCandidate{{Name: "feature", Description: "Build a change."}, {Name: "refactor", Description: "Restructure."}, {Name: "investigate", Description: "Report."}}
	if _, err := st.BeginTriage(ctx, is.ID, r.ID, cands); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordTriagePick(ctx, is.ID, r.ID, domain.TriagePick{Workflow: "refactor", Reason: "it restructures"}, confirm); err != nil {
		t.Fatal(err)
	}
}

// M21 (D270): a triage that awaits a person is in the inbox with its pick,
// reason and candidates; confirming the pick or choosing another candidate
// decides it, and the issue page carries the decision.
func TestTriageInboxAndDecision(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is := boardFixture(t, st, run)
	triaged(t, st, is["api"], true)
	triaged(t, st, is["ui"], false) // picked: no one waits on it

	var inbox []triageInboxJSON
	if code := getJSON(t, srv.URL+"/api/triage", &inbox); code != http.StatusOK {
		t.Fatalf("GET /api/triage = %d", code)
	}
	if len(inbox) != 1 || inbox[0].Key != is["api"].Key || inbox[0].Triage.Picked != "refactor" || inbox[0].Triage.Reason != "it restructures" ||
		inbox[0].Triage.State != domain.TriageAwaiting || len(inbox[0].Triage.Candidates) != 3 {
		t.Fatalf("inbox = %+v", inbox)
	}

	url := srv.URL + "/api/issues/" + is["api"].Key + "/triage"
	for body, want := range map[string]int{`{}`: http.StatusBadRequest, `{"workflow":"perf"}`: http.StatusBadRequest} {
		if code := postJSON(t, url, body); code != want {
			t.Errorf("POST %s = %d, want %d", body, code, want)
		}
	}
	// A pick that is not awaited and not yet started can still be changed;
	// another issue's decision is its own.
	if code := postJSON(t, srv.URL+"/api/issues/"+is["docs"].Key+"/triage", `{"workflow":"feature"}`); code != http.StatusConflict {
		t.Errorf("an issue that was never triaged = %d, want 409", code)
	}
	if code := postJSON(t, url, `{"workflow":"investigate"}`); code != http.StatusOK {
		t.Fatalf("override = %d", code)
	}
	var detail issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is["api"].Key, &detail); code != http.StatusOK {
		t.Fatalf("GET issue = %d", code)
	}
	if d := detail.Triage; d == nil || d.State != domain.TriageOverridden || d.Workflow != "investigate" || d.Picked != "refactor" || d.DecidedBy == "" || d.DecidedAt == nil {
		t.Fatalf("triage on the issue page = %+v", d)
	}
	if code := getJSON(t, srv.URL+"/api/triage", &inbox); code != http.StatusOK || len(inbox) != 0 {
		t.Errorf("after the decision the inbox = %v (%d)", inbox, code)
	}

	// Confirming the pick of the other one: a picked triage before its run
	// starts.
	if code := postJSON(t, srv.URL+"/api/issues/"+is["ui"].Key+"/triage", `{"workflow":"refactor"}`); code != http.StatusOK {
		t.Fatalf("confirm = %d", code)
	}
	if code := getJSON(t, srv.URL+"/api/issues/"+is["ui"].Key, &detail); code != http.StatusOK || detail.Triage == nil || detail.Triage.State != domain.TriageConfirmed {
		t.Errorf("confirmed triage = %+v (%d)", detail.Triage, code)
	}
	// An issue that was never triaged shows none.
	var plain issueDetailJSON
	if code := getJSON(t, srv.URL+"/api/issues/"+is["docs"].Key, &plain); code != http.StatusOK || plain.Triage != nil {
		t.Errorf("untriaged issue triage = %+v (%d)", plain.Triage, code)
	}
	raw, _ := json.Marshal(plain)
	if strings.Contains(string(raw), `"triage"`) {
		t.Errorf("an untriaged issue's JSON has a triage field: %s", raw)
	}
}

// M21 (D270): a person without issues.write cannot decide a triage.
func TestTriageDecisionNeedsPermission(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "tv", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, "viewer")
	code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/"+f.gcKey+"/triage", tok, `{"workflow":"feature"}`)
	if code != http.StatusForbidden {
		t.Errorf("a viewer deciding a triage = %d, want 403", code)
	}
}
