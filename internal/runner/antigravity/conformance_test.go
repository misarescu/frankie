package antigravity

import (
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

// The shell tool's arguments as the model gives them: toolSummary is a
// required property of its schema.
func shellInput(command string) map[string]any {
	return map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 500, "toolSummary": "run a command"}
}

func TestConformance(t *testing.T) {
	runnertest.RunConformance(t, runnertest.Adapter{
		Binary: "agy",
		New: func(t *testing.T, bin string) runner.Harness {
			return &Harness{Binary: bin, KillGrace: 2 * time.Second}
		},
		ShellTool:   shellTool,
		AskTool:     MCPToolName(askhuman.ServerName, askhuman.ToolName),
		FactoryTool: MCPToolName(askhuman.FactoryDriverServerName, askhuman.ToolReleaseStatus),
		BrowserTool: MCPToolName(runner.BrowserServerName, "browser_snapshot"),
		APIs:        []runner.ModelAPI{runner.ModelAPIGemini},
		// The CLI cannot hide its write tools from the model; it refuses them.
		ReadOnlyRole: []string{"read", "grep", "glob", "bash:readonly"},
		ShellInput:   shellInput,
		// toolSummary is required of every tool, MCP tools included.
		AskInput:   func(q string) map[string]any { return map[string]any{"question": q, "toolSummary": "ask a person"} },
		OwnCallIDs: true,
	})
}
