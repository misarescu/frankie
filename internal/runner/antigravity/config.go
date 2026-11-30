package antigravity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/misarescu/frankie/internal/runner"
)

// modelKey names the session's model in settings.json; --model selects it by this key.
const modelKey = "frankie"

// Paths under the home directory, where Antigravity reads its configuration
// (it has no variable that moves them).
var (
	settingsPath = filepath.Join(".gemini", "antigravity-cli", "settings.json")
	mcpPath      = filepath.Join(".gemini", "config", "mcp_config.json")
	rulesPath    = filepath.Join(".gemini", "GEMINI.md")
)

// Settings is the CLI's settings.json for a session. modelProvider "gemini"
// makes it send model requests to the Gemini API with the key from
// GEMINI_API_KEY and never sign in. The session's model is its only custom
// model: the CLI's own model list names Google's models, and a custom model's
// name goes to the API as given, so any model id the gateway serves works. A
// model name is "gemini-api://models/<id>"; the docs' "<base_url>" form is
// not a base URL (1.5.20 puts it into the request path), the base URL is
// GOOGLE_GEMINI_BASE_URL.
func Settings(cfg runner.SessionConfig) ([]byte, error) {
	if cfg.Model == "" || strings.ContainsAny(cfg.Model, " \t\n/?#") {
		return nil, fmt.Errorf("antigravity: %q is not a Gemini model id", cfg.Model)
	}
	perms, _, err := toolPermissions(cfg.AllowedTools, cfg.Workdir, cfg.MCPServers)
	if err != nil {
		return nil, err
	}
	s := map[string]any{
		"modelProvider": "gemini",
		"customModelsConfig": map[string]any{"customModels": map[string]any{modelKey: map[string]any{
			"modelName":         "gemini-api://models/" + cfg.Model,
			"label":             modelKey,
			"toolFormatterType": "TOOL_FORMATTER_TYPE_NONE", // the API's native tool calls
		}}},
	}
	if len(perms.Allow) > 0 || len(perms.Deny) > 0 {
		s["permissions"] = perms
	}
	return json.Marshal(s)
}

// MCP is the CLI's global mcp_config.json for a session's MCP servers (the
// only ones it gets from here; a repo may add its own, see Args): each tool
// is declared to the model directly rather than found through a schema file,
// and a call may wait as long as a session may.
func MCP(cfg runner.SessionConfig) ([]byte, error) {
	servers := map[string]any{}
	for _, m := range cfg.MCPServers {
		tools := map[string]any{}
		for _, t := range m.Tools {
			tools[t] = map[string]any{"eager": true}
		}
		servers[m.Name] = map[string]any{
			"serverUrl":      m.URL,
			"timeoutSeconds": int64(runner.MCPToolTimeout.Seconds()),
			"enabledTools":   m.Tools,
			"tools":          tools,
		}
	}
	return json.Marshal(map[string]any{"mcpServers": servers})
}

// MCPToolName is how the model sees an MCP tool: mcp_<server>_<tool>.
func MCPToolName(server, tool string) string { return "mcp_" + server + "_" + tool }

// Args are the CLI's command-line arguments: headless with streaming input
// and output (the prompts come on stdin), the session's model, and slash
// commands and skills off, so a task that starts with "/" is a task.
//
// A role with a tool list runs in accept-edits mode with the permission rules
// of Settings; the mode is pinned because the default depends on whether the
// terminal sandbox is available. A role without one approves everything.
//
// Not covered: the repo's own .agents/ folder (rules, skills, hooks and MCP
// servers, including commands to start) loads from the workspace and nothing
// disables it. The pod is the sandbox, as for any code the repo runs.
func Args(cfg runner.SessionConfig) ([]string, error) {
	_, approveAll, err := toolPermissions(cfg.AllowedTools, cfg.Workdir, cfg.MCPServers)
	if err != nil {
		return nil, err
	}
	args := []string{
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--model", modelKey, "--disable-slash-commands",
	}
	if approveAll {
		return append(args, "--dangerously-skip-permissions"), nil
	}
	return append(args, "--mode", "accept-edits"), nil
}

// environment is what the CLI needs besides its arguments: the gateway as its
// Gemini endpoint with the virtual key as the API key, and no self-update
// (the version is the image's).
func environment(cfg runner.SessionConfig) (map[string]string, error) {
	g := cfg.Gateway
	if g.BaseURL == "" {
		return nil, errors.New("antigravity: the session needs the gateway (StartRequest.gateway)")
	}
	if g.API != runner.ModelAPIGemini && g.API != "" {
		return nil, errors.New("antigravity: Antigravity speaks the Gemini API only, not " + string(g.API))
	}
	return map[string]string{
		"GOOGLE_GEMINI_BASE_URL":      strings.TrimSuffix(g.BaseURL, "/"),
		"GEMINI_API_KEY":              g.APIKey,
		"AGY_CLI_DISABLE_AUTO_UPDATE": "true",
	}, nil
}

// homeDir is where the session's CLI finds its configuration: the HOME it runs with.
func homeDir(cfg runner.SessionConfig) (string, error) {
	if h := cfg.Env["HOME"]; h != "" {
		return h, nil
	}
	if h := os.Getenv("HOME"); h != "" {
		return h, nil
	}
	return "", errors.New("antigravity: no HOME to hold the CLI's configuration")
}

// writeConfig writes the session's configuration files under home and
// returns a function that removes them. The files hold no secret: the key
// comes from the environment.
func writeConfig(cfg runner.SessionConfig, home string) (cleanup func(), err error) {
	files := map[string][]byte{}
	if files[settingsPath], err = Settings(cfg); err != nil {
		return nil, err
	}
	if len(cfg.MCPServers) > 0 {
		if files[mcpPath], err = MCP(cfg); err != nil {
			return nil, err
		}
	}
	if cfg.SystemPrompt != "" {
		// A global rule that is always on; the CLI has no system prompt flag.
		files[rulesPath] = []byte(cfg.SystemPrompt)
	}
	var written []string
	cleanup = func() {
		for _, p := range written {
			_ = os.Remove(p)
		}
	}
	for rel, content := range files {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			cleanup()
			return nil, fmt.Errorf("antigravity: %w", err)
		}
		if err := os.WriteFile(p, content, 0o600); err != nil {
			cleanup()
			return nil, fmt.Errorf("antigravity: %w", err)
		}
		written = append(written, p)
	}
	return cleanup, nil
}
