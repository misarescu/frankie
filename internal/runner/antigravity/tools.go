package antigravity

import (
	"fmt"
	"slices"

	"github.com/misarescu/frankie/internal/runner"
)

// permissions are the allow and deny rules of settings.json (`action(target)`
// strings; a deny rule beats an allow rule in every mode).
type permissions struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// knownTools are the harness-neutral tool names of a role's allowed_tools
// (docs/spec/03) that Antigravity can provide.
var knownTools = []string{"read", "grep", "glob", "edit", "write", "bash", "bash:readonly", "web-fetch"}

// toolPermissions turns a role's allowed_tools into what the session approves.
//
// Antigravity has no switch to remove a tool from the model's list, only
// permissions, and headless mode ends a turn at the first action nothing
// approves (the result then says SUCCESS, the process exits 0: the session
// reports it as a failure). So a role with no list approves everything, as the
// other adapters do (the pod is the sandbox): approveAll. A role with a list
// approves exactly its tools, and a tool it lacks is refused:
//
//   - read, grep, glob: read_file anywhere. Reading the workspace cannot be
//     withheld; grep and glob are shell commands there (the agent has no
//     search tools of its own), so they come with bash.
//   - edit, write: write_file in the workspace. Antigravity has one write
//     permission for write_file and edit_file, so either grants both; without
//     them every write is denied, and the model gets an error and continues.
//   - bash: any command. bash:readonly: the commands of runner.ReadOnlyCommands
//     and pipelines of them, nothing with a redirection, list or substitution
//     (the permission engine parses the command, which the other harnesses'
//     prefix rules do not).
//   - web-fetch: read_url and execute_url, denied without it.
//   - the session's MCP tools.
func toolPermissions(allowed []string, workdir string, mcp []runner.MCPServer) (p permissions, approveAll bool, err error) {
	if len(allowed) == 0 {
		return permissions{}, true, nil
	}
	for _, name := range allowed {
		if !slices.Contains(knownTools, name) {
			return permissions{}, false, fmt.Errorf("antigravity: unknown tool %q", name)
		}
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(allowed, func(a string) bool { return slices.Contains(names, a) })
	}
	if has("bash") && has("bash:readonly") {
		return permissions{}, false, fmt.Errorf("antigravity: bash and bash:readonly together")
	}
	if has("read", "grep", "glob") {
		p.Allow = append(p.Allow, "read_file(*)")
	}
	if has("edit", "write") {
		p.Allow = append(p.Allow, "write_file("+workdir+")")
	} else {
		p.Deny = append(p.Deny, "write_file(*)")
	}
	switch {
	case has("bash"):
		p.Allow = append(p.Allow, "command(*)")
	case has("bash:readonly"):
		for _, c := range runner.ReadOnlyCommands {
			p.Allow = append(p.Allow, "command("+c+")")
		}
	}
	if has("web-fetch") {
		p.Allow = append(p.Allow, "read_url(*)", "execute_url(*)")
	} else {
		p.Deny = append(p.Deny, "read_url(*)", "execute_url(*)")
	}
	for _, m := range mcp {
		for _, t := range m.Tools {
			p.Allow = append(p.Allow, "mcp("+m.Name+"/"+t+")")
		}
	}
	return p, false, nil
}
