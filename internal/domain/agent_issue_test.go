package domain

import (
	"strings"
	"testing"
)

func TestAgentIssueRequest(t *testing.T) {
	tests := []struct {
		name    string
		in      AgentIssueRequest
		wantErr string
		want    IssueType
	}{
		{"a task by default", AgentIssueRequest{Title: " Add retry ", Body: "b"}, "", IssueTask},
		{"a bug", AgentIssueRequest{Type: IssueBug, Title: "x"}, "", IssueBug},
		{"a story", AgentIssueRequest{Type: IssueStory, Title: "x"}, "", IssueStory},
		{"a generic issue", AgentIssueRequest{Type: IssueGeneric, Title: "x"}, "", IssueGeneric},
		{"an epic is for people", AgentIssueRequest{Type: IssueEpic, Title: "x"}, "an issue, a task, a bug or a story", ""},
		{"an unknown type", AgentIssueRequest{Type: "chore", Title: "x"}, "an issue, a task, a bug or a story", ""},
		{"an empty title", AgentIssueRequest{Title: "  "}, "title is empty", ""},
		{"a long title", AgentIssueRequest{Title: strings.Repeat("é", MaxAgentIssueTitle+1)}, "title is longer", ""},
		{"a title at the limit", AgentIssueRequest{Title: strings.Repeat("é", MaxAgentIssueTitle)}, "", IssueTask},
		{"a long body", AgentIssueRequest{Title: "x", Body: strings.Repeat("x", MaxAgentIssueBody+1)}, "body is longer", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.in
			in.Normalize()
			err := in.Validate()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || in.Type != tt.want || in.Title != strings.TrimSpace(tt.in.Title) {
				t.Errorf("got %+v, %v", in, err)
			}
		})
	}
}

// D268: titles that differ in case, spacing or trailing punctuation fold alike.
func TestFoldTitle(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"Show the review count", "  show the  REVIEW\tcount. "},
		{"Show the review count", "Show the review count!?"},
	} {
		if FoldTitle(tc.a) != FoldTitle(tc.b) {
			t.Errorf("%q and %q fold apart: %q, %q", tc.a, tc.b, FoldTitle(tc.a), FoldTitle(tc.b))
		}
	}
	if FoldTitle("Show the review count") == FoldTitle("Show the rating count") {
		t.Error("different titles fold alike")
	}
}
