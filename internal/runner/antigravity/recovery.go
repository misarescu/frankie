package antigravity

import (
	"fmt"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/runner"
)

// maxRecoveries bounds how often a session answers a refused action with a
// follow-up message before it fails: a model that keeps asking for what the
// role does not allow is not going to route around it. The count starts over
// at every turn that was not refused.
const maxRecoveries = 3

// readOnlyShell is what a read-only role's shell may run, worded for the
// model; "" when the role's shell is not restricted.
func readOnlyShell(allowed []string) string {
	if !slices.Contains(allowed, "bash:readonly") {
		return ""
	}
	return strings.Join(runner.ReadOnlyCommands, ", ")
}

// rules is the session's always-on instructions: the role's system prompt,
// and for a read-only shell the commands it may run, so the model rarely
// asks for another.
func rules(cfg runner.SessionConfig) string {
	var parts []string
	if cfg.SystemPrompt != "" {
		parts = append(parts, cfg.SystemPrompt)
	}
	if shell := readOnlyShell(cfg.AllowedTools); shell != "" {
		parts = append(parts, "The shell in this session is read-only: it runs only these commands, alone or in a pipeline, "+
			"with no redirection, command list or substitution: "+shell+". Any other command is refused and ends your turn. "+
			"To look for files, use ls, tree or git ls-files; to search contents, use grep, rg or git grep.")
	}
	return strings.Join(parts, "\n\n")
}

// recoveryMessage is the follow-up that tells the model its action was
// refused, after the CLI ended the turn at the refusal.
func recoveryMessage(res *turnResult, shell string) string {
	var b strings.Builder
	b.WriteString("The harness refused an action and ended your turn: " + strings.Join(res.denied, ", ") + ".")
	if len(res.refusedCommands) > 0 {
		fmt.Fprintf(&b, " The command that did not run: `%s`.", res.refusedCommands[len(res.refusedCommands)-1])
	}
	if shell != "" {
		b.WriteString(" This step may only run these shell commands, alone or in a pipeline, with no redirection, command list or substitution: " + shell + ".")
	} else {
		b.WriteString(" This step's role does not allow it.")
	}
	b.WriteString(" Continue the task without it, with what you are allowed to do.")
	return b.String()
}
