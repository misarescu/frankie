package domain

import (
	"testing"
)

// Cases follow the issue lifecycle in docs/spec/02-domain-model.md.
func TestCanTransitionIssue(t *testing.T) {
	tests := []struct {
		from, to IssueStatus
		want     bool
	}{
		// Happy path through the lifecycle.
		{IssueDraft, IssueRefining, true},
		{IssueRefining, IssueReady, true},
		{IssueReady, IssueRunning, true},
		{IssueRunning, IssueAwaitingHuman, true},
		{IssueAwaitingHuman, IssueRunning, true},
		{IssueRunning, IssueQueued, true},
		{IssueQueued, IssueMerged, true},
		{IssueMerged, IssueReleased, true},
		// Refinement is optional; approval can move a draft straight to ready.
		{IssueDraft, IssueReady, true},
		// The merge queue sends a conflicting change back to the coder.
		{IssueQueued, IssueRunning, true},
		// failed/canceled from any state before merge.
		{IssueDraft, IssueCanceled, true},
		{IssueAwaitingHuman, IssueFailed, true},
		{IssueQueued, IssueCanceled, true},
		// A failed issue can be re-armed for a new Run.
		{IssueFailed, IssueReady, true},
		// D66: a rejected or failed refinement returns the issue to draft.
		{IssueRefining, IssueDraft, true},
		// D61: a person merged the change request on the provider (until M6).
		{IssueAwaitingHuman, IssueMerged, true},
		// D70: a person gives up on a failed issue.
		{IssueFailed, IssueCanceled, true},
		// D226: a person stops a run; the issue waits to be started again.
		{IssueRunning, IssueReady, true},
		{IssueAwaitingHuman, IssueReady, true},
		{IssueQueued, IssueReady, false},
		// D271 (M21): a run that ended with its report on the tracker and no
		// change request leaves the issue done, which nothing leaves.
		{IssueRunning, IssueDone, true},
		{IssueDone, IssueReleased, false},
		{IssueDone, IssueReady, false},
		{IssueDone, IssueCanceled, false},
		{IssueReady, IssueDone, false},
		{IssueAwaitingHuman, IssueDone, false},
		// D70: completing a parent goes through CheckComplete, not this table.
		{IssueDraft, IssueMerged, false},
		{IssueReady, IssueMerged, false},

		// Spec approval cannot be skipped: no workflow before ready.
		{IssueDraft, IssueRunning, false},
		{IssueRefining, IssueRunning, false},
		// Nothing reaches main while a run still works on it.
		{IssueRunning, IssueMerged, false},
		{IssueReady, IssueQueued, false},
		// Code on main cannot be failed or canceled.
		{IssueMerged, IssueFailed, false},
		{IssueMerged, IssueCanceled, false},
		// Terminal states.
		{IssueReleased, IssueReady, false},
		{IssueCanceled, IssueReady, false},
		{IssueFailed, IssueRunning, false},
		// Unknown and self transitions.
		{IssueReady, IssueReady, false},
		{IssueStatus("bogus"), IssueReady, false},
		{IssueReady, IssueStatus("bogus"), false},
	}
	for _, tt := range tests {
		t.Run(string(tt.from)+"->"+string(tt.to), func(t *testing.T) {
			if got := CanTransitionIssue(tt.from, tt.to); got != tt.want {
				t.Errorf("CanTransitionIssue(%q, %q) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}

func TestIssueTransitionTableIsClosed(t *testing.T) {
	for from, targets := range issueTransitions {
		for _, to := range targets {
			if !to.Valid() {
				t.Errorf("%q -> %q: target is not a known status", from, to)
			}
		}
	}
}
