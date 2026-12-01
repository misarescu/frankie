// Package modelcatalog finds out what a model provider offers and what it
// costs (D170): the models its own API lists, the context windows and
// reasoning efforts each supports, and a price per million tokens from a
// catalog. A person picks from this and never types a price.
package modelcatalog

import (
	"fmt"
	"slices"
	"strings"
)

// Price sources, as stored with a model's prices.
const (
	// SourceLiteLLM is the cost map of the pinned LiteLLM gateway, the table its
	// own spend accounting uses.
	SourceLiteLLM = "litellm"
	// SourceOpenRouter is OpenRouter's public model list.
	SourceOpenRouter = "openrouter"
)

// Model is a model a provider offers, as discovery returns it.
type Model struct {
	ID          string `json:"id"` // the id the provider knows it by
	DisplayName string `json:"display_name"`
	// ContextWindows are the windows a variant may ask for, ascending; the
	// first is the default unless DefaultContextWindow says otherwise.
	ContextWindows       []int `json:"context_windows"`
	DefaultContextWindow int   `json:"default_context_window"`
	// ReasoningEfforts are the levels the model accepts, weakest first; empty
	// for a model that does not reason.
	ReasoningEfforts []string `json:"reasoning_efforts"`
	// Prices are USD per million tokens at the default window; nil when no
	// catalog knows the model.
	InputUSDPerMTok  *float64 `json:"input_usd_per_mtok"`
	OutputUSDPerMTok *float64 `json:"output_usd_per_mtok"`
	PriceSource      string   `json:"price_source"`
}

// Price is what a model costs per million tokens, and which catalog said so.
type Price struct {
	InputUSDPerMTok, OutputUSDPerMTok float64
	Source                            string
}

// Entry is what one catalog knows about a model.
type Entry struct {
	InputUSDPerMTok, OutputUSDPerMTok float64
	// Above200k are the prices past 200k tokens of context, where a catalog has
	// them (Anthropic and Gemini charge more for long prompts); nil otherwise.
	InputAbove200k, OutputAbove200k *float64
	// MaxInputTokens is the model's largest context window; 0 when unknown.
	MaxInputTokens int
	// Reasoning says the model thinks; Efforts are its levels when the catalog
	// lists them, else DefaultEfforts applies.
	Reasoning bool
	Efforts   []string
	Source    string
}

// effortOrder is every level a catalog or provider names, weakest first.
var effortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// DefaultEfforts are the levels a reasoning model offers when its catalog does
// not list them.
var DefaultEfforts = []string{"low", "medium", "high"}

// SortEfforts orders levels weakest first and drops duplicates and levels this
// package does not know, which a harness could not be sure to pass on.
func SortEfforts(levels []string) []string {
	var out []string
	for _, l := range effortOrder {
		if slices.Contains(levels, l) {
			out = append(out, l)
		}
	}
	return out
}

// ValidEffort reports whether level is one a variant may name; "" is the
// model's default.
func ValidEffort(level string) bool { return level == "" || slices.Contains(effortOrder, level) }

// EffortLabel is a level as a person reads it.
func EffortLabel(level string) string {
	switch level {
	case "":
		return "Default"
	case "xhigh":
		return "Extra high"
	case "none":
		return "No reasoning"
	}
	return strings.ToUpper(level[:1]) + level[1:]
}

// ContextLabel is a context window as a person reads it: "200K", "1M".
func ContextLabel(tokens int) string {
	switch {
	case tokens >= 1_000_000 && tokens%1_000_000 == 0:
		return fmt.Sprintf("%dM", tokens/1_000_000)
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1000:
		return fmt.Sprintf("%dK", tokens/1000)
	}
	return fmt.Sprintf("%d", tokens)
}

// VariantID is the id a variant is served under: the upstream id, then the
// effort and the window when they are set, so `claude-sonnet-4-5` asking for
// high effort and 1M tokens is `claude-sonnet-4-5-high-1m`. With neither set
// it is the upstream id itself, which is what every model from before variants
// is.
func VariantID(upstream, effort string, contextWindow int) string {
	id := upstream
	if effort != "" {
		id += "-" + effort
	}
	if contextWindow > 0 {
		id += "-" + strings.ToLower(ContextLabel(contextWindow))
	}
	return id
}

// VariantLabel is how a picker names a variant: "Claude Sonnet 4.5 - High, 1M".
func VariantLabel(displayName, upstream, effort string, contextWindow int) string {
	label := displayName
	if label == "" {
		label = upstream
	}
	var parts []string
	if effort != "" {
		parts = append(parts, EffortLabel(effort))
	}
	if contextWindow > 0 {
		parts = append(parts, ContextLabel(contextWindow))
	}
	if len(parts) == 0 {
		return label
	}
	return label + " - " + strings.Join(parts, ", ")
}

// efforts is the list a model offers given what its catalog entry says.
func (e Entry) efforts() []string {
	if levels := SortEfforts(e.Efforts); len(levels) > 0 {
		return levels
	}
	if e.Reasoning {
		return slices.Clone(DefaultEfforts)
	}
	return nil
}

// priceAt is the entry's price for a request of the given context window: past
// 200k tokens the long-prompt price applies where the catalog has one, so a
// variant that asks for a 1M window is budgeted at what its long prompts cost.
func (e Entry) priceAt(contextWindow int) (in, out float64) {
	in, out = e.InputUSDPerMTok, e.OutputUSDPerMTok
	if contextWindow > 200_000 {
		if e.InputAbove200k != nil {
			in = *e.InputAbove200k
		}
		if e.OutputAbove200k != nil {
			out = *e.OutputAbove200k
		}
	}
	return in, out
}
