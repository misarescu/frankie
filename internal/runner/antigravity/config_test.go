package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/runner"
)

var testGateway = runner.Gateway{BaseURL: "http://frankie-llm-gateway:4000/", APIKey: "sk-virtual", API: runner.ModelAPIGemini}

func TestSettings(t *testing.T) {
	cfg := runner.SessionConfig{Model: "gemini-3.8-flash", Workdir: "/w", Gateway: testGateway, AllowedTools: []string{"read", "bash:readonly"}}
	raw, err := Settings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		ModelProvider      string `json:"modelProvider"`
		CustomModelsConfig struct {
			CustomModels map[string]struct {
				ModelName         string `json:"modelName"`
				ToolFormatterType string `json:"toolFormatterType"`
			} `json:"customModels"`
		} `json:"customModelsConfig"`
		Permissions permissions `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	m := s.CustomModelsConfig.CustomModels[modelKey]
	if s.ModelProvider != "gemini" || m.ModelName != "gemini-api://models/gemini-3.8-flash" || m.ToolFormatterType != "TOOL_FORMATTER_TYPE_NONE" {
		t.Errorf("settings = %s", raw)
	}
	if !slices.Contains(s.Permissions.Allow, "command(git diff)") || !slices.Contains(s.Permissions.Deny, "write_file(*)") {
		t.Errorf("permissions = %+v", s.Permissions)
	}
	if strings.Contains(string(raw), "sk-virtual") {
		t.Error("the key is in settings.json")
	}

	// No list: no rules at all, the flag approves everything.
	cfg.AllowedTools = nil
	raw, err = Settings(cfg)
	if err != nil || strings.Contains(string(raw), "permissions") {
		t.Errorf("settings without a tool list = %s, %v", raw, err)
	}
	for _, model := range []string{"", "gemini pro", "models/x", "a?b"} {
		cfg.Model = model
		if _, err := Settings(cfg); err == nil {
			t.Errorf("model %q accepted", model)
		}
	}
}

func TestMCP(t *testing.T) {
	raw, err := MCP(runner.SessionConfig{MCPServers: []runner.MCPServer{{Name: "frankie", URL: "http://127.0.0.1:4321", Tools: []string{"ask_human"}}}})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		MCPServers map[string]struct {
			ServerURL      string                    `json:"serverUrl"`
			TimeoutSeconds int64                     `json:"timeoutSeconds"`
			EnabledTools   []string                  `json:"enabledTools"`
			Tools          map[string]map[string]any `json:"tools"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	s, ok := c.MCPServers["frankie"]
	if !ok || s.ServerURL != "http://127.0.0.1:4321" || s.TimeoutSeconds != 86400 || !slices.Equal(s.EnabledTools, []string{"ask_human"}) || s.Tools["ask_human"]["eager"] != true {
		t.Errorf("mcp_config.json = %s", raw)
	}
	if got := MCPToolName("frankie", "ask_human"); got != "mcp_frankie_ask_human" {
		t.Errorf("tool name = %q", got)
	}
}

func TestArgs(t *testing.T) {
	base := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--model", "frankie", "--disable-slash-commands"}
	tests := []struct {
		name    string
		allowed []string
		want    []string
	}{
		{"approves everything without a tool list", nil, append(slices.Clone(base), "--dangerously-skip-permissions")},
		{"pins accept-edits with a tool list", []string{"read"}, append(slices.Clone(base), "--mode", "accept-edits")},
	}
	for _, tt := range tests {
		got, err := Args(runner.SessionConfig{AllowedTools: tt.allowed})
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: Args = %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
	if _, err := Args(runner.SessionConfig{AllowedTools: []string{"kubectl"}}); err == nil {
		t.Error("an unknown tool was accepted")
	}
}

func TestEnvironment(t *testing.T) {
	env, err := environment(runner.SessionConfig{Gateway: testGateway})
	if err != nil {
		t.Fatal(err)
	}
	// The CLI appends /v1beta itself, so the base URL has no path and no trailing slash.
	if env["GOOGLE_GEMINI_BASE_URL"] != "http://frankie-llm-gateway:4000" || env["GEMINI_API_KEY"] != "sk-virtual" || env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" {
		t.Errorf("env = %v", env)
	}
	if _, err := environment(runner.SessionConfig{Gateway: runner.Gateway{API: runner.ModelAPIGemini}}); err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Errorf("without a gateway: err = %v", err)
	}
	for _, api := range []runner.ModelAPI{runner.ModelAPIAnthropic, runner.ModelAPIOpenAI} {
		if _, err := environment(runner.SessionConfig{Gateway: runner.Gateway{BaseURL: "http://gw", API: api}}); err == nil || !strings.Contains(err.Error(), "Gemini API only") {
			t.Errorf("%s: err = %v", api, err)
		}
	}
	if _, err := environment(runner.SessionConfig{Gateway: runner.Gateway{BaseURL: "http://gw"}}); err != nil {
		t.Errorf("unspecified API: %v", err)
	}
}

