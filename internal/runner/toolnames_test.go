package runner_test

import (
	"testing"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/antigravity"
	"github.com/misarescu/frankie/internal/runner/pi"
)

// M20, D249: the names a Verify task gives the model are the ones each
// adapter's harness shows it.
func TestModelToolName(t *testing.T) {
	const server, tool = "verify", "record_evidence"
	for harness, want := range map[string]string{
		"":            "mcp__verify__record_evidence",
		"claude-code": "mcp__verify__record_evidence",
		"codex":       "mcp__verify__record_evidence",
		"pi":          pi.MCPToolName(server, tool),
		"opencode":    "verify_record_evidence",
		"antigravity": antigravity.MCPToolName(server, tool),
	} {
		if got := runner.ModelToolName(harness, server, tool); got != want {
			t.Errorf("ModelToolName(%q) = %q, want %q", harness, got, want)
		}
	}
	for _, name := range []string{"browser_snapshot", "browser_take_screenshot"} {
		if got, want := runner.ModelToolName("pi", runner.BrowserServerName, name), pi.MCPToolName(runner.BrowserServerName, name); got != want {
			t.Errorf("pi names %s %q, the adapter %q", name, got, want)
		}
	}
}
