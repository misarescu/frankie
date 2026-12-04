package domain

import (
	"errors"
	"fmt"
	"testing"
)

// D60: a label or the source's issue type decides the type.
func TestSourceIssueType(t *testing.T) {
	tests := []struct {
		name   string
		in     ExternalIssue
		want   IssueType
		wantOK bool
	}{
		{"label", ExternalIssue{Labels: []string{"factory", "epic"}}, IssueEpic, true},
		{"label any case", ExternalIssue{Labels: []string{"Story"}}, IssueStory, true},
		{"source type", ExternalIssue{SourceType: "Bug"}, IssueBug, true},
		{"source type wins over label", ExternalIssue{SourceType: "Task", Labels: []string{"epic"}}, IssueTask, true},
		{"unknown source type falls back to labels", ExternalIssue{SourceType: "Feature", Labels: []string{"bug"}}, IssueBug, true},
		{"none", ExternalIssue{Labels: []string{"factory", "frontend"}}, "", false},
		{"a label named issue is not a type (D214)", ExternalIssue{Labels: []string{"issue"}}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := SourceIssueType(tt.in)
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("SourceIssueType = %q, %v; want %q, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestInferIssueType(t *testing.T) {
	if got := InferIssueType(false, false); got != IssueTask {
		t.Errorf("leaf = %s, want task", got)
	}
	if got := InferIssueType(true, false); got != IssueStory {
		t.Errorf("parent of leaves = %s, want story", got)
	}
	if got := InferIssueType(true, true); got != IssueEpic {
		t.Errorf("grandparent = %s, want epic", got)
	}
}

// M7, D115.
func TestNewExternalIssueValidate(t *testing.T) {
	if err := (NewExternalIssue{Title: "staging failed"}).Validate(); err != nil {
		t.Errorf("valid issue = %v", err)
	}
	if err := (NewExternalIssue{Title: "  ", Body: "x"}).Validate(); err == nil {
		t.Error("an issue without a title passed")
	}
}

// D153: a changed issue is matched by errors.Is and carries the newer issue.
func TestIssueChangedError(t *testing.T) {
	err := fmt.Errorf("github: %w", &IssueChangedError{Newer: ExternalIssue{Body: "newer"}})
	var changed *IssueChangedError
	if !errors.Is(err, ErrIssueChanged) || !errors.As(err, &changed) || changed.Newer.Body != "newer" {
		t.Fatalf("err = %v, want ErrIssueChanged carrying the newer issue", err)
	}
	if errors.Is(err, ErrBodyUpdateUnsupported) {
		t.Error("a changed issue matched the unsupported error")
	}
}

// D174, D214: a written issue has a title, a known type and distinct blockers;
// no type is a root; its type travels as a label intake reads back.
func TestNewExternalIssue(t *testing.T) {
	tests := []struct {
		name    string
		in      NewExternalIssue
		wantErr bool
	}{
		{"plain", NewExternalIssue{Title: "t"}, false},
		{"no title", NewExternalIssue{Title: " "}, true},
		{"unknown type", NewExternalIssue{Title: "t", Type: "chore"}, true},
		{"epic with a parent (a label, D214)", NewExternalIssue{Title: "t", Type: IssueEpic, ParentRef: "u"}, false},
		{"generic issue with a parent", NewExternalIssue{Title: "t", Type: IssueGeneric, ParentRef: "u"}, false},
		{"task with a parent and blockers", NewExternalIssue{Title: "t", Type: IssueTask, ParentRef: "u", BlockedBy: []string{"a", "b"}}, false},
		{"repeated blocker", NewExternalIssue{Title: "t", BlockedBy: []string{"a", "a"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.in.Validate(); (err != nil) != tt.wantErr {
				t.Fatalf("Validate = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
	labels := NewExternalIssue{Title: "t", Type: IssueStory, Labels: []string{"factory"}}.WithTypeLabel()
	if fmt.Sprint(labels) != "[factory story]" {
		t.Errorf("labels = %v", labels)
	}
	if got := (NewExternalIssue{Title: "t", Type: IssueBug, Labels: []string{"Bug"}}).WithTypeLabel(); len(got) != 1 {
		t.Errorf("a label already naming the type was added again: %v", got)
	}
	// The generic type is no label on a git host: it names nothing a person sees.
	if got := (NewExternalIssue{Title: "t", Type: IssueGeneric}).WithTypeLabel(); len(got) != 0 {
		t.Errorf("a generic issue is written with labels %v", got)
	}
	e := ExternalIssue{Labels: NewExternalIssue{Type: IssueEpic}.WithTypeLabel()}
	if typ, ok := SourceIssueType(e); !ok || typ != IssueEpic {
		t.Errorf("the type label reads back as %q, %v", typ, ok)
	}
}
