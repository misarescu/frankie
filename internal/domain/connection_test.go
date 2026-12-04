package domain

import (
	"strings"
	"testing"
)

func TestGitProviderAndAuthType(t *testing.T) {
	tests := []struct {
		provider GitProviderKind
		auth     ConnectionAuthType
		wantP    bool
		wantA    bool
	}{
		{GitProviderGitHub, AuthTypeToken, true, true},
		{GitProviderGitHub, AuthTypeGitHubApp, true, true},
		{GitProviderGitLab, AuthTypeToken, true, true},
		{GitProviderGitLab, AuthTypeGitHubApp, true, false},
		{GitProviderBitbucket, AuthTypeToken, true, true},
		{GitProviderBitbucket, AuthTypeGitHubApp, true, false},
		{"gitea", AuthTypeToken, false, false},
	}
	for _, tt := range tests {
		if got := tt.provider.Valid(); got != tt.wantP {
			t.Errorf("%q.Valid() = %v, want %v", tt.provider, got, tt.wantP)
		}
		if got := tt.auth.ValidFor(tt.provider); got != tt.wantA {
			t.Errorf("%q.ValidFor(%q) = %v, want %v", tt.auth, tt.provider, got, tt.wantA)
		}
	}
}

func TestCheckProviderProjectUsage(t *testing.T) {
	// GitHub supports everything with no warnings or errors.
	warnings, err := CheckProviderProjectUsage(GitProviderGitHub, MergeRebase, []string{"epic", "bug"}, true)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("github: warnings=%v err=%v", warnings, err)
	}

	// GitLab warns on group epics and rejects workflows.epic.
	warnings, err = CheckProviderProjectUsage(GitProviderGitLab, MergeSquash, []string{"bug"}, true)
	if err != nil || len(warnings) == 0 {
		t.Fatalf("gitlab bug: warnings=%v err=%v", warnings, err)
	}
	if _, err := CheckProviderProjectUsage(GitProviderGitLab, MergeSquash, []string{"epic"}, false); err == nil || !strings.Contains(err.Error(), "groups") {
		t.Errorf("gitlab epic err = %v, want group epics error", err)
	}

	// Bitbucket rejects rebase and epic/story workflows, warns on release agent.
	warnings, err = CheckProviderProjectUsage(GitProviderBitbucket, MergeSquash, []string{"bug"}, true)
	if err != nil || len(warnings) < 2 {
		t.Fatalf("bitbucket squash+release: warnings=%v err=%v", warnings, err)
	}
	if _, err := CheckProviderProjectUsage(GitProviderBitbucket, MergeRebase, nil, false); err == nil || !strings.Contains(err.Error(), "rebase") {
		t.Errorf("bitbucket rebase err = %v, want unsupported merge method", err)
	}
	if _, err := CheckProviderProjectUsage(GitProviderBitbucket, MergeSquash, []string{"story"}, false); err == nil || !strings.Contains(err.Error(), "sub-issues") {
		t.Errorf("bitbucket story err = %v, want sub-issues error", err)
	}
}

// D213 (1), D234 (7): a project that takes its issues from a tracker connection
// is checked against what that tracker keeps of issue relations, not against
// its repository's git host; the merge method and releases stay the host's.
func TestCheckProjectUsageWithATracker(t *testing.T) {
	linear := &TrackerRelations{Name: "linear", SubIssues: true}
	// A Bitbucket repository with Linear issues may use epics and stories.
	warnings, err := CheckProjectUsage(GitProviderBitbucket, linear, MergeSquash, []string{"epic", "story", "bug"}, false)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("bitbucket + linear: warnings=%v err=%v; want the tracker's sub-issues to count, and none of the host's issue notes", warnings, err)
	}
	// A tracker without sub-issues refuses them whatever the host keeps.
	flat := &TrackerRelations{Name: "jira"}
	if _, err := CheckProjectUsage(GitProviderGitHub, flat, MergeSquash, []string{"epic"}, false); err == nil || !strings.Contains(err.Error(), "jira does not support sub-issues") {
		t.Errorf("github + flat tracker err = %v, want the tracker named", err)
	}
	// The merge method is still the host's, and so is the release warning.
	if _, err := CheckProjectUsage(GitProviderBitbucket, linear, MergeRebase, nil, false); err == nil || !strings.Contains(err.Error(), "rebase") {
		t.Errorf("bitbucket rebase err = %v, want unsupported merge method", err)
	}
	if warnings, _ := CheckProjectUsage(GitProviderBitbucket, linear, MergeSquash, nil, true); len(warnings) != 1 {
		t.Errorf("release agent warnings = %v, want the host's one", warnings)
	}
}

func TestNormalizeConnectionURL(t *testing.T) {
	got, err := NormalizeConnectionURL("https://gitlab.example.com/ ")
	if err != nil || got != "https://gitlab.example.com" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "git@github.com:a/b", "https://user:pass@github.com", "https://github.com?x=1", "ftp://github.com"} {
		if _, err := NormalizeConnectionURL(bad); err == nil {
			t.Errorf("NormalizeConnectionURL(%q) accepted", bad)
		}
	}
}

func TestValidateRepoAndBranch(t *testing.T) {
	for _, ok := range []string{"misarescu/frankie", "group/sub/project", "acme/my.repo_1"} {
		if err := ValidateRepoFullName(ok); err != nil {
			t.Errorf("ValidateRepoFullName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "solo", "a/../b", "owner/repo.git", "/a/b"} {
		if err := ValidateRepoFullName(bad); err == nil {
			t.Errorf("ValidateRepoFullName(%q) accepted", bad)
		}
	}
	for _, ok := range []string{"main", "release/v1.0", "e2e/pr-7"} {
		if err := ValidateBaseBranch(ok); err != nil {
			t.Errorf("ValidateBaseBranch(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a..b", "main/", "ref.lock", "bad branch"} {
		if err := ValidateBaseBranch(bad); err == nil {
			t.Errorf("ValidateBaseBranch(%q) accepted", bad)
		}
	}
}