func TestWriteConfig(t *testing.T) {
	home := t.TempDir()
	cfg := runner.SessionConfig{
		Model: "gemini-3.8-flash", SystemPrompt: "You are the coder.", Workdir: "/w", Gateway: testGateway,
		MCPServers: []runner.MCPServer{{Name: "frankie", URL: "http://127.0.0.1:1", Tools: []string{"ask_human"}}},
	}
	cleanup, err := writeConfig(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{rulesPath: "You are the coder.", settingsPath: "gemini-api://models/gemini-3.8-flash", mcpPath: "serverUrl"} {
		b, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q, %v; want %q", rel, b, err, want)
		}
		if info, _ := os.Stat(filepath.Join(home, rel)); info.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", rel, info.Mode())
		}
	}
	cleanup()
	for _, rel := range []string{rulesPath, settingsPath, mcpPath} {
		if _, err := os.Stat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", rel, err)
		}
	}

	// Neither a prompt nor MCP servers: only the settings.
	cfg.SystemPrompt, cfg.MCPServers = "", nil
	cleanup, err = writeConfig(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, rel := range []string{rulesPath, mcpPath} {
		if _, err := os.Stat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Errorf("%s written without need: %v", rel, err)
		}
	}
}

func TestHomeDir(t *testing.T) {
	t.Setenv("HOME", "/from/process")
	if h, err := homeDir(runner.SessionConfig{Env: map[string]string{"HOME": "/from/session"}}); err != nil || h != "/from/session" {
		t.Errorf("session HOME = %q, %v", h, err)
	}
	if h, err := homeDir(runner.SessionConfig{}); err != nil || h != "/from/process" {
		t.Errorf("process HOME = %q, %v", h, err)
	}
	t.Setenv("HOME", "")
	if _, err := homeDir(runner.SessionConfig{}); err == nil {
		t.Error("no HOME accepted")
	}
}

// M20, D248: the Verify session's browser is a server of the CLI's
// mcp_config.json at its /mcp path, its tools are permitted by name in a
// restricted role, and the session's credentials are in no file it writes.
func TestBrowserServer(t *testing.T) {
	const secret = "s3cr3t-password"
	home := t.TempDir()
	cfg := runner.SessionConfig{
		Model: "gemini-3.8-flash", Workdir: "/w", Gateway: testGateway, AllowedTools: []string{"read", "bash"},
		Env:        map[string]string{"TEST_USER_PASSWORD": secret, "HOME": home},
		MCPServers: []runner.MCPServer{{Name: runner.BrowserServerName, URL: "http://127.0.0.1:41234/mcp", Tools: runner.BrowserToolNames}},
	}
	raw, err := MCP(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		MCPServers map[string]struct {
			ServerURL    string   `json:"serverUrl"`
			EnabledTools []string `json:"enabledTools"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if s := c.MCPServers["playwright"]; s.ServerURL != "http://127.0.0.1:41234/mcp" || !slices.Equal(s.EnabledTools, runner.BrowserToolNames) {
		t.Errorf("mcp_config.json = %s", raw)
	}
	settings, err := Settings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range runner.BrowserToolNames {
		if !strings.Contains(string(settings), "mcp(playwright/"+tool+")") {
			t.Errorf("%s is not permitted: %s", tool, settings)
		}
	}
	cleanup, err := writeConfig(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, rel := range []string{settingsPath, mcpPath} {
		b, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil || strings.Contains(string(b), secret) || strings.Contains(string(b), "run_code_unsafe") {
			t.Errorf("%s = %s, %v", rel, b, err)
		}
	}
}
