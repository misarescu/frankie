package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// CostMapFunc fetches LiteLLM's cost map: the JSON object of model name to its
// prices and capabilities that the gateway bills spend with
// (GET /public/litellm_model_cost_map on the gateway, D170).
type CostMapFunc func(ctx context.Context) ([]byte, error)

// LiteLLM is the cost map of the gateway as a catalog. Its prices are the ones
// the gateway's own spend accounting falls back on, so a budget and a price
// shown to a person agree.
type LiteLLM struct {
	Fetch CostMapFunc
	// TTL is how long a fetched map is used; 6 hours by default.
	TTL time.Duration

	now func() time.Time
	mu  sync.Mutex
	at  time.Time
	raw map[string]json.RawMessage
}

// costEntry is the part of a cost map entry that matters here.
type costEntry struct {
	InputCost      *float64 `json:"input_cost_per_token"`
	OutputCost     *float64 `json:"output_cost_per_token"`
	InputAbove200  *float64 `json:"input_cost_per_token_above_200k_tokens"`
	OutputAbove200 *float64 `json:"output_cost_per_token_above_200k_tokens"`
	MaxInput       int      `json:"max_input_tokens"`
	Mode           string   `json:"mode"`
	Reasoning      bool     `json:"supports_reasoning"`
	None           bool     `json:"supports_none_reasoning_effort"`
	Minimal        bool     `json:"supports_minimal_reasoning_effort"`
	XHigh          bool     `json:"supports_xhigh_reasoning_effort"`
	Max            bool     `json:"supports_max_reasoning_effort"`
	Levels         []string `json:"reasoning_effort_levels"`
}

func perMTok(v *float64) *float64 {
	if v == nil {
		return nil
	}
	x := *v * 1e6
	return &x
}

// load returns the cost map, fetching it when the held one is stale. A failed
// fetch falls back to a stale map: an old price is better than none.
func (l *LiteLLM) load(ctx context.Context) (map[string]json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	ttl := l.TTL
	if ttl == 0 {
		ttl = 6 * time.Hour
	}
	if l.raw != nil && now().Sub(l.at) < ttl {
		return l.raw, nil
	}
	if l.Fetch == nil {
		return nil, fmt.Errorf("modelcatalog: the gateway's cost map is not available")
	}
	body, err := l.Fetch(ctx)
	if err == nil {
		var raw map[string]json.RawMessage
		if err = json.Unmarshal(body, &raw); err == nil {
			l.raw, l.at = raw, now()
			return l.raw, nil
		}
		err = fmt.Errorf("modelcatalog: read the gateway's cost map: %w", err)
	}
	if l.raw != nil {
		return l.raw, nil
	}
	return nil, err
}

var datedSuffix = regexp.MustCompile(`-\d{8}$`)

// candidates are the keys a model may have in the cost map, most specific
// first: LiteLLM names a model by its provider and id or by its id alone.
func candidates(kind, id string) []string {
	out := []string{kind + "/" + id, id}
	if base := datedSuffix.ReplaceAllString(id, ""); base != id {
		out = append(out, kind+"/"+base, base)
	}
	return out
}

// Lookup finds the model in the cost map. A model that is not there, or is
// there without prices, is not found; only a map that cannot be read is an
// error.
func (l *LiteLLM) Lookup(ctx context.Context, kind, id string) (Entry, bool, error) {
	raw, err := l.load(ctx)
	if err != nil {
		return Entry{}, false, err
	}
	for _, key := range candidates(kind, id) {
		msg, ok := raw[key]
		if !ok {
			continue
		}
		var c costEntry
		if json.Unmarshal(msg, &c) != nil || c.InputCost == nil || c.OutputCost == nil {
			continue
		}
		if c.Mode != "" && c.Mode != "chat" && c.Mode != "responses" {
			continue
		}
		e := Entry{InputUSDPerMTok: *perMTok(c.InputCost), OutputUSDPerMTok: *perMTok(c.OutputCost),
			InputAbove200k: perMTok(c.InputAbove200), OutputAbove200k: perMTok(c.OutputAbove200),
			MaxInputTokens: c.MaxInput, Reasoning: c.Reasoning || len(c.Levels) > 0, Source: SourceLiteLLM}
		e.Efforts = c.Levels
		if c.Reasoning && len(e.Efforts) == 0 {
			e.Efforts = append([]string{"low", "medium", "high"}, flagged(c)...)
		}
		return e, true, nil
	}
	return Entry{}, false, nil
}

// flagged are the extra levels the cost map's capability flags name.
func flagged(c costEntry) []string {
	var out []string
	for level, on := range map[string]bool{"none": c.None, "minimal": c.Minimal, "xhigh": c.XHigh, "max": c.Max} {
		if on {
			out = append(out, level)
		}
	}
	return out
}

// normalize makes ids comparable across catalogs: Anthropic writes
// claude-sonnet-4-5 where OpenRouter writes claude-sonnet-4.5.
func normalize(id string) string {
	id = strings.ToLower(strings.TrimPrefix(id, "models/"))
	id = datedSuffix.ReplaceAllString(id, "")
	return strings.ReplaceAll(id, ".", "-")
}
