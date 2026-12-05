package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func sessionConfig() runner.SessionConfig {
	return runner.SessionConfig{
		Model: "openai/gpt-5.6-terra", SystemPrompt: "You are a \"careful\" coder.\nNo shortcuts.",
		Gateway: runner.Gateway{BaseURL: "http://gw:4000/", APIKey: "sk-virtual", API: runner.ModelAPIOpenAI},
	}
}

func parseConfig(t *testing.T, cfg runner.SessionConfig, files sessionFiles) map[string]any {
	t.Helper()
	b, err := Config(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	var conf map[string]any
	if err := toml.Unmarshal(b, &conf); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, b)
	}
	if strings.Contains(string(b), "sk-virtual") {
		t.Errorf("the virtual key is written to config.toml:\n%s", b)
	}
	return conf
}

func table(t *testing.T, conf map[string]any, path ...string) map[string]any {
	t.Helper()
	cur := conf
	for _, p := range path {
		next, ok := cur[p].(map[string]any)
		if !ok {
			t.Fatalf("config lacks table %v: %v", path, conf)
		}
		cur = next
	}
	return cur
}

func TestConfigGateway(t *testing.T) {
	conf := parseConfig(t, sessionConfig(), sessionFiles{catalog: "/home/catalog.json"})
	if conf["model"] != "openai/gpt-5.6-terra" || conf["model_provider"] != providerID || conf["model_catalog_json"] != "/home/catalog.json" {
		t.Errorf("model settings = %v", conf)
	}
	providers := table(t, conf, "model_providers")
	if len(providers) != 1 {
		t.Errorf("model providers = %v, want only the gateway", providers)
	}
	p := table(t, conf, "model_providers", providerID)
	if p["base_url"] != "http://gw:4000/v1" || p["env_key"] != keyEnv || p["wire_api"] != "responses" || p["supports_websockets"] != false {
		t.Errorf("gateway provider = %v", p)
	}
	if conf["developer_instructions"] != sessionConfig().SystemPrompt {
		t.Errorf("developer_instructions = %q", conf["developer_instructions"])
	}
}

// A role changes nothing a session can reach beside the gateway and nothing
// waits for a person.
func TestConfigClosesEverythingElse(t *testing.T) {
	conf := parseConfig(t, sessionConfig(), sessionFiles{catalog: "c.json"})
	if conf["approval_policy"] != "never" || conf["sandbox_mode"] != "danger-full-access" || conf["web_search"] != "disabled" || conf["check_for_update_on_startup"] != false {
		t.Errorf("top-level settings = %v", conf)
	}
	for _, path := range [][]string{{"analytics"}, {"feedback"}, {"agents"}, {"skills", "bundled"}, {"tools", "experimental_request_user_input"}} {
		if table(t, conf, path...)["enabled"] != false {
			t.Errorf("%v is not disabled", path)
		}
	}
	features := table(t, conf, "features")
	for _, f := range []string{"plugins", "apps", "memories", "goals", "code_mode", "hooks"} {
		if features[f] != false {
			t.Errorf("feature %s = %v, want off", f, features[f])
		}
	}
	if _, ok := conf["mcp_servers"]; ok {
		t.Errorf("mcp_servers = %v without MCP servers", conf["mcp_servers"])
	}
	if _, ok := conf["hooks"]; ok {
		t.Error("hooks without a read-only role")
	}
	env := table(t, conf, "shell_environment_policy")
	if exclude, _ := env["exclude"].([]any); len(exclude) != 1 || exclude[0] != keyEnv {
		t.Errorf("the shell keeps the gateway key: %v", env)
	}
}

func TestConfigMCPServersAndHook(t *testing.T) {
	cfg := sessionConfig()
	cfg.MCPServers = []runner.MCPServer{{Name: askhuman.ServerName, URL: "http://127.0.0.1:4242", Tools: []string{askhuman.ToolName}}}
	conf := parseConfig(t, cfg, sessionFiles{catalog: "c.json", hook: "/home/pretooluse.sh"})
	s := table(t, conf, "mcp_servers", askhuman.ServerName)
	if s["url"] != "http://127.0.0.1:4242" || s["tool_timeout_sec"] != int64(runner.MCPToolTimeout.Seconds()) {
		t.Errorf("ask-human server = %v", s)
	}
	if tools, _ := s["enabled_tools"].([]any); len(tools) != 1 || tools[0] != askhuman.ToolName {
		t.Errorf("enabled_tools = %v", s["enabled_tools"])
	}
	if table(t, conf, "features")["hooks"] != true {
		t.Error("hooks are off")
	}
	groups, _ := table(t, conf, "hooks")["PreToolUse"].([]any)
	if len(groups) != 1 {
		t.Fatalf("PreToolUse = %v", groups)
	}
	hooks, _ := groups[0].(map[string]any)["hooks"].([]any)
	if len(hooks) != 1 || hooks[0].(map[string]any)["command"] != "/home/pretooluse.sh" || hooks[0].(map[string]any)["type"] != "command" {
		t.Errorf("hook = %v", hooks)
	}
}

