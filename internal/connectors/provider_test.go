package connectors

import "testing"

func TestParseIssueRef(t *testing.T) {
	tests := []struct {
		ref    string
		repo   string
		number int
		ok     bool
	}{
		{"https://github.com/misarescu/frankie/issues/42", "misarescu/frankie", 42, true},
		{"https://bitbucket.org/acme/widgets/issues/7", "acme/widgets", 7, true},
		{"https://gitlab.com/group/project/-/issues/19", "group/project", 19, true},
		{"https://gitlab.example.com/org/team/sub/repo/-/issues/103", "org/team/sub/repo", 103, true},
		{"https://gitlab.com/mischu-group/mischu-project/-/work_items/1", "mischu-group/mischu-project", 1, true},
		{"https://gitlab.com/group/project/-/merge_requests/1", "", 0, false},
		{"https://github.com/misarescu/frankie/pull/42", "", 0, false},
		{"not-a-url", "", 0, false},
	}
	for _, tc := range tests {
		repo, n, ok := ParseIssueRef(tc.ref)
		if ok != tc.ok || repo != tc.repo || n != tc.number {
			t.Errorf("ParseIssueRef(%q) = (%q, %d, %v), want (%q, %d, %v)", tc.ref, repo, n, ok, tc.repo, tc.number, tc.ok)
		}
	}
}
