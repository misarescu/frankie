package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestLoadConfigFile(t *testing.T) {
	t.Setenv("FRANKIE_TEST_ANTHROPIC_KEY", "sk-ant-seed")
	path := filepath.Join(t.TempDir(), "c.json")
	err := os.WriteFile(path, []byte(`{
	  "repos": [{"name": "misarescu/Goodreads-Clone", "upstream": "https://github.com/misarescu/Goodreads-Clone.git", "keyPrefix": "gc"}],
	  "intakeLabel": "factory", "pollInterval": "30s", "maxConcurrentIssues": 2,
	  "temporal": {"address": "frankie-temporal:7233", "namespace": "frankie"},
	  "gatewayAdminURL": "http://frankie-llm-gateway:4000",
	  "providers": [{"name": "anthropic", "kind": "anthropic", "keyEnv": "FRANKIE_TEST_ANTHROPIC_KEY", "models": [{"id": "claude-sonnet-5-5"}]},
	                {"name": "openrouter", "kind": "openrouter", "apiBase": "https://openrouter.ai/api/v1", "rpm": 60, "keyEnv": "FRANKIE_TEST_NO_SUCH_KEY",
	                 "models": [{"id": "openai/gpt-5.6-terra", "inputUSDPerMTok": 2, "outputUSDPerMTok": 12}]}],
	  "agent": {"namespace": "frankie-agents", "runnerImage": "img", "verifierImage": "vimg", "cpu": "2", "memory": "3Gi", "workspaceSize": "10Gi",
	            "podDeadline": "2h", "sessionTimeout": "2h", "idleTimeout": "20m", "model": "anthropic/claude-sonnet-5-5", "budgetUSD": 2}
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := LoadConfigFile(path, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].BaseBranch != "main" || cfg.Repos[0].KeyPrefix != "gc" {
		t.Errorf("repos = %+v", cfg.Repos)
	}
	a := cfg.Agent
	// Two durations with the same value must both be set.
	if a.PodDeadline != 2*time.Hour || a.SessionTimeout != 2*time.Hour || a.IdleTimeout != 20*time.Minute || cfg.PollInterval != 30*time.Second {
		t.Errorf("durations: deadline %s session %s idle %s poll %s", a.PodDeadline, a.SessionTimeout, a.IdleTimeout, cfg.PollInterval)
	}
	if a.VerifierImage != "vimg" || a.RunnerImage != "img" { // M20, D248
		t.Errorf("images = %q, %q", a.RunnerImage, a.VerifierImage)
	}
	if a.Limits.Memory().String() != "3Gi" || a.WorkspaceSize.String() != "10Gi" || a.BudgetUSD != 2 {
		t.Errorf("agent = %+v", a)
	}
	if cfg.TemporalAddress != "frankie-temporal:7233" || cfg.TemporalNamespace != "frankie" || cfg.IntakeLabel != "factory" || cfg.MaxConcurrentIssues != 2 {
		t.Errorf("cfg = %+v", cfg)
	}
	// The agent's key is granted the model under its gateway name; runs are
	// checked against the ref and the providers read when they start.
	if a.Model != "claude-sonnet-5-5" || cfg.Models.Default != "anthropic/claude-sonnet-5-5" {
		t.Errorf("model = %q, models = %+v", a.Model, cfg.Models)
	}
	// M14, D166: llmGateway.providers only seed the table. A key comes from the
	// variable the chart names when its Secret exists, and is empty when not.
	if len(cfg.ProviderSeeds) != 2 {
		t.Fatalf("seeds = %+v", cfg.ProviderSeeds)
	}
	anth, or := cfg.ProviderSeeds[0], cfg.ProviderSeeds[1]
	if anth.Key != "sk-ant-seed" || anth.Kind != "anthropic" || or.Key != "" || or.APIBase != "https://openrouter.ai/api/v1" || *or.RPM != 60 ||
		or.Models[0].ID != "openai/gpt-5.6-terra" || *or.Models[0].InputUSDPerMTok != 2 || *or.Models[0].OutputUSDPerMTok != 12 {
		t.Errorf("seeds = %+v", cfg.ProviderSeeds)
	}
}

// M14, D166: a deployment with no providers boots, and so does one whose
// default model no provider serves yet: that is checked when a run starts.
func TestLoadConfigFileBootsWithoutProviders(t *testing.T) {
	for name, body := range map[string]string{
		"nothing":                        `{}`,
		"default model, no providers":    `{"agent": {"model": "anthropic/claude-sonnet-5-5"}}`,
		"default model, other providers": `{"providers": [{"name": "openai", "kind": "openai", "models": [{"id": "gpt-x"}]}], "agent": {"model": "anthropic/claude-sonnet-5-5"}}`,
	} {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		if err := LoadConfigFile(path, &cfg); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoadConfigFileErrors(t *testing.T) {
	for name, body := range map[string]string{
		"not json":                    `{`,
		"bad duration":                `{"pollInterval": "soon"}`,
		"negative concurrency":        `{"maxConcurrentIssues": -1}`,
		"bad quantity":                `{"agent": {"cpu": "lots", "memory": "1Gi"}}`,
		"unknown provider":            `{"providers": [{"name": "acme", "kind": "acme", "models": [{"id": "fast"}]}]}`,
		"provider without a kind":     `{"providers": [{"name": "anthropic", "models": [{"id": "claude-sonnet-5-5"}]}]}`,
		"model served twice":          `{"providers": [{"name": "a", "kind": "openai", "models": [{"id": "x"}]}, {"name": "b", "kind": "openrouter", "models": [{"id": "x"}]}]}`,
		"default model not a ref":     `{"agent": {"model": "claude-sonnet-5-5"}}`,
		"default model, unknown kind": `{"agent": {"model": "acme/claude-sonnet-5-5"}}`,
	} {
		path := filepath.Join(t.TempDir(), "c.json")
		_ = os.WriteFile(path, []byte(body), 0o600)
		var cfg Config
		if err := LoadConfigFile(path, &cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var cfg Config
	if path := filepath.Join(t.TempDir(), "c.json"); os.WriteFile(path, []byte(`{}`), 0o600) == nil {
		if err := LoadConfigFile(path, &cfg); err != nil || cfg.MaxConcurrentIssues != 1 {
			t.Errorf("unset maxConcurrentIssues = %d, %v; want 1", cfg.MaxConcurrentIssues, err)
		}
	}
	if err := LoadConfigFile("/does/not/exist.json", &cfg); err == nil {
		t.Error("missing file accepted")
	}
}

func TestLoadConfigFileToolchains(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}

	t.Run("configured", func(t *testing.T) {
		cfg, err := load(t, `{"toolchains": {
		  "registryURL": "http://frankie-registry.frankie.svc:5000", "pushHost": "frankie-registry.frankie.svc:5000",
		  "pullHost": "localhost:30500", "namespace": "frankie-build",
		  "runtimeClass": "kata", "serviceAccount": "frankie-build", "egressProxyURL": "http://proxy:3128",
		  "cpu": "2", "memory": "3Gi", "scratchSize": "10Gi", "deadline": "30m"}}`)
		if err != nil {
			t.Fatal(err)
		}
		tc := cfg.Toolchain
		if !tc.Enabled() || tc.PullHost != "localhost:30500" || tc.Build.PushHost != "frankie-registry.frankie.svc:5000" ||
			tc.Build.Deadline != 30*time.Minute || tc.Build.ScratchSize.String() != "10Gi" || tc.Build.Limits.Memory().String() != "3Gi" {
			t.Errorf("toolchain = %+v", tc)
		}
	})
	t.Run("collection", func(t *testing.T) {
		cfg, err := load(t, `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m",
		  "collect": {"interval": "24h", "minAge": "12h", "keep": 3, "registryNamespace": "frankie", "registryDeployment": "frankie-registry"}}}`)
		c := cfg.Toolchain.Collect
		if err != nil || c.Interval != 24*time.Hour || c.MinAge != 12*time.Hour || c.Keep != 3 || c.RegistryDeployment != "frankie-registry" {
			t.Errorf("collect = %+v, %v", c, err)
		}
		cfg, err = load(t, `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`)
		if err != nil || cfg.Toolchain.Collect.Interval != 0 {
			t.Errorf("no interval = %+v, %v; want collection off", cfg.Toolchain.Collect, err)
		}
	})
	t.Run("absent disables toolchain images", func(t *testing.T) {
		cfg, err := load(t, `{}`)
		if err != nil || cfg.Toolchain.Enabled() {
			t.Errorf("enabled = %v, err = %v", cfg.Toolchain.Enabled(), err)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		for name, body := range map[string]string{
			"bad deadline": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "soon"}}`,
			"bad quantity": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "lots", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`,
			"no pull host": `{"toolchains": {"registryURL": "http://r", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`,
			"collect too often": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m",
			  "collect": {"interval": "5m", "keep": 1, "registryNamespace": "n", "registryDeployment": "d"}}}`,
			"collect keeps nothing": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m",
			  "collect": {"interval": "24h", "keep": 0, "registryNamespace": "n", "registryDeployment": "d"}}}`,
			"collect without deployment": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m",
			  "collect": {"interval": "24h", "keep": 1, "registryNamespace": "n"}}}`,
			"collect bad min age": `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m",
			  "collect": {"interval": "24h", "minAge": "a while", "keep": 1, "registryNamespace": "n", "registryDeployment": "d"}}}`,
		} {
			if _, err := load(t, body); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})
}

