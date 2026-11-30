package antigravity

import (
	"slices"
	"testing"

	"github.com/misarescu/frankie/internal/runner"
)

func TestToolPermissions(t *testing.T) {
	mcp := []runner.MCPServer{{Name: "frankie", URL: "http://127.0.0.1:1", Tools: []string{"ask_human"}}}
	tests := []struct {
		name    string
		allowed []string
		all     bool
		allow   []string
		deny    []string
	}{
		{name: "no list approves everything", all: true},
		{
			name:    "a coder's tools",
			allowed: []string{"read", "grep", "glob", "edit", "write", "bash"},
			allow:   []string{"read_file(*)", "write_file(/w)", "command(*)", "mcp(frankie/ask_human)"},
			deny:    []string{"read_url(*)", "execute_url(*)"},
		},
		{
			name:    "a reviewer's read-only shell",
			allowed: []string{"read", "grep", "glob", "bash:readonly"},
			allow: append(append([]string{"read_file(*)"}, commandRules(runner.ReadOnlyCommands)...),
				"mcp(frankie/ask_human)"),
			deny: []string{"write_file(*)", "read_url(*)", "execute_url(*)"},
		},
		{
			name:    "web fetch",
			allowed: []string{"read", "web-fetch"},
			allow:   []string{"read_file(*)", "read_url(*)", "execute_url(*)", "mcp(frankie/ask_human)"},
			deny:    []string{"write_file(*)"},
		},
		{
			// Antigravity has one write permission for both tools.
			name:    "edit alone grants write too",
			allowed: []string{"edit"},
			allow:   []string{"write_file(/w)", "mcp(frankie/ask_human)"},
			deny:    []string{"read_url(*)", "execute_url(*)"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, all, err := toolPermissions(tt.allowed, "/w", mcp)
			if err != nil || all != tt.all || !slices.Equal(p.Allow, tt.allow) || !slices.Equal(p.Deny, tt.deny) {
				t.Errorf("toolPermissions = %+v, %v, %v; want allow %v, deny %v, all %v", p, all, err, tt.allow, tt.deny, tt.all)
			}
		})
	}
	for name, allowed := range map[string][]string{"unknown": {"kubectl"}, "both shells": {"bash", "bash:readonly"}} {
		if _, _, err := toolPermissions(allowed, "/w", nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func commandRules(commands []string) []string {
	rules := make([]string, len(commands))
	for i, c := range commands {
		rules[i] = "command(" + c + ")"
	}
	return rules
}
