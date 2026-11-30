package codex

import (
	"testing"

	"github.com/misarescu/frankie/internal/runner"
)

func TestShellFor(t *testing.T) {
	tests := []struct {
		allowed []string
		want    shellMode
	}{
		{nil, shellFull},
		{[]string{"read", "glob", "edit", "write", "bash"}, shellFull},
		{[]string{"read", "grep", "glob", "bash:readonly"}, shellReadOnly},
		{[]string{"read", "grep"}, shellReadOnly},
	}
	for _, tt := range tests {
		got, err := shellFor(tt.allowed)
		if err != nil || got != tt.want {
			t.Errorf("shellFor(%v) = %v, %v; want %v", tt.allowed, got, err, tt.want)
		}
	}
	for name, allowed := range map[string][]string{
		"web fetch":                {"web-fetch"},
		"unknown":                  {"kubectl"},
		"both shells":              {"bash", "bash:readonly"},
		"edit without the shell":   {"read", "edit"},
		"write with a limited one": {"write", "bash:readonly"},
	} {
		if _, err := shellFor(allowed); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPermitted(t *testing.T) {
	tests := []struct {
		command string
		want    bool
	}{
		{"git diff", true},
		{"git diff --stat HEAD~1", true},
		{"git log --oneline | head -20", true},
		{"rg -n TODO internal | wc -l", true},
		{"ls", true},
		{"echo hello > hello.txt", false},
		{"cat file > other", false},
		{"cat file >> other", false},
		{"ls; rm -rf .", false},
		{"ls && rm -rf .", false},
		{"ls & ", false},
		{"cat $(echo secret)", false},
		{"cat `echo secret`", false},
		{"cat a\nrm b", false},
		{"cat a || rm b", false},
		{"git push", false},
		{"gitk", false},
		{"rm -rf .", false},
		{"git diffs", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := permitted(tt.command, runner.ReadOnlyCommands); got != tt.want {
			t.Errorf("permitted(%q) = %v, want %v", tt.command, got, tt.want)
		}
	}
}
