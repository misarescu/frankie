package domain

import "testing"

// D158: the statuses a preview check goes through, and which of them end it.
func TestPreviewCheckStatus(t *testing.T) {
	for _, tt := range []struct {
		status PreviewCheckStatus
		valid  bool
		active bool
	}{
		{PreviewCheckRunning, true, true},
		{PreviewCheckWaiting, true, true},
		{PreviewCheckPassed, true, false},
		{PreviewCheckFailed, true, false},
		{PreviewCheckInconclusive, true, false},
		{PreviewCheckRejected, true, false},
		{PreviewCheckCanceled, true, false},
		{"", false, false},
		{"succeeded", false, false},
	} {
		if tt.status.Valid() != tt.valid || tt.status.Active() != tt.active {
			t.Errorf("%q: valid %v, active %v; want %v, %v", tt.status, tt.status.Valid(), tt.status.Active(), tt.valid, tt.active)
		}
	}
}

// D158: GitHub and GitLab list open change requests and take commit
// statuses; Bitbucket does neither.
func TestPreviewChecksCapability(t *testing.T) {
	for p, want := range map[GitProviderKind]bool{GitProviderGitHub: true, GitProviderGitLab: true, GitProviderBitbucket: false, "": false} {
		if got := CapabilitiesFor(p).PreviewChecks; got != want {
			t.Errorf("%q: PreviewChecks = %v, want %v", p, got, want)
		}
	}
}
