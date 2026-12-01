package modelcatalog

import (
	"slices"
	"testing"
)

func TestVariantID(t *testing.T) { // M14, D170
	for _, tt := range []struct {
		upstream, effort string
		window           int
		want             string
	}{
		{"claude-sonnet-5-5", "", 0, "claude-sonnet-5-5"}, // a model from before variants keeps its id
		{"claude-sonnet-5-5", "high", 0, "claude-sonnet-5-5-high"},
		{"claude-sonnet-5-5", "", 1_000_000, "claude-sonnet-5-5-1m"},
		{"claude-sonnet-5-5", "xhigh", 1_000_000, "claude-sonnet-5-5-xhigh-1m"},
		{"gpt-5.6-terra", "medium", 400_000, "gpt-5.6-terra-medium-400k"},
		{"openai/gpt-5.6-terra", "low", 0, "openai/gpt-5.6-terra-low"},
	} {
		if got := VariantID(tt.upstream, tt.effort, tt.window); got != tt.want {
			t.Errorf("VariantID(%q, %q, %d) = %q, want %q", tt.upstream, tt.effort, tt.window, got, tt.want)
		}
	}
}

func TestVariantLabel(t *testing.T) { // M14, D170
	for _, tt := range []struct {
		name, upstream, effort string
		window                 int
		want                   string
	}{
		{"Claude Opus 5.5", "claude-opus-5-5", "medium", 0, "Claude Opus 5.5 - Medium"},
		{"Claude Opus 5.5", "claude-opus-5-5", "high", 1_000_000, "Claude Opus 5.5 - High, 1M"},
		{"Claude Opus 5.5", "claude-opus-5-5", "", 1_000_000, "Claude Opus 5.5 - 1M"},
		{"", "gpt-5.6-terra", "xhigh", 0, "gpt-5.6-terra - Extra high"},
		{"Gemini 4 Neon", "gemini-4-neon", "", 0, "Gemini 4 Neon"},
	} {
		if got := VariantLabel(tt.name, tt.upstream, tt.effort, tt.window); got != tt.want {
			t.Errorf("VariantLabel(%q, %q, %q, %d) = %q, want %q", tt.name, tt.upstream, tt.effort, tt.window, got, tt.want)
		}
	}
}

func TestContextLabel(t *testing.T) { // M14, D170
	for tokens, want := range map[int]string{200_000: "200K", 1_000_000: "1M", 1_048_576: "1.0M", 2_000_000: "2M", 128_000: "128K", 512: "512"} {
		if got := ContextLabel(tokens); got != want {
			t.Errorf("ContextLabel(%d) = %q, want %q", tokens, got, want)
		}
	}
}

func TestSortEffortsKeepsKnownLevelsWeakestFirst(t *testing.T) { // M14, D170
	got := SortEfforts([]string{"high", "low", "turbo", "low", "xhigh", "medium", "none"})
	if want := []string{"none", "low", "medium", "high", "xhigh"}; !slices.Equal(got, want) {
		t.Errorf("SortEfforts = %v, want %v", got, want)
	}
	if !ValidEffort("") || !ValidEffort("max") || ValidEffort("turbo") {
		t.Error("ValidEffort accepts the wrong levels")
	}
}

// Past 200K tokens the long-prompt price applies where a catalog has one, so a
// 1M variant is budgeted at what its long prompts cost.
func TestEntryPriceAtLongContext(t *testing.T) { // M14, D170
	hi, ho := 6.0, 22.5
	e := Entry{InputUSDPerMTok: 3, OutputUSDPerMTok: 15, InputAbove200k: &hi, OutputAbove200k: &ho}
	if in, out := e.priceAt(0); in != 3 || out != 15 {
		t.Errorf("default window = %v/%v", in, out)
	}
	if in, out := e.priceAt(200_000); in != 3 || out != 15 {
		t.Errorf("200K = %v/%v", in, out)
	}
	if in, out := e.priceAt(1_000_000); in != 6 || out != 22.5 {
		t.Errorf("1M = %v/%v", in, out)
	}
	flat := Entry{InputUSDPerMTok: 1, OutputUSDPerMTok: 2}
	if in, out := flat.priceAt(1_000_000); in != 1 || out != 2 {
		t.Errorf("flat 1M = %v/%v", in, out)
	}
}

func TestEntryEfforts(t *testing.T) { // M14, D170
	if got := (Entry{}).efforts(); got != nil {
		t.Errorf("a model that does not reason offers %v", got)
	}
	if got := (Entry{Reasoning: true}).efforts(); !slices.Equal(got, []string{"low", "medium", "high"}) {
		t.Errorf("a reasoning model offers %v", got)
	}
	if got := (Entry{Reasoning: true, Efforts: []string{"max", "low"}}).efforts(); !slices.Equal(got, []string{"low", "max"}) {
		t.Errorf("a model with listed levels offers %v", got)
	}
}
