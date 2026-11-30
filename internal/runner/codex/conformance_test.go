package codex

import (
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func TestConformance(t *testing.T) {
	runnertest.RunConformance(t, runnertest.Adapter{
		Binary: "codex",
		New: func(t *testing.T, bin string) runner.Harness {
			return &Harness{Binary: bin, TempDir: t.TempDir(), KillGrace: 2 * time.Second}
		},
		ShellTool:    shellTool,
		ShellArg:     "cmd",
		OwnCallIDs:   true,
		AskTool:      "mcp__frankie__ask_human",
		APIs:         []runner.ModelAPI{runner.ModelAPIOpenAI},
		ReadOnlyRole: []string{"read", "grep", "glob", "bash:readonly"},
		WriteTools:   []string{"apply_patch"},
	})
}
