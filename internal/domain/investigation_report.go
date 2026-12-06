package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// InvestigationReport is what an `investigate` run returns (the
// `investigation-report` output contract, roles/schemas/investigation-report.json;
// D271): an answer to a question about the code, written for the person who
// asked it, which the run posts on the issue's tracker.
type InvestigationReport struct {
	// Summary is the answer in a few sentences.
	Summary string `json:"summary"`
	// Findings is the evidence behind it, in Markdown.
	Findings string `json:"findings"`
	// Recommendation is what the person should do next, or that nothing is
	// needed.
	Recommendation string `json:"recommendation"`
}

// Limits keep a report small enough to store and to post as one comment.
const (
	maxReportSummary        = 1500
	maxReportFindings       = 20000
	maxReportRecommendation = 4000
)

// ParseInvestigationReport decodes and validates a report strictly.
func ParseInvestigationReport(raw []byte) (InvestigationReport, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r InvestigationReport
	if err := dec.Decode(&r); err != nil {
		return InvestigationReport{}, fmt.Errorf("investigation report: %w", err)
	}
	if dec.More() {
		return InvestigationReport{}, errors.New("investigation report: trailing data after the JSON object")
	}
	return r, r.Validate()
}

// Validate checks the report against the contract.
func (r InvestigationReport) Validate() error {
	var errs []error
	text := func(name, s string, limit int) {
		switch {
		case strings.TrimSpace(s) == "":
			errs = append(errs, fmt.Errorf("%s is required", name))
		case len(s) > limit:
			errs = append(errs, fmt.Errorf("%s is longer than %d bytes", name, limit))
		}
	}
	text("summary", r.Summary, maxReportSummary)
	text("findings", r.Findings, maxReportFindings)
	text("recommendation", r.Recommendation, maxReportRecommendation)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("investigation report: %w", err)
	}
	return nil
}

// Markdown renders the report as the comment on the tracker issue.
func (r InvestigationReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Summary**\n\n%s\n\n", strings.TrimSpace(r.Summary))
	fmt.Fprintf(&b, "**Findings**\n\n%s\n\n", strings.TrimSpace(r.Findings))
	fmt.Fprintf(&b, "**Recommendation**\n\n%s\n", strings.TrimSpace(r.Recommendation))
	return b.String()
}
