package activities

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// ReportRequest is an investigating step's final message to check.
type ReportRequest struct {
	RunID     string
	StepRunID string
	Result    string // the agent's final message
}

// ReportResult is the step's report as the Markdown a comment carries, or why
// its message holds none.
type ReportResult struct {
	Markdown string `json:",omitempty"`
	Error    string `json:",omitempty"`
}

// RecordReport parses an investigating step's final message against the
// investigation-report contract (M21, D271) and records the report, or the
// reason it is not valid, on the step's stream. Like findings, the JSON object
// may come in a code fence or after a sentence.
func (a *Activities) RecordReport(ctx context.Context, req ReportRequest) (ReportResult, error) {
	runID, err1 := uuid.Parse(req.RunID)
	stepID, err2 := uuid.Parse(req.StepRunID)
	if err := errors.Join(err1, err2); err != nil {
		return ReportResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	var out ReportResult
	s := strings.TrimSpace(req.Result)
	start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if start < 0 || end < start {
		out.Error = "the final message holds no JSON report"
	} else if r, err := domain.ParseInvestigationReport([]byte(s[start : end+1])); err != nil {
		out.Error = err.Error()
	} else {
		out.Markdown = r.Markdown()
	}
	payload, err := json.Marshal(map[string]string{"markdown": out.Markdown, "error": out.Error})
	if err != nil {
		return ReportResult{}, err
	}
	if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, StepRunID: &stepID, Ts: time.Now(),
		Type: domain.EventReport, Payload: payload}); err != nil {
		return ReportResult{}, err
	}
	return out, nil
}
