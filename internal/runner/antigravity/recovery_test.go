package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func TestRecoveryMessage(t *testing.T) {
	res := &turnResult{denied: []string{"command (Bash)"}, refusedCommands: []string{"ls", "find . -name x"}}
	tests := []struct {
		name  string
		res   *turnResult
		shell string
		want  []string
		not   []string
	}{
		{"read-only shell", res, "ls, cat", []string{"command (Bash)", "`find . -name x`", "only run these shell commands", "ls, cat", "without it"}, []string{"does not allow"}},
		{"free shell", res, "", []string{"does not allow it"}, []string{"only run these"}},
		{"no command known", &turnResult{denied: []string{"write_file (Write)"}}, "", []string{"write_file (Write)"}, []string{"did not run"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := recoveryMessage(tt.res, tt.shell)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
			for _, w := range tt.not {
				if strings.Contains(got, w) {
					t.Errorf("%q has %q", got, w)
				}
			}
		})
	}
}

func TestRules(t *testing.T) {
	ro := rules(runner.SessionConfig{SystemPrompt: "Be brief.", AllowedTools: []string{"read", "bash:readonly"}})
	for _, w := range []string{"Be brief.", "read-only", "git diff", "pwd", "git ls-files"} {
		if !strings.Contains(ro, w) {
			t.Errorf("rules %q lack %q", ro, w)
		}
	}
	if got := rules(runner.SessionConfig{SystemPrompt: "Be brief.", AllowedTools: []string{"bash"}}); got != "Be brief." {
		t.Errorf("rules = %q", got)
	}
	if got := rules(runner.SessionConfig{}); got != "" {
		t.Errorf("rules = %q", got)
	}
}

// A read-only session's rules file states its commands even without a system prompt.
func TestWriteConfigStatesTheReadOnlyCommands(t *testing.T) {
	home := runnertest.HomeEnv(t)["HOME"]
	cfg := runner.SessionConfig{Workdir: t.TempDir(), Model: "m", AllowedTools: []string{"bash:readonly"}}
	cleanup, err := writeConfig(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	b, err := os.ReadFile(filepath.Join(home, rulesPath))
	if err != nil || !strings.Contains(string(b), "git diff") {
		t.Errorf("rules file = %q, %v", b, err)
	}
}
