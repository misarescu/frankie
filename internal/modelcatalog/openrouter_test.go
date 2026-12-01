package modelcatalog

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// openRouterList is a slice of OpenRouter's public list in its real shape:
// USD per token as strings, "-1" for a router that has no price of its own.
const openRouterList = `{"data":[
 {"id":"anthropic/claude-sonnet-4.5","name":"Anthropic: Claude Sonnet 4.5","context_length":1000000,
  "pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":["tools","reasoning","include_reasoning"]},
 {"id":"openai/gpt-5.1","name":"OpenAI: GPT-5.1","context_length":400000,
  "pricing":{"prompt":"0.00000125","completion":"0.00001"},"supported_parameters":["tools","reasoning"]},
 {"id":"google/gemini-2.5-pro","name":"Google: Gemini 2.5 Pro","context_length":1048576,
  "pricing":{"prompt":"0.00000125","completion":"0.00001"},"supported_parameters":["tools"]},
 {"id":"openrouter/auto","name":"Auto Router","context_length":2000000,"pricing":{"prompt":"-1","completion":"-1"}}
]}`

func openRouterServer(t *testing.T, hits *atomic.Int32) *OpenRouter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		_, _ = w.Write([]byte(openRouterList))
	}))
	t.Cleanup(srv.Close)
	return &OpenRouter{BaseURL: srv.URL}
}

func TestOpenRouterPricesAnyProvidersModelsByVendorPrefix(t *testing.T) { // M14, D170
	var hits atomic.Int32
	o := openRouterServer(t, &hits)
	ctx := t.Context()

	// Anthropic spells it claude-sonnet-4-5, with a date; OpenRouter claude-sonnet-4.5.
	e, ok, err := o.Lookup(ctx, "anthropic", "claude-sonnet-4-5-20250929")
	if err != nil || !ok || e.InputUSDPerMTok != 3 || e.OutputUSDPerMTok != 15 || e.MaxInputTokens != 1_000_000 || !e.Reasoning || e.Source != SourceOpenRouter {
		t.Errorf("anthropic = %+v, %v, %v", e, ok, err)
	}
	if e, ok, _ = o.Lookup(ctx, "openai", "gpt-5.1"); !ok || e.InputUSDPerMTok != 1.25 || e.OutputUSDPerMTok != 10 {
		t.Errorf("openai = %+v, %v", e, ok)
	}
	if e, ok, _ = o.Lookup(ctx, "gemini", "gemini-2.5-pro"); !ok || e.Reasoning || e.InputUSDPerMTok != 1.25 {
		t.Errorf("gemini = %+v, %v", e, ok)
	}
	// An OpenRouter provider's ids are the list's own, vendor included.
	if e, ok, _ = o.Lookup(ctx, "openrouter", "openai/gpt-5.1"); !ok || e.OutputUSDPerMTok != 10 {
		t.Errorf("openrouter = %+v, %v", e, ok)
	}
	// A bare id is not an OpenRouter id, a vendor's id is not another vendor's,
	// and a model with no price is not priced.
	for kind, id := range map[string]string{"openrouter": "gpt-5.1", "openai": "claude-sonnet-4-5", "anthropic": "gpt-5.1"} {
		if _, ok, _ := o.Lookup(ctx, kind, id); ok {
			t.Errorf("Lookup(%q, %q) found a model it should not", kind, id)
		}
	}
	if _, ok, _ := o.Lookup(ctx, "openrouter", "openrouter/auto"); ok {
		t.Error("a router priced at -1 was priced")
	}
	if hits.Load() != 1 {
		t.Errorf("the list was fetched %d times for a run of lookups", hits.Load())
	}
}

func TestOpenRouterKeepsItsListWhenARefetchFails(t *testing.T) { // M14, D170
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(openRouterList))
	}))
	defer srv.Close()
	o := &OpenRouter{BaseURL: srv.URL, TTL: 1} // everything is stale at once
	if _, ok, _ := o.Lookup(t.Context(), "openai", "gpt-5.1"); !ok {
		t.Fatal("first lookup failed")
	}
	down.Store(true)
	if _, ok, err := o.Lookup(t.Context(), "openai", "gpt-5.1"); !ok || err != nil {
		t.Errorf("with OpenRouter down: %v, %v; want the old list", ok, err)
	}
	cold := &OpenRouter{BaseURL: srv.URL}
	if _, _, err := cold.Lookup(t.Context(), "openai", "gpt-5.1"); err == nil {
		t.Error("no list and no OpenRouter answered without an error")
	}
}

// An error names the host and the answer, never the headers that hold the key.
func TestGetJSONErrorsCarryNoKey(t *testing.T) { // M14, D170
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid key\nplease   retry", http.StatusUnauthorized)
	}))
	defer srv.Close()
	var out map[string]any
	err := getJSON(t.Context(), http.DefaultClient, srv.URL+"/v1/models", map[string]string{"x-api-key": "sk-secret-123"}, &out)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 401 || !se.Rejected() || strings.Contains(err.Error(), "sk-secret") || !strings.Contains(err.Error(), "invalid key please retry") {
		t.Errorf("error = %v", err)
	}
	if err := getJSON(t.Context(), http.DefaultClient, "http://127.0.0.1:1/x", map[string]string{"x-api-key": "sk-secret-123"}, &out); err == nil || strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("unreachable host error = %v", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer bad.Close()
	if err := getJSON(t.Context(), http.DefaultClient, bad.URL, nil, &out); err == nil || !strings.Contains(err.Error(), "did not answer with a model list") {
		t.Errorf("non-JSON answer error = %v", err)
	}
}
