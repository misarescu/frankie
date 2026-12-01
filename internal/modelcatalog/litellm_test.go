package modelcatalog

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// costMap is a slice of LiteLLM's cost map in its real shape (per-token USD).
const costMap = `{
  "sample_spec": {"mode": "chat"},
  "claude-sonnet-4-5": {"input_cost_per_token": 3e-06, "output_cost_per_token": 1.5e-05, "max_input_tokens": 1000000,
    "input_cost_per_token_above_200k_tokens": 6e-06, "output_cost_per_token_above_200k_tokens": 2.25e-05,
    "mode": "chat", "supports_reasoning": true},
  "gpt-5.2": {"input_cost_per_token": 1.75e-06, "output_cost_per_token": 1.4e-05, "max_input_tokens": 272000, "mode": "chat",
    "supports_reasoning": true, "supports_none_reasoning_effort": true, "supports_xhigh_reasoning_effort": true},
  "gemini/gemini-2.5-pro": {"input_cost_per_token": 1.25e-06, "output_cost_per_token": 1e-05, "max_input_tokens": 1048576, "mode": "chat", "supports_reasoning": true},
  "text-embedding-3-small": {"input_cost_per_token": 2e-08, "mode": "embedding"},
  "gpt-4o": {"input_cost_per_token": 2.5e-06, "output_cost_per_token": 1e-05, "max_input_tokens": 128000, "mode": "chat"},
  "gpt-no-output": {"input_cost_per_token": 2.5e-06, "mode": "chat"}
}`

func fetchCostMap(body string, calls *int) CostMapFunc {
	return func(context.Context) ([]byte, error) {
		*calls++
		return []byte(body), nil
	}
}

func TestLiteLLMLooksModelsUp(t *testing.T) { // M14, D170
	var calls int
	l := &LiteLLM{Fetch: fetchCostMap(costMap, &calls)}
	ctx := t.Context()

	e, ok, err := l.Lookup(ctx, "anthropic", "claude-sonnet-4-5-20250929") // a dated id finds the undated entry
	if err != nil || !ok {
		t.Fatalf("dated id: %v, %v", ok, err)
	}
	if e.InputUSDPerMTok != 3 || e.OutputUSDPerMTok != 15 || *e.InputAbove200k != 6 || *e.OutputAbove200k != 22.5 || e.MaxInputTokens != 1_000_000 || !e.Reasoning || e.Source != SourceLiteLLM {
		t.Errorf("entry = %+v", e)
	}
	if got := e.efforts(); !slices.Equal(got, []string{"low", "medium", "high"}) {
		t.Errorf("efforts = %v", got)
	}

	e, ok, _ = l.Lookup(ctx, "openai", "gpt-5.2")
	if !ok || !slices.Equal(e.efforts(), []string{"none", "low", "medium", "high", "xhigh"}) {
		t.Errorf("gpt-5.2 = %+v, %v; efforts follow the capability flags", e, ok)
	}
	if e, ok, _ = l.Lookup(ctx, "gemini", "gemini-2.5-pro"); !ok || e.MaxInputTokens != 1_048_576 { // keyed by provider/id
		t.Errorf("gemini = %+v, %v", e, ok)
	}
	if e, ok, _ = l.Lookup(ctx, "openai", "gpt-4o"); !ok || e.Reasoning || e.efforts() != nil {
		t.Errorf("a model that does not reason = %+v, %v", e, ok)
	}
	for _, id := range []string{"nope", "text-embedding-3-small", "gpt-no-output"} {
		if _, ok, err := l.Lookup(ctx, "openai", id); ok || err != nil {
			t.Errorf("Lookup(%q) = %v, %v; want not found (unknown, not a chat model, or without a full price)", id, ok, err)
		}
	}
	if calls != 1 {
		t.Errorf("the map was fetched %d times for a run of lookups", calls)
	}
}

func TestLiteLLMRefetchesWhenStaleAndKeepsTheOldMapOnFailure(t *testing.T) { // M14, D170
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var calls int
	fail := false
	l := &LiteLLM{TTL: time.Hour, now: func() time.Time { return now }, Fetch: func(context.Context) ([]byte, error) {
		calls++
		if fail {
			return nil, errors.New("gateway down")
		}
		return []byte(costMap), nil
	}}
	ctx := t.Context()
	if _, ok, _ := l.Lookup(ctx, "openai", "gpt-4o"); !ok || calls != 1 {
		t.Fatalf("first lookup: %v, %d fetches", ok, calls)
	}
	now = now.Add(30 * time.Minute)
	_, _, _ = l.Lookup(ctx, "openai", "gpt-4o")
	if calls != 1 {
		t.Errorf("a fresh map was fetched again")
	}
	now, fail = now.Add(2*time.Hour), true
	if _, ok, err := l.Lookup(ctx, "openai", "gpt-4o"); !ok || err != nil || calls != 2 {
		t.Errorf("stale map with the gateway down: %v, %v, %d fetches; want the old map used", ok, err, calls)
	}

	empty := &LiteLLM{Fetch: func(context.Context) ([]byte, error) { return nil, errors.New("gateway down") }}
	if _, ok, err := empty.Lookup(ctx, "openai", "gpt-4o"); ok || err == nil {
		t.Errorf("no map at all: %v, %v; want the error", ok, err)
	}
	if _, _, err := (&LiteLLM{}).Lookup(ctx, "openai", "gpt-4o"); err == nil {
		t.Error("a LiteLLM source without a gateway answered")
	}
	bad := &LiteLLM{Fetch: func(context.Context) ([]byte, error) { return []byte("<html>"), nil }}
	if _, _, err := bad.Lookup(ctx, "openai", "gpt-4o"); err == nil {
		t.Error("a map that is not JSON was accepted")
	}
}