func TestLoadConfigFileGate(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	t.Run("configured", func(t *testing.T) {
		cfg, err := load(t, `{"gate": {"commands": ["make check"], "cpu": "1", "memory": "2Gi", "workspaceSize": "5Gi", "deadline": "15m"}}`)
		if err != nil {
			t.Fatal(err)
		}
		g := cfg.Gate
		if len(g.Commands) != 1 || g.Commands[0] != "make check" || g.Deadline != 15*time.Minute ||
			g.Limits.Memory().String() != "2Gi" || g.WorkspaceSize.String() != "5Gi" {
			t.Errorf("gate = %+v", g)
		}
	})
	t.Run("defaults to the agent's resources and a 30m deadline", func(t *testing.T) {
		cfg, err := load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "workspaceSize": "10Gi"}}`)
		if err != nil {
			t.Fatal(err)
		}
		g := cfg.Gate
		if g.Deadline != 30*time.Minute || g.Limits.Memory().String() != "3Gi" || g.WorkspaceSize.String() != "10Gi" || g.Commands != nil {
			t.Errorf("gate = %+v", g)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		for name, body := range map[string]string{
			"blank command": `{"gate": {"commands": [" "]}}`,
			"bad deadline":  `{"gate": {"deadline": "-1m"}}`,
			"bad memory":    `{"gate": {"cpu": "1", "memory": "lots"}}`,
		} {
			if _, err := load(t, body); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})
}

func TestLoadConfigFileServices(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"services": {"maxPerPod": 2, "cpu": "500m", "memory": "512Mi"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Services.MaxPerPod != 2 || cfg.Services.Limits.Memory().String() != "512Mi" {
		t.Errorf("services = %+v", cfg.Services)
	}
	if cfg, err := load(t, `{}`); err != nil || cfg.Services.MaxPerPod != 0 {
		t.Errorf("absent: %+v, %v", cfg.Services, err)
	}
	for name, body := range map[string]string{
		"negative":     `{"services": {"maxPerPod": -1}}`,
		"bad quantity": `{"services": {"maxPerPod": 1, "cpu": "x", "memory": "512Mi"}}`,
	} {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadConfigFileSandboxEnv(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"sandboxEnv": {"GOPROXY": "http://frankie-athens.frankie.svc:3000"},
	  "toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.Env["GOPROXY"] != "http://frankie-athens.frankie.svc:3000" || cfg.Toolchain.Build.Env["GOPROXY"] == "" {
		t.Errorf("agent env %v, build env %v", cfg.Agent.Env, cfg.Toolchain.Build.Env)
	}
	for name, body := range map[string]string{
		"proxy override": `{"sandboxEnv": {"https_proxy": "http://evil"}}`,
		"bad name":       `{"sandboxEnv": {"A-B": "x"}}`,
	} {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// M5.2 (D77): each pod type's CPU request is read with its limits; read-only
// agent steps take the coder's request unless they have their own.
func TestLoadConfigFileCPURequests(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	t.Run("configured", func(t *testing.T) {
		cfg, err := load(t, `{
		  "agent": {"cpu": "2", "memory": "3Gi", "cpuRequest": "500m", "reviewerCPURequest": "250m"},
		  "gate": {"cpu": "2", "memory": "3Gi", "cpuRequest": "1"},
		  "toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "2", "memory": "4Gi", "cpuRequest": "250m", "scratchSize": "1Gi", "deadline": "1m"}}`)
		if err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]string{
			"agent": cfg.Agent.CPURequest.String(), "reviewer": cfg.Agent.ReviewerCPURequest.String(),
			"gate": cfg.Gate.CPURequest.String(), "build": cfg.Toolchain.Build.CPURequest.String(),
		} {
			want := map[string]string{"agent": "500m", "reviewer": "250m", "gate": "1", "build": "250m"}[name]
			if got != want {
				t.Errorf("%s cpu request = %s, want %s", name, got, want)
			}
		}
	})
	t.Run("unset", func(t *testing.T) {
		cfg, err := load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "cpuRequest": "500m"}}`)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Agent.ReviewerCPURequest.String(); got != "500m" {
			t.Errorf("reviewer cpu request = %s, want the coder's 500m", got)
		}
		if !cfg.Gate.CPURequest.IsZero() {
			t.Errorf("gate cpu request = %s, want none (its limit)", cfg.Gate.CPURequest.String())
		}
	})
	t.Run("invalid", func(t *testing.T) {
		for name, body := range map[string]string{
			"above the limit":      `{"agent": {"cpu": "2", "memory": "3Gi", "cpuRequest": "3"}}`,
			"reviewer above limit": `{"agent": {"cpu": "2", "memory": "3Gi", "reviewerCPURequest": "2500m"}}`,
			"zero":                 `{"gate": {"cpu": "2", "memory": "3Gi", "cpuRequest": "0"}}`,
			"not a quantity":       `{"gate": {"cpu": "2", "memory": "3Gi", "cpuRequest": "some"}}`,
			"without a limit":      `{"agent": {"cpuRequest": "500m"}}`,
			"build above limit":    `{"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "2", "memory": "4Gi", "cpuRequest": "4", "scratchSize": "1Gi", "deadline": "1m"}}`,
		} {
			if _, err := load(t, body); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})
}

