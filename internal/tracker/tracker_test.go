package tracker

import "testing"

// D233: only git hosts close an issue through a change request's "Closes #n".
func TestIsGitHost(t *testing.T) {
	for k, want := range map[Kind]bool{KindGitHub: true, KindGitLab: true, KindBitbucket: true, KindJira: false, KindLinear: false, "": false} {
		if got := IsGitHost(k); got != want {
			t.Errorf("IsGitHost(%q) = %v, want %v", k, got, want)
		}
	}
}
