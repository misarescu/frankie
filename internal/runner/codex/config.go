package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/misarescu/frankie/internal/runner"
)

// Names the configuration uses.
const (
	// providerID is the Codex model provider for the LLM gateway.
	providerID = "frankie"
	// keyEnv holds the virtual key; the provider reads it from there, so it is
	// never written to disk.
	keyEnv = "FRANKIE_GATEWAY_KEY"
	// templateModel is the model of Codex's bundled catalog that every
	// session's model is described as (see catalog).
	templateModel = "gpt-5.5"
)

// sessionFiles are the paths in a session's Codex home that its configuration names.
type sessionFiles struct {
	catalog string // model catalog JSON
	hook    string // PreToolUse hook script; empty without one
}

// Config is Codex's config.toml for a session, written to a Codex home of its
// own (CODEX_HOME). Codex reads no other user configuration, and the repo's
// own (.codex/ in the workspace) is only read for a project Codex trusts,
// which a session never does (no --trust, no `projects` entry).
//
// The gateway is the only model provider, serving only the session's model;
// everything else that could reach another service or change the role is off:
// no approvals and no sandbox (the pod is the sandbox), no web search, update
// checks, analytics or feedback, no plugins, apps, skills, memories, goals or
// sub-agents, and no request_user_input tool (questions go through the
// ask-human MCP tool).
func Config(cfg runner.SessionConfig, files sessionFiles) ([]byte, error) {
	g := cfg.Gateway
	switch {
	case g.BaseURL == "":
		return nil, errors.New("codex: the session needs the gateway (StartRequest.gateway)")
	case cfg.Model == "":
		return nil, errors.New("codex: the session needs a model")
	case g.API != runner.ModelAPIOpenAI && g.API != "":
		return nil, fmt.Errorf("codex: speaks only the OpenAI API, not %q", g.API)
	}
	conf := map[string]any{
		"model":                       cfg.Model,
		"model_provider":              providerID,
		"model_catalog_json":          files.catalog,
		"approval_policy":             "never",
		"sandbox_mode":                "danger-full-access",
		"web_search":                  "disabled",
		"check_for_update_on_startup": false,
		"allow_login_shell":           false,
		"include_apps_instructions":   false,
		"agents":                      map[string]any{"enabled": false},
		"skills":                      map[string]any{"include_instructions": false, "bundled": map[string]any{"enabled": false}},
		"tools":                       map[string]any{"experimental_request_user_input": map[string]any{"enabled": false}},
		"analytics":                   map[string]any{"enabled": false},
		"feedback":                    map[string]any{"enabled": false},
		"history":                     map[string]any{"persistence": "none"},
		"features": map[string]any{
			"plugins": false, "apps": false, "memories": false, "goals": false, "code_mode": false,
			"shell_snapshot": false, "hooks": files.hook != "",
		},
		"model_providers": map[string]any{providerID: map[string]any{
			"name":                "Frankie LLM gateway",
			"base_url":            strings.TrimSuffix(g.BaseURL, "/") + "/v1",
			"env_key":             keyEnv,
			"wire_api":            "responses",
			"supports_websockets": false,
		}},
		// The model's commands see the environment of the pod, as for the
		// other harnesses, except the gateway key. They run on a terminal, so
		// a pager must not wait for keys (less would also run commands).
		"shell_environment_policy": map[string]any{
			"inherit": "all", "ignore_default_excludes": true, "exclude": []string{keyEnv},
			"set": map[string]string{"PAGER": "cat", "GIT_PAGER": "cat"},
		},
	}
	if cfg.SystemPrompt != "" {
		conf["developer_instructions"] = cfg.SystemPrompt
	}
	if len(cfg.MCPServers) > 0 {
		servers := map[string]any{}
		for _, m := range cfg.MCPServers {
			s := map[string]any{"url": m.URL, "tool_timeout_sec": int64(runner.MCPToolTimeout.Seconds())}
			if len(m.Tools) > 0 {
				s["enabled_tools"] = m.Tools
			}
			servers[m.Name] = s
		}
		conf["mcp_servers"] = servers
	}
	if files.hook != "" {
		conf["hooks"] = map[string]any{"PreToolUse": []map[string]any{{
			"matcher": ".*",
			"hooks":   []map[string]any{{"type": "command", "command": files.hook, "timeout": 30}},
		}}}
	}
	return toml.Marshal(conf)
}

// Args are the arguments of the codex process that runs a task, or, with a
// thread, resumes it for a steering message. The prompt comes on stdin. Rules
// files (execpolicy) are ignored; the flags that skip approvals, the sandbox
// and the hooks' review are the ones for an environment that is sandboxed
// from outside, as the pod is.
func Args(thread string, hook bool) []string {
	args := []string{"exec"}
	if thread != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--dangerously-bypass-approvals-and-sandbox", "--ignore-rules", "--skip-git-repo-check")
	if hook {
		args = append(args, "--dangerously-bypass-hook-trust")
	}
	if thread != "" {
		args = append(args, thread)
	}
	return append(args, "-")
}

// catalog is the model catalog of a session, with the one model it uses.
//
// Codex knows its models by name and, for the ones it knows, picks their tool
// mode: the newest OpenAI models run their tools through a JavaScript code
// mode host and a lite Responses format that LiteLLM does not carry, while
// unknown names get fallback metadata and a warning on every run. Model refs
// are the gateway's names, which can be either, so the session's model is
// described to Codex as the template model (plain function tools, a shell
// that runs commands, no apply_patch) under its own name. apply_patch is
// dropped because it is a freeform (custom) tool, which only OpenAI's own
// Responses API serves: through LiteLLM to another provider it would fail the
// request, and the model edits files through its shell instead.
func catalog(ctx context.Context, bin string, env []string, model string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, "debug", "models", "--bundled")
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("codex: reading the bundled model catalog: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var bundled struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(out, &bundled); err != nil {
		return nil, fmt.Errorf("codex: reading the bundled model catalog: %w", err)
	}
	for _, m := range bundled.Models {
		var slug string
		if json.Unmarshal(m["slug"], &slug) != nil || slug != templateModel {
			continue
		}
		name, _ := json.Marshal(model)
		m["slug"], m["display_name"] = name, name
		m["upgrade"], m["apply_patch_tool_type"] = json.RawMessage("null"), json.RawMessage("null")
		return json.Marshal(map[string]any{"models": []any{m}})
	}
	return nil, fmt.Errorf("codex: the bundled model catalog lacks %s, the template for the session's model", templateModel)
}