// M5.2 (D80): whether projects may add egress hosts comes from the chart.
// D155: webhooks.publicURL is empty (no registration) or an http(s) URL.
func TestLoadConfigFileWebhooksPublicURL(t *testing.T) {
	for body, want := range map[string]string{
		`{}`:                            "",
		`{"webhooks":{"publicURL":""}}`: "",
		`{"webhooks":{"publicURL":"https://hooks.example.com/"}}`:    "https://hooks.example.com",
		`{"webhooks":{"publicURL":"https://example.com/frankie/h"}}`: "https://example.com/frankie/h",
	} {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		if err := LoadConfigFile(path, &cfg); err != nil || cfg.WebhooksPublicURL != want {
			t.Errorf("%s: publicURL = %q, %v; want %q", body, cfg.WebhooksPublicURL, err, want)
		}
	}
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(`{"webhooks":{"publicURL":"hooks.example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadConfigFile(path, &Config{}); err == nil {
		t.Error("a publicURL without a scheme was accepted")
	}
}

func TestLoadConfigFileEgressProjectAllow(t *testing.T) {
	for body, want := range map[string]bool{`{"egressProjectAllow": true}`: true, `{}`: false} {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		if err := LoadConfigFile(path, &cfg); err != nil || cfg.EgressProjectAllow != want {
			t.Errorf("%s: allow = %v, %v; want %v", body, cfg.EgressProjectAllow, err, want)
		}
	}
}

// D100: one node selector places agent, gate, branch update and build pods.
func TestLoadConfigFileSandboxNodeSelector(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"sandboxNodeSelector": {"k8s.scaleway.com/pool-name": "frankie-agents"},
	  "toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" ||
		cfg.Toolchain.Build.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" {
		t.Errorf("agent %v, build %v", cfg.Agent.NodeSelector, cfg.Toolchain.Build.NodeSelector)
	}
	if _, err := load(t, `{"sandboxNodeSelector": {"pool": "not a value!"}}`); err == nil {
		t.Error("a bad selector was accepted")
	}
}

// D101: the same tolerations go on agent, gate, branch update and build pods.
func TestLoadConfigFileSandboxTolerations(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"sandboxTolerations": [{"key": "frankie.dev/agents", "operator": "Equal", "value": "true", "effect": "NoSchedule"}],
	  "toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, tols := range map[string][]corev1.Toleration{"agent": cfg.Agent.Tolerations, "build": cfg.Toolchain.Build.Tolerations} {
		if len(tols) != 1 || tols[0].Key != "frankie.dev/agents" || tols[0].Value != "true" || tols[0].Effect != corev1.TaintEffectNoSchedule {
			t.Errorf("%s tolerations = %v", name, tols)
		}
	}
	if _, err := load(t, `{"sandboxTolerations": [{"key": "pool", "operator": "Exists", "value": "x"}]}`); err == nil {
		t.Error("a bad toleration was accepted")
	}
}

// D103: one headroom goes to agent, gate, branch update and build pods.
func TestLoadConfigFileSandboxGuestMemoryHeadroom(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	toolchains := `"toolchains": {"registryURL": "http://r", "pullHost": "h", "cpu": "1", "memory": "1Gi", "scratchSize": "1Gi", "deadline": "1m"}`
	cfg, err := load(t, `{"sandboxGuestMemoryHeadroom": "512Mi", `+toolchains+`}`)
	if err != nil {
		t.Fatal(err)
	}
	want := resource.MustParse("512Mi")
	if cfg.Agent.GuestMemoryHeadroom.Cmp(want) != 0 || cfg.Toolchain.Build.GuestMemoryHeadroom.Cmp(want) != 0 {
		t.Errorf("agent %s, build %s", cfg.Agent.GuestMemoryHeadroom.String(), cfg.Toolchain.Build.GuestMemoryHeadroom.String())
	}
	if cfg, err := load(t, `{`+toolchains+`}`); err != nil || !cfg.Agent.GuestMemoryHeadroom.IsZero() {
		t.Errorf("unset headroom = %s, %v", cfg.Agent.GuestMemoryHeadroom.String(), err)
	}
	for _, bad := range []string{"lots", "-512Mi"} {
		if _, err := load(t, `{"sandboxGuestMemoryHeadroom": "`+bad+`"}`); err == nil {
			t.Errorf("headroom %q was accepted", bad)
		}
	}
}

// D104: read-only steps can have their own memory limit; unset, they keep the coder's.
func TestLoadConfigFileReviewerMemory(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"agent": {"cpu": "2", "memory": "4Gi", "reviewerMemory": "2Gi"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agent.ReviewerMemory.String(); got != "2Gi" {
		t.Errorf("reviewer memory = %s, want 2Gi", got)
	}
	if cfg, err := load(t, `{"agent": {"cpu": "2", "memory": "4Gi"}}`); err != nil || !cfg.Agent.ReviewerMemory.IsZero() {
		t.Errorf("unset reviewer memory = %s, %v", cfg.Agent.ReviewerMemory.String(), err)
	}
	for _, bad := range []string{"lots", "0", "-1Gi"} {
		if _, err := load(t, `{"agent": {"cpu": "2", "memory": "4Gi", "reviewerMemory": "`+bad+`"}}`); err == nil {
			t.Errorf("reviewer memory %q was accepted", bad)
		}
	}
}

// M20, D249: a Verify session's pod has its own memory limit and CPU request;
// unset, it takes the coder's.
func TestLoadConfigFileVerifierSizing(t *testing.T) {
	load := func(t *testing.T, body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "cpuRequest": "500m", "verifierMemory": "4Gi", "verifierCPURequest": "750m"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agent.VerifierMemory.String(); got != "4Gi" {
		t.Errorf("verifier memory = %s, want 4Gi", got)
	}
	if got := cfg.Agent.VerifierCPURequest.String(); got != "750m" {
		t.Errorf("verifier cpu request = %s, want 750m", got)
	}
	cfg, err = load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "cpuRequest": "500m"}}`)
	if err != nil || !cfg.Agent.VerifierMemory.IsZero() || cfg.Agent.VerifierCPURequest.String() != "500m" {
		t.Errorf("unset verifier sizing = %s, %s, %v; want no memory and the coder's request", cfg.Agent.VerifierMemory.String(), cfg.Agent.VerifierCPURequest.String(), err)
	}
	for _, bad := range []string{"lots", "0", "-1Gi"} {
		if _, err := load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "verifierMemory": "`+bad+`"}}`); err == nil {
			t.Errorf("verifier memory %q was accepted", bad)
		}
	}
	if _, err := load(t, `{"agent": {"cpu": "2", "memory": "3Gi", "verifierCPURequest": "2500m"}}`); err == nil {
		t.Error("a verifier cpu request above the limit was accepted")
	}
}

// M20, D216, D245: objectStore is validated when the file loads and keeps the
// keys the environment already put on the config.
func TestLoadConfigFileObjectStore(t *testing.T) {
	load := func(body string) (Config, error) {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		cfg.ObjectStore.AccessKey, cfg.ObjectStore.SecretKey = "ak", "sk"
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(`{"objectStore": {"kind": "s3", "endpoint": "https://s3.fr-par.scw.cloud", "region": "fr-par", "bucket": "frankie-evidence-xmischu", "pathStyle": true}}`)
	o := cfg.ObjectStore
	if err != nil || o.Kind != "s3" || o.Endpoint != "https://s3.fr-par.scw.cloud" || o.Region != "fr-par" || o.Bucket != "frankie-evidence-xmischu" || !o.PathStyle ||
		o.AccessKey != "ak" || o.SecretKey != "sk" {
		t.Errorf("s3 = %+v, %v", o, err)
	}
	cfg, err = load(`{"objectStore": {"kind": "fs", "dir": "/var/lib/frankie/objects"}}`)
	if err != nil || cfg.ObjectStore.Kind != "fs" || cfg.ObjectStore.Dir != "/var/lib/frankie/objects" {
		t.Errorf("fs = %+v, %v", cfg.ObjectStore, err)
	}
	for _, body := range []string{`{}`, `{"objectStore": {"kind": "none"}}`} {
		if cfg, err = load(body); err != nil || (cfg.ObjectStore.Kind != "" && cfg.ObjectStore.Kind != "none") {
			t.Errorf("%s: %+v, %v; want no store", body, cfg.ObjectStore, err)
		}
	}
	for _, body := range []string{
		`{"objectStore": {"kind": "gcs"}}`,
		`{"objectStore": {"kind": "fs"}}`,
		`{"objectStore": {"kind": "s3", "region": "fr-par", "bucket": "frankie-evidence-xmischu"}}`,
	} {
		if _, err := load(body); err == nil {
			t.Errorf("%s: accepted", body)
		}
	}
}

// M20.1 (D263): previews.domain and previews.listen are validated at load.
func TestLoadConfigFilePreviews_M20_1(t *testing.T) {
	load := func(body string) (Config, error) {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	if cfg, err := load(`{}`); err != nil || cfg.PreviewsDomain != "" || cfg.PreviewsListen != "" {
		t.Errorf("default: %+v, %v", cfg, err)
	}
	cfg, err := load(`{"previews":{"domain":"XMischu.org","listen":":9000"}}`)
	if err != nil || cfg.PreviewsDomain != "xmischu.org" || cfg.PreviewsListen != ":9000" {
		t.Errorf("configured: %+v, %v", cfg, err)
	}
	// The Helm values' other keys under previews (maxConcurrent) are not the control plane's.
	if _, err := load(`{"previews":{"maxConcurrent":2}}`); err != nil {
		t.Errorf("unrelated key: %v", err)
	}
	for _, body := range []string{`{"previews":{"domain":"https://x.org"}}`, `{"previews":{"domain":"x.org","listen":"nope"}}`} {
		if _, err := load(body); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
}

// M20.1 (D263): previews.upstreams is validated at load; an empty list is valid
// and allows no upstream.
func TestLoadConfigFilePreviewUpstreams_M20_1(t *testing.T) {
	load := func(body string) (Config, error) {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	if cfg, err := load(`{"previews":{"domain":"x.org"}}`); err != nil || len(cfg.PreviewsUpstreams) != 0 {
		t.Errorf("default: %+v, %v", cfg.PreviewsUpstreams, err)
	}
	cfg, err := load(`{"previews":{"upstreams":["Goodreads-Previews.stages.svc.cluster.local","*.frankie-pr-*.svc.cluster.local"]}}`)
	if err != nil || len(cfg.PreviewsUpstreams) != 2 || cfg.PreviewsUpstreams[0] != "goodreads-previews.stages.svc.cluster.local" {
		t.Errorf("configured: %v, %v", cfg.PreviewsUpstreams, err)
	}
	for _, body := range []string{
		`{"previews":{"upstreams":["http://x.svc"]}}`, `{"previews":{"upstreams":[""]}}`,
		`{"previews":{"upstreams":["x.svc:80"]}}`, `{"previews":{"upstreams":["x/y"]}}`,
	} {
		if _, err := load(body); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
}

// M21, D276: podMax caps the pod sizes a project sets; unset, it is the agent's
// limits, and a bad quantity is refused when the file loads.
func TestLoadConfigFilePodMax_M21(t *testing.T) {
	load := func(body string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		return cfg, LoadConfigFile(path, &cfg)
	}
	cfg, err := load(`{"agent": {"cpu": "2", "memory": "3Gi"}, "podMax": {"cpu": "4", "memory": "6Gi"}}`)
	if err != nil || cfg.PodMax.CPU.String() != "4" || cfg.PodMax.Memory.String() != "6Gi" {
		t.Fatalf("podMax = %s, %s, %v; want 4 and 6Gi", cfg.PodMax.CPU.String(), cfg.PodMax.Memory.String(), err)
	}
	cfg, err = load(`{"agent": {"cpu": "2", "memory": "3Gi"}, "podMax": {"memory": "6Gi"}}`)
	if err != nil || cfg.PodMax.CPU.String() != "2" || cfg.PodMax.Memory.String() != "6Gi" {
		t.Errorf("podMax with a memory only = %s, %s, %v; want the agent's cpu", cfg.PodMax.CPU.String(), cfg.PodMax.Memory.String(), err)
	}
	cfg, err = load(`{"agent": {"cpu": "2", "memory": "3Gi"}}`)
	if err != nil || cfg.PodMax.CPU.String() != "2" || cfg.PodMax.Memory.String() != "3Gi" {
		t.Errorf("unset podMax = %s, %s, %v; want the agent's limits", cfg.PodMax.CPU.String(), cfg.PodMax.Memory.String(), err)
	}
	for _, bad := range []string{`{"cpu": "many"}`, `{"memory": "0"}`, `{"memory": "-1Gi"}`} {
		if _, err := load(`{"agent": {"cpu": "2", "memory": "3Gi"}, "podMax": ` + bad + `}`); err == nil {
			t.Errorf("podMax %s was accepted", bad)
		}
	}
}
