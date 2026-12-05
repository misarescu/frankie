package runner

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// verifyEnvName is what a credential's variable may be called: an upper-case
// identifier, so it is one the agent's commands can use as $NAME.
var verifyEnvName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// reservedEnvPrefixes and reservedEnv are the variables the runner and the
// harnesses use themselves. A Verify session's credentials never replace
// them: that would let a value meant for the application under test redirect
// the model's traffic or change what the process loads (invariant 1).
var (
	reservedEnvPrefixes = []string{
		"ANTHROPIC_", "OPENAI_", "OPENROUTER_", "GEMINI_", "GOOGLE_", "CLAUDE", "OPENCODE_", "PI_", "CODEX_",
		"AGY_", "FRANKIE_", "LD_", "NODE_", "NPM_", "PLAYWRIGHT_", "GIT_", "MCP_", "XDG_",
	}
	reservedEnv = []string{
		"PATH", "HOME", "USER", "SHELL", "PWD", "TMPDIR", "TERM", "LANG", "DISABLE_AUTOUPDATER",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	}
)

// ValidateVerifyEnv checks the environment a Verify session adds for the
// agent's commands (VerifySession.env): names are upper-case identifiers and
// none is one the runner uses itself. Values are not inspected and never
// appear in the error.
func ValidateVerifyEnv(env map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		switch {
		case !verifyEnvName.MatchString(name):
			return fmt.Errorf("verify env name %q is not an upper-case identifier", name)
		case slices.Contains(reservedEnv, name) || slices.ContainsFunc(reservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }):
			return fmt.Errorf("verify env name %q is one the runner or a harness uses", name)
		}
	}
	return nil
}
