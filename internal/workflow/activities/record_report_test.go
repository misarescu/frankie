package activities

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

const testReport = `{"summary":"Search ranks by average rating.","findings":"- ` + "`internal/search/rank.go:40`" + ` sorts by rating","recommendation":"Nothing to change."}`

// M21 (D271): an investigating step's message is parsed as an investigation
// report and recorded on its stream as the Markdown the issue will get; one
// that holds none says why.
func TestRecordReport(t *testing.T) {
	st, in := readyIssue(t)
	a := &Activities{Store: st, Log: quietLog()}
	run := startedRun(t, a, in)
	step := runningAgentStep(t, a, run)
	tests := []struct {
		name, result string
		ok           bool
	}{
		{"fenced JSON", "Here is the report:\n```json\n" + testReport + "\n```", true},
		{"no JSON", "I could not tell.", false},
		{"incomplete report", `{"summary":"x"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := activityEnv(a).ExecuteActivity(a.RecordReport, ReportRequest{RunID: run.RunID, StepRunID: step, Result: tt.result})
			if err != nil {
				t.Fatal(err)
			}
			var got ReportResult
			_ = v.Get(&got)
			if (got.Error == "") != tt.ok || (tt.ok && !strings.Contains(got.Markdown, "Search ranks by average rating.")) {
				t.Errorf("result = %+v", got)
			}
		})
	}
	events, _ := st.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 100)
	var recorded []map[string]string
	for _, e := range events {
		if e.Type == domain.EventReport {
			var p map[string]string
			_ = json.Unmarshal(e.Payload, &p)
			recorded = append(recorded, p)
		}
	}
	if len(recorded) != 3 || recorded[0]["markdown"] == "" || recorded[1]["error"] == "" {
		t.Errorf("events = %v", recorded)
	}
}
