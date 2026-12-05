package runner

// ModelToolName is how a harness names an MCP server's tool to the model, given
// the harness as a workflow definition names it ("" is claude-code). The task a
// Verify run gives its agent names the browser and verify tools this way
// (M20, D249): a model that is told `record_evidence` while its harness offers
// `mcp__verify__record_evidence` calls neither well.
//
// The conventions are each adapter's own (claudecode, codex, pi, opencode and
// antigravity); their tests pin them, and this function's test pins it to
// theirs.
func ModelToolName(harness, server, tool string) string {
	switch harness {
	case "opencode":
		return server + "_" + tool
	case "antigravity":
		return "mcp_" + server + "_" + tool
	}
	// claude-code, codex and pi: mcp__<server>__<tool>. Pi replaces characters
	// other than letters, digits and underscores, which no server or tool name
	// here has.
	return "mcp__" + server + "__" + tool
}
