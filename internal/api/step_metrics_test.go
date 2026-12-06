package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// M21 (D277): the step metrics list a project's agent steps with node and
// times, need since, and need a signed-in caller.
func TestStepMetrics_M21(t *testing.T) {
	st, srv, run, _ := testServer(t)
	is, err := st.GetIssue(t.Context(), run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.GetProject(t.Context(), is.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: "metrics-step", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	ready := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if _, err := st.SetStepRunStartup(t.Context(), sr.ID, store.StepStartupRecord{Role: "coder", Node: "agent-7", PodReadyAt: &ready}); err != nil {
		t.Fatal(err)
	}

	since := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	base := srv.URL + "/api/metrics/steps?project=" + url.QueryEscape(p.Name)
	code, body := get(t, base+"&since="+since)
	if code != http.StatusOK {
		t.Fatalf("metrics = %d %s", code, body)
	}
	var got []store.AgentStepMetric
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range got {
		if m.StepRunID == sr.ID {
			found = m.Role == "coder" && m.Node == "agent-7" && m.PodReadyAt != nil && m.PodReadyAt.Equal(ready)
		}
	}
	if !found {
		t.Errorf("step %s missing or wrong in %s", sr.ID, body)
	}
	if code, _ := get(t, base+"&since=yesterday"); code != http.StatusBadRequest {
		t.Errorf("a bad since = %d, want 400", code)
	}
	if code, _ := get(t, base+"&since="+since+"&until=soon"); code != http.StatusBadRequest {
		t.Errorf("a bad until = %d, want 400", code)
	}
	resp, err := http.Get(base + "&since=" + since) //nolint:noctx // no token on purpose
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token = %d, want 401", resp.StatusCode)
	}
}
