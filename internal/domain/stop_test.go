package domain

import (
	"errors"
	"testing"
)

// D226: only an issue whose run goes on, or waits for a person, is stopped.
func TestCheckStop(t *testing.T) {
	tests := []struct {
		status IssueStatus
		ok     bool
	}{
		{IssueRunning, true},
		{IssueAwaitingHuman, true},
		{IssueQueued, false},
		{IssueReady, false},
		{IssueDraft, false},
		{IssueRefining, false},
		{IssueFailed, false},
		{IssueMerged, false},
		{IssueCanceled, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			err := CheckStop(Issue{Key: "gc-1", Status: tt.status})
			if (err == nil) != tt.ok {
				t.Fatalf("CheckStop(%s) = %v, want ok=%v", tt.status, err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrCannotStop) {
				t.Errorf("error %v is not ErrCannotStop", err)
			}
		})
	}
}