func TestConfigRejects(t *testing.T) {
	tests := map[string]func(*runner.SessionConfig){
		"no gateway":    func(c *runner.SessionConfig) { c.Gateway = runner.Gateway{} },
		"no model":      func(c *runner.SessionConfig) { c.Model = "" },
		"Anthropic API": func(c *runner.SessionConfig) { c.Gateway.API = runner.ModelAPIAnthropic },
	}
	for name, mutate := range tests {
		cfg := sessionConfig()
		mutate(&cfg)
		if _, err := Config(cfg, sessionFiles{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestArgs(t *testing.T) {
	task := Args("", false)
	resume := Args("thread-1", true)
	if want := "exec --json"; !strings.HasPrefix(strings.Join(task, " "), want) || task[len(task)-1] != "-" {
		t.Errorf("task args = %v", task)
	}
	if slices.Contains(task, "resume") || slices.Contains(task, "--dangerously-bypass-hook-trust") {
		t.Errorf("task args = %v", task)
	}
	if i := slices.Index(resume, "resume"); i != 1 || resume[len(resume)-2] != "thread-1" || resume[len(resume)-1] != "-" || !slices.Contains(resume, "--dangerously-bypass-hook-trust") {
		t.Errorf("resume args = %v", resume)
	}
	for _, args := range [][]string{task, resume} {
		for _, must := range []string{"--json", "--dangerously-bypass-approvals-and-sandbox", "--ignore-rules"} {
			if !slices.Contains(args, must) {
				t.Errorf("%v lacks %s", args, must)
			}
		}
		if slices.Contains(args, "--trust") {
			t.Errorf("%v trusts the project", args)
		}
	}
}

// The bundled catalog's template becomes the session's model: plain tools,
// no apply_patch, no code mode, under the gateway's name.
func TestCatalogDescribesTheSessionModel(t *testing.T) {
	bin := runnertest.Binary(t, "codex")
	out, err := catalog(context.Background(), bin, []string{"CODEX_HOME=" + t.TempDir(), "HOME=" + t.TempDir()}, "openai/gpt-5.6-terra")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(out, &c); err != nil || len(c.Models) != 1 {
		t.Fatalf("catalog = %s, %v", out, err)
	}
	m := c.Models[0]
	for field, want := range map[string]string{"slug": `"openai/gpt-5.6-terra"`, "apply_patch_tool_type": "null", "upgrade": "null", "shell_type": `"unified_exec"`} {
		if string(m[field]) != want {
			t.Errorf("%s = %s, want %s", field, m[field], want)
		}
	}
	if _, ok := m["tool_mode"]; ok {
		t.Errorf("tool_mode = %s: the model would run its tools through code mode", m["tool_mode"])
	}
	if string(m["use_responses_lite"]) != "false" {
		t.Errorf("use_responses_lite = %s", m["use_responses_lite"])
	}
}

// M20, D248: the Verify session's browser is an MCP server of Codex's
// configuration at its /mcp path, with every tool of the list enabled, and the
// session's credentials are not in the file.
func TestConfigBrowserServer(t *testing.T) {
	const secret = "s3cr3t-password"
	cfg := sessionConfig()
	cfg.Env = map[string]string{"TEST_USER_PASSWORD": secret}
	cfg.MCPServers = []runner.MCPServer{{Name: runner.BrowserServerName, URL: "http://127.0.0.1:41234/mcp", Tools: runner.BrowserToolNames}}
	raw, err := Config(cfg, sessionFiles{catalog: "c.json"})
	if err != nil {
		t.Fatal(err)
	}
	conf := parseConfig(t, cfg, sessionFiles{catalog: "c.json"})
	s := table(t, conf, "mcp_servers", runner.BrowserServerName)
	if s["url"] != "http://127.0.0.1:41234/mcp" {
		t.Errorf("server = %v", s)
	}
	enabled, _ := s["enabled_tools"].([]any)
	if len(enabled) != len(runner.BrowserToolNames) {
		t.Errorf("enabled_tools = %v", enabled)
	}
	for _, tool := range enabled {
		if tool == "browser_run_code_unsafe" {
			t.Error("the code-running tool is enabled")
		}
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("config holds the credential: %s", raw)
	}
}
