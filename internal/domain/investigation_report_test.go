package domain

import (
	"strings"
	"testing"
)

// M21 D271: a report is the answer, its evidence and what to do next; all three
// are required and the comment keeps them in that order.
func TestParseInvestigationReport(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantErr string
	}{
		{"valid", `{"summary":"s","findings":"- a","recommendation":"r"}`, ""},
		{"missing recommendation", `{"summary":"s","findings":"- a"}`, "recommendation is required"},
		{"blank summary", `{"summary":" ","findings":"f","recommendation":"r"}`, "summary is required"},
		{"unknown field", `{"summary":"s","findings":"f","recommendation":"r","x":1}`, "unknown field"},
		{"trailing data", `{"summary":"s","findings":"f","recommendation":"r"} {}`, "trailing data"},
		{"findings too long", `{"summary":"s","findings":"` + strings.Repeat("a", maxReportFindings+1) + `","recommendation":"r"}`, "findings is longer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := ParseInvestigationReport([]byte(tt.in))
			if tt.wantErr == "" {
				if err != nil || r.Summary != "s" {
					t.Fatalf("got %+v, %v", r, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestInvestigationReportMarkdown(t *testing.T) {
	md := InvestigationReport{Summary: "Yes.", Findings: "- `a.go:3` does it", Recommendation: "Nothing."}.Markdown()
	i, j, k := strings.Index(md, "Yes."), strings.Index(md, "a.go:3"), strings.Index(md, "Nothing.")
	if i < 0 || j < i || k < j {
		t.Fatalf("markdown = %q", md)
	}
}
