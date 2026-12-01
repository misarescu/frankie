package config

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// API is the wire protocol a provider natively serves and a harness speaks to
// the LLM gateway (docs/spec/04).
type API string

// APIs.
const (
	APIAnthropic API = "anthropic" // Anthropic Messages
	APIOpenAI    API = "openai"    // OpenAI-compatible chat completions
	APIGemini    API = "gemini"    // Gemini generateContent (Antigravity, D168)
)

// providerAPIs are the provider kinds a model ref may name, by their LiteLLM
// provider name, and the API each natively serves. A harness may use a
// provider only if it speaks that API, so the gateway never translates.
var providerAPIs = map[string]API{
	"anthropic":  APIAnthropic,
	"openai":     APIOpenAI,
	"openrouter": APIOpenAI,
	"gemini":     APIGemini,
}

// ProviderKinds are the kinds of provider an administrator can add, sorted.
func ProviderKinds() []string { return knownProviders() }

// ProviderAPI is the API a provider kind serves; false for an unknown kind.
func ProviderAPI(kind string) (API, bool) {
	api, ok := providerAPIs[kind]
	return api, ok
}

// Provider is a provider profile (docs/spec/04, D166): a provider the
// platform's LLM gateway routes to, and the model ids it serves there. The
// credentials, base URL and limits live in Postgres and the gateway, never
// here. A model ref names the provider's Kind, which model ids make
// unambiguous because they are unique across providers (D48).
type Provider struct {
	Name   string   `json:"name"` // unique in the deployment
	Kind   string   `json:"kind"` // a key of providerAPIs
	Models []string `json:"models"`
	// Windows are the context windows variants ask for, by model id; a model
	// that asks for none is not in it (D170).
	Windows map[string]int `json:"windows,omitempty"`
	// Labels are what a picker calls each model, by model id.
	Labels map[string]string `json:"labels,omitempty"`
	// Prices are what a catalog charges per million tokens, by model id, for
	// the model picker; a model without one is not in it (D170).
	Prices map[string]Price `json:"prices,omitempty"`
}

// Price is a model's list price in US dollars per million tokens.
type Price struct {
	Input  float64 `json:"input_usd_per_mtok"`
	Output float64 `json:"output_usd_per_mtok"`
}

// ContextBeta is the Anthropic beta a context window past 200K tokens needs
// (D170); "" when the provider kind or the window needs none.
func ContextBeta(kind string, window int) string {
	if kind == "anthropic" && window > 200_000 {
		return "context-1m-2025-08-07"
	}
	return ""
}

// BetaOf is the beta header the model, as the gateway serves it, needs.
func (ps Providers) BetaOf(model string) string {
	for _, p := range ps {
		if slices.Contains(p.Models, model) {
			return ContextBeta(p.Kind, p.Windows[model])
		}
	}
	return ""
}

// Providers are the provider profiles of a deployment.
type Providers []Provider

// Validate checks every provider has a known kind and a unique name and serves
// at least one model, and that no model id is served twice: the gateway serves
// a model under its id without the provider, so ids must be unique across
// providers.
func (ps Providers) Validate() error {
	var errs []error
	seenProvider := map[string]bool{}
	seenModel := map[string]string{}
	for i, p := range ps {
		path := fmt.Sprintf("providers[%d]", i)
		if _, ok := providerAPIs[p.Kind]; !ok {
			errs = append(errs, fmt.Errorf("%s.kind: unknown provider %q (known: %s)", path, p.Kind, strings.Join(knownProviders(), ", ")))
		}
		if strings.TrimSpace(p.Name) == "" {
			errs = append(errs, fmt.Errorf("%s.name: a provider needs a name", path))
		} else if seenProvider[p.Name] {
			errs = append(errs, fmt.Errorf("%s.name: provider %q listed twice", path, p.Name))
		}
		seenProvider[p.Name] = true
		if len(p.Models) == 0 {
			errs = append(errs, fmt.Errorf("%s.models: a provider serves at least one model", path))
		}
		for j, m := range p.Models {
			if !modelRefRE.MatchString(p.Kind + "/" + m) {
				errs = append(errs, fmt.Errorf("%s.models[%d]: %q is not a model id", path, j, m))
			}
			if other, dup := seenModel[m]; dup {
				errs = append(errs, fmt.Errorf("%s.models[%d]: model %q is also served by %s", path, j, m, other))
			}
			seenModel[m] = p.Name
		}
	}
	return errors.Join(errs...)
}

// Serves reports whether a provider profile serves the model ref.
func (ps Providers) Serves(ref string) bool {
	kind, model, ok := strings.Cut(ref, "/")
	if !ok {
		return false
	}
	return slices.ContainsFunc(ps, func(p Provider) bool { return p.Kind == kind && slices.Contains(p.Models, model) })
}

// GatewayAPIs maps every served model, by the name the gateway serves it
// under, to the API its provider serves.
func (ps Providers) GatewayAPIs() map[string]API {
	out := map[string]API{}
	for _, p := range ps {
		for _, m := range p.Models {
			out[m] = providerAPIs[p.Kind]
		}
	}
	return out
}

