package config

import (
	"strings"
	"testing"
)

var testProviders = Providers{
	{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-opus-5-5"}},
	{Name: "openrouter", Kind: "openrouter", Models: []string{"openai/gpt-5.6-terra", "moonshotai/kimi-k2.7-code"}},
}

func TestProvidersValidate(t *testing.T) {
	if err := testProviders.Validate(); err != nil {
		t.Fatalf("valid providers: %v", err)
	}
	if err := (Providers{}).Validate(); err != nil {
		t.Fatalf("no providers: %v", err)
	}
	tests := []struct {
		name string
		ps   Providers
		want string
	}{
		{"unknown provider", Providers{{Name: "acme", Kind: "acme", Models: []string{"fast"}}}, `unknown provider "acme"`},
		{"provider twice", Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"a"}}, {Name: "anthropic", Kind: "anthropic", Models: []string{"b"}}}, `"anthropic" listed twice`},
		{"no models", Providers{{Name: "anthropic"}}, "at least one model"},
		{"bad model id", Providers{{Name: "openrouter", Kind: "openrouter", Models: []string{"openai/"}}}, `"openai/" is not a model id`},
		{"model id with a space", Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude sonnet"}}}, "is not a model id"},
		{"same id from two providers", Providers{{Name: "openai", Kind: "openai", Models: []string{"gpt-x"}}, {Name: "openrouter", Kind: "openrouter", Models: []string{"gpt-x"}}}, `model "gpt-x" is also served by openai`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.ps.Validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestProvidersServes(t *testing.T) {
	tests := []struct {
		ref  string
		want bool
	}{
		{"anthropic/claude-sonnet-5-5", true},
		{"openrouter/openai/gpt-5.6-terra", true},
		{"anthropic/claude-haiku-5-5", false},     // not listed
		{"openai/gpt-5.6-terra", false},           // provider not configured
		{"openrouter/claude-sonnet-5-5", false},   // another provider's model
		{"claude-sonnet-5-5", false},              // no provider
		{"anthropic/openai/gpt-5.6-terra", false}, // id under the wrong provider
		{"openrouter/moonshotai/kimi-k2.7-code", true},
	}
	for _, tt := range tests {
		if got := testProviders.Serves(tt.ref); got != tt.want {
			t.Errorf("Serves(%q) = %v, want %v", tt.ref, got, tt.want)
		}
	}
}

// A 1M window on Anthropic needs a beta; no other window or provider does (D170).
func TestContextBetaAndBetaOf(t *testing.T) { // M14, D170
	for _, tt := range []struct {
		kind   string
		window int
		want   string
	}{
		{"anthropic", 1_000_000, "context-1m-2025-08-07"},
		{"anthropic", 200_001, "context-1m-2025-08-07"},
		{"anthropic", 200_000, ""},
		{"anthropic", 0, ""},
		{"openai", 1_000_000, ""},
		{"gemini", 2_000_000, ""},
	} {
		if got := ContextBeta(tt.kind, tt.window); got != tt.want {
			t.Errorf("ContextBeta(%q, %d) = %q, want %q", tt.kind, tt.window, got, tt.want)
		}
	}
	ps := Providers{
		{Name: "a", Kind: "anthropic", Models: []string{"sonnet-1m", "sonnet"}, Windows: map[string]int{"sonnet-1m": 1_000_000},
			Labels: map[string]string{"sonnet-1m": "Sonnet - 1M"}},
		{Name: "o", Kind: "openai", Models: []string{"gpt"}, Windows: map[string]int{"gpt": 1_000_000}},
	}
	if ps.BetaOf("sonnet-1m") == "" || ps.BetaOf("sonnet") != "" || ps.BetaOf("gpt") != "" || ps.BetaOf("gone") != "" {
		t.Errorf("BetaOf = %q %q %q %q", ps.BetaOf("sonnet-1m"), ps.BetaOf("sonnet"), ps.BetaOf("gpt"), ps.BetaOf("gone"))
	}
	if m := ps.Models(); m[0].Label != "Sonnet - 1M" || m[1].Label != "" {
		t.Errorf("Models labels = %q, %q", m[0].Label, m[1].Label)
	}
}

func TestGatewayModel(t *testing.T) {
	for ref, want := range map[string]string{
		"anthropic/claude-sonnet-5-5":     "claude-sonnet-5-5",
		"openrouter/openai/gpt-5.6-terra": "openai/gpt-5.6-terra",
		"claude-sonnet-5-5":               "claude-sonnet-5-5",
		"":                                "",
	} {
		if got := GatewayModel(ref); got != want {
			t.Errorf("GatewayModel(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestCheckModels(t *testing.T) {
	const head = "name: w\nversion: 1\nsteps:\n"
	roles := map[string]Role{
		"coder":         {Name: "coder", Version: 1},
		"code-reviewer": {Name: "code-reviewer", Version: 1, DefaultModel: "anthropic/claude-opus-5-5", OutputContract: ContractReviewVerdict},
		"pinned":        {Name: "pinned", Version: 1, DefaultModel: "anthropic/claude-haiku-5-5"},
		// A role may default to a provider the step's harness cannot use as
		// long as every step using it sets its own model; CheckModels sees
		// only what would run.
		"router": {Name: "router", Version: 1, DefaultModel: "openrouter/openai/gpt-5.6-terra"},
	}
	parse := func(t *testing.T, yaml string) Workflow {
		t.Helper()
		w, err := ParseWorkflow([]byte(head + yaml))
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	const defaultModel = "anthropic/claude-sonnet-5-5"

	t.Run("served models pass", func(t *testing.T) {
		w := parse(t, "  - id: a\n    agent: {role: coder}\n"+
			"  - id: b\n    agent: {role: coder, model: anthropic/claude-opus-5-5}\n"+
			"  - id: c\n    agent: {role: router, model: anthropic/claude-sonnet-5-5}\n"+
			"  - id: d\n    agent: {role: router, harness: opencode}\n"+
			"  - id: e\n    agent: {role: coder, harness: opencode, model: anthropic/claude-opus-5-5}\n"+
			"  - id: checks\n    gate: {type: command}\n"+
			"  - id: review\n    parallel: [{agent: {role: code-reviewer}}]\n    gate: {type: agent-verdict}\n")
		if err := CheckModels(w, roles, defaultModel, testProviders); err != nil {
			t.Fatal(err)
		}
	})
	tests := []struct {
		name, yaml, defaultModel, want string
	}{
		{"step model not served", "  - id: a\n    agent: {role: coder, model: anthropic/claude-haiku-5-5}\n", defaultModel,
			"steps[0].agent: model anthropic/claude-haiku-5-5 is not served by this platform's providers (anthropic: claude-sonnet-5-5, claude-opus-5-5; openrouter: "},
		{"role default not served", "  - id: a\n    agent: {role: pinned}\n", defaultModel,
			"steps[0].agent: role pinned default model anthropic/claude-haiku-5-5 is not served"},
		{"platform default not served", "  - id: a\n    agent: {role: coder}\n", "anthropic/claude-haiku-5-5",
			"steps[0].agent: platform default model anthropic/claude-haiku-5-5 is not served"},
		{"platform default the harness cannot use", "  - id: a\n    agent: {role: coder}\n", "openrouter/openai/gpt-5.6-terra",
			`platform default model: harness claude-code cannot use provider "openrouter"`},
		{"branch model not served", "  - id: checks\n    gate: {type: command}\n  - id: review\n    parallel: [{agent: {role: code-reviewer, model: anthropic/claude-3}}]\n    gate: {type: agent-verdict}\n", defaultModel,
			"steps[1].parallel[0].agent: model anthropic/claude-3 is not served"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := ParseWorkflow([]byte(head + tt.yaml))
			if err != nil {
				// A step model the harness cannot use is a parse error, tested in workflow_test.go.
				t.Fatal(err)
			}
			if err := CheckModels(w, roles, tt.defaultModel, testProviders); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("no providers configured", func(t *testing.T) {
		err := CheckModels(parse(t, "  - id: a\n    agent: {role: coder}\n"), roles, defaultModel, nil)
		if err == nil || !strings.Contains(err.Error(), "(none configured)") {
			t.Fatalf("err = %v", err)
		}
	})
}

// D166: a provider has a name apart from its kind, so two Anthropic accounts
// can coexist; a model ref names the kind and model ids stay unique.
func TestProvidersKindAndName(t *testing.T) {
	ps := Providers{
		{Name: "anthropic-work", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}},
		{Name: "anthropic-home", Kind: "anthropic", Models: []string{"claude-opus-5-5"}},
		{Name: "google", Kind: "gemini", Models: []string{"gemini-3-pro"}},
	}
	if err := ps.Validate(); err != nil {
		t.Fatalf("two providers of one kind: %v", err)
	}
	if !ps.Serves("anthropic/claude-opus-5-5") || !ps.Serves("gemini/gemini-3-pro") || ps.Serves("gemini/claude-opus-5-5") {
		t.Errorf("Serves by kind is wrong")
	}
	if got := ps.GatewayAPIs()["gemini-3-pro"]; got != APIGemini {
		t.Errorf("gemini model API = %q, want %q", got, APIGemini)
	}
	want := []ServedModel{
		{Ref: "anthropic/claude-sonnet-5-5", Model: "claude-sonnet-5-5", Provider: "anthropic-work", Kind: "anthropic", API: APIAnthropic},
		{Ref: "anthropic/claude-opus-5-5", Model: "claude-opus-5-5", Provider: "anthropic-home", Kind: "anthropic", API: APIAnthropic},
		{Ref: "gemini/gemini-3-pro", Model: "gemini-3-pro", Provider: "google", Kind: "gemini", API: APIGemini},
	}
	got := ps.Models()
	if len(got) != len(want) {
		t.Fatalf("Models() = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Models()[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	for name, bad := range map[string]Providers{
		"same name twice": {{Name: "a", Kind: "anthropic", Models: []string{"x"}}, {Name: "a", Kind: "openai", Models: []string{"y"}}},
		"no name":         {{Kind: "anthropic", Models: []string{"x"}}},
		"unknown kind":    {{Name: "a", Kind: "cohere", Models: []string{"x"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: Validate accepted it", name)
		}
	}
	// Only Antigravity speaks the Gemini API (D168), so Claude Code is refused.
	if err := harnessCanUse("claude-code", "gemini/gemini-3-pro"); err == nil || !strings.Contains(err.Error(), "cannot use provider") {
		t.Errorf("harnessCanUse(claude-code, gemini) = %v, want a refusal", err)
	}
	if api, ok := ProviderAPI("gemini"); !ok || api != APIGemini {
		t.Errorf("ProviderAPI(gemini) = %q, %v", api, ok)
	}
}

// D168: Antigravity speaks only the Gemini API, which only the gemini
// provider serves; no other harness reaches that provider.
func TestGeminiProviderAndAntigravity(t *testing.T) {
	ps := Providers{{Name: "gemini", Kind: "gemini", Models: []string{"gemini-3.8-flash"}}, {Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}
	if err := ps.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := ps.GatewayAPIs()["gemini-3.8-flash"]; got != APIGemini {
		t.Errorf("gemini-3.8-flash is served with the %q API", got)
	}
	const head = "name: w\nversion: 1\nsteps:\n"
	ok, err := ParseWorkflow([]byte(head + "  - id: a\n    agent: {role: coder, harness: antigravity, model: gemini/gemini-3.8-flash}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckModels(ok, nil, "anthropic/claude-sonnet-5-5", ps); err != nil {
		t.Errorf("antigravity on gemini: %v", err)
	}
	for _, harness := range []string{"claude-code", "opencode", "pi"} {
		_, err := ParseWorkflow([]byte(head + "  - id: a\n    agent: {role: coder, harness: " + harness + ", model: gemini/gemini-3.8-flash}\n"))
		if err == nil || !strings.Contains(err.Error(), "cannot use provider \"gemini\"") {
			t.Errorf("%s on gemini: err = %v", harness, err)
		}
	}
}

// The model picker shows a catalog's price; a model without one has none.
func TestModelsCarryTheirPrice(t *testing.T) { // M14, D170
	ps := Providers{{Name: "a", Kind: "anthropic", Models: []string{"priced", "unpriced"}, Prices: map[string]Price{"priced": {Input: 3, Output: 15}}}}
	got := ps.Models()
	if got[0].InputUSDPerMTok == nil || *got[0].InputUSDPerMTok != 3 || *got[0].OutputUSDPerMTok != 15 {
		t.Errorf("priced = %+v", got[0])
	}
	if got[1].InputUSDPerMTok != nil || got[1].OutputUSDPerMTok != nil {
		t.Errorf("unpriced = %+v", got[1])
	}
}
