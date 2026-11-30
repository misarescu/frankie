package codex

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// shellMode is how much of its shell a session lets Codex use.
type shellMode int

const (
	shellFull     shellMode = iota // any command
	shellReadOnly                  // only runner.ReadOnlyCommands pipelines, checked by the hook
)

// shellFor maps a role's harness-neutral allowed_tools (docs/spec/03) to the
// shell Codex gets. Codex has no per-tool switches: its only tools are the
// shell (which also reads, searches and, through shell commands, edits) and
// the session's MCP tools, so a role's tools decide how free the shell is.
// No list keeps the defaults: the pod is the sandbox.
//
//   - bash: any command.
//   - bash:readonly, or only read, grep and glob: only the read-only commands.
//   - edit or write without bash: refused, since Codex can edit only through
//     the shell, which the role would not have in full.
//   - web-fetch: refused, Codex has no such tool (its hosted web search goes
//     to the model provider, not through the gateway).
func shellFor(allowed []string) (shellMode, error) {
	has := func(name string) bool { return slices.Contains(allowed, name) }
	for _, name := range allowed {
		switch name {
		case "read", "grep", "glob", "edit", "write", "bash", "bash:readonly":
		default:
			return 0, fmt.Errorf("codex: tool %q is not available in codex", name)
		}
	}
	switch {
	case len(allowed) == 0:
		return shellFull, nil
	case has("bash") && has("bash:readonly"):
		return 0, errors.New("codex: bash and bash:readonly together")
	case has("bash"):
		return shellFull, nil
	case has("edit") || has("write"):
		return 0, errors.New("codex: edit and write need the full shell (bash): Codex edits through its shell")
	}
	return shellReadOnly, nil
}

// refusal explains a refused tool call to the model.
func refusal(commands []string) string {
	return "Only read-only commands are allowed here: " + strings.Join(commands, ", ")
}

// permitted reports whether a shell command may run in a read-only session:
// every segment of a pipeline is one of the commands, alone or with
// arguments; redirections, command lists, substitutions and several lines are
// refused (the same rule as pi's read-only shell, D50).
func permitted(command string, commands []string) bool {
	if strings.ContainsAny(command, ";&<>`\n\r") || strings.Contains(command, "$(") {
		return false
	}
	for segment := range strings.SplitSeq(command, "|") {
		s := strings.TrimSpace(segment)
		if !slices.ContainsFunc(commands, func(c string) bool { return s == c || strings.HasPrefix(s, c+" ") }) {
			return false
		}
	}
	return true
}