// ValidModelRef reports whether ref is <kind>/<model id> of a known provider kind.
func ValidModelRef(ref string) bool {
	kind, _, _ := strings.Cut(ref, "/")
	_, known := providerAPIs[kind]
	return known && modelRefRE.MatchString(ref)
}

// ProviderSource yields the providers a run may use at the moment it starts.
// They come from Postgres (D166), so one added in the UI serves the next step.
type ProviderSource interface {
	Providers(ctx context.Context) (Providers, error)
}

// StaticProviders is a fixed set of providers, for tests.
type StaticProviders Providers

// Providers implements ProviderSource.
func (s StaticProviders) Providers(context.Context) (Providers, error) { return Providers(s), nil }

// ServedModel is one model a deployment serves.
type ServedModel struct {
	Ref string `json:"ref"` // <kind>/<model id>, what a workflow or role names
	// Label is how a picker names it, e.g. "Claude Sonnet 4.5 - High, 1M" (D170);
	// empty means Model.
	Label    string `json:"label,omitempty"`
	Model    string `json:"model"`    // the id the gateway serves it under
	Provider string `json:"provider"` // the serving provider's name
	Kind     string `json:"kind"`
	API      API    `json:"api"` // what the provider serves, so what a harness must speak
	// The model's list price per million tokens, when a catalog has one (D170).
	InputUSDPerMTok  *float64 `json:"input_usd_per_mtok,omitempty"`
	OutputUSDPerMTok *float64 `json:"output_usd_per_mtok,omitempty"`
}

// Models lists every served model, in provider then model order.
func (ps Providers) Models() []ServedModel {
	var out []ServedModel
	for _, p := range ps {
		for _, m := range p.Models {
			sm := ServedModel{Ref: p.Kind + "/" + m, Model: m, Label: p.Labels[m], Provider: p.Name, Kind: p.Kind, API: providerAPIs[p.Kind]}
			if price, ok := p.Prices[m]; ok {
				sm.InputUSDPerMTok, sm.OutputUSDPerMTok = &price.Input, &price.Output
			}
			out = append(out, sm)
		}
	}
	return out
}

// GatewayModel is the name the LLM gateway serves a model ref under: the ref
// without its provider ("openrouter/openai/gpt-5" is served as "openai/gpt-5").
// A name without a provider is returned unchanged.
func GatewayModel(ref string) string {
	_, name, found := strings.Cut(ref, "/")
	if !found {
		return ref
	}
	return name
}

// CheckModels checks a resolved workflow against the deployment's provider
// profiles (FR-WF-5): every agent step's model (the step's, else its role's
// default, else defaultModel) is served by a configured provider. Whether the
// harness can use the provider is checked when the definition is parsed.
func CheckModels(w Workflow, roles map[string]Role, defaultModel string, ps Providers) error {
	var errs []error
	check := func(path string, a Agent) {
		ref, from := a.Model, "model"
		if ref == "" {
			ref, from = roles[a.RoleName()].DefaultModel, "role "+a.RoleName()+" default model"
		}
		if ref == "" {
			ref, from = defaultModel, "platform default model"
		}
		if !ps.Serves(ref) {
			errs = append(errs, fmt.Errorf("%s.agent: %s %s is not served by this platform's providers (%s)", path, from, ref, ps.describe()))
			return
		}
		if err := harnessCanUse(a.harness(roles[a.RoleName()]), ref); err != nil {
			errs = append(errs, fmt.Errorf("%s.agent: %s: %w", path, from, err))
		}
	}
	for i, s := range w.Steps {
		path := fmt.Sprintf("steps[%d]", i)
		switch s.Kind() {
		case StepAgent:
			check(path, *s.Agent)
		case StepParallel:
			for j, b := range s.Parallel {
				check(fmt.Sprintf("%s.parallel[%d]", path, j), *b.Agent)
			}
		}
	}
	return errors.Join(errs...)
}

// harnessCanUse reports whether a harness speaks the API of a model ref's provider.
func harnessCanUse(harness, ref string) error {
	provider, _, _ := strings.Cut(ref, "/")
	api, ok := providerAPIs[provider]
	if !ok {
		return fmt.Errorf("unknown provider %q (known: %s)", provider, strings.Join(knownProviders(), ", "))
	}
	if h, ok := harnesses[harness]; ok && !slices.Contains(h.apis, api) {
		return fmt.Errorf("harness %s cannot use provider %q (it serves the %s API; the harness speaks %s)", harness, provider, api, joinAPIs(h.apis))
	}
	return nil
}

func (ps Providers) describe() string {
	if len(ps) == 0 {
		return "none configured"
	}
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = p.Kind + ": " + strings.Join(p.Models, ", ")
	}
	return strings.Join(parts, "; ")
}

func knownProviders() []string {
	names := make([]string, 0, len(providerAPIs))
	for n := range providerAPIs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func joinAPIs(apis []API) string {
	s := make([]string, len(apis))
	for i, a := range apis {
		s[i] = string(a)
	}
	return strings.Join(s, ", ")
}
