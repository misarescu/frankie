package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/misarescu/frankie/internal/modelcatalog"
)

// fakeCatalog prices every model but the ones whose id starts with "unpriced-",
// at double past 200K tokens, and lists the models it is given.
type fakeCatalog struct {
	mu          sync.Mutex
	models      []modelcatalog.Model
	discoverErr error
	gotKind     string
	gotBase     string
	gotKey      string
	down        bool
}

func (f *fakeCatalog) Discover(_ context.Context, kind, apiBase, key string) ([]modelcatalog.Model, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotKind, f.gotBase, f.gotKey = kind, apiBase, key
	return f.models, f.discoverErr
}

func (f *fakeCatalog) Describe(_ context.Context, _, id string) (modelcatalog.Model, bool, error) {
	if strings.HasPrefix(id, "unpriced-") {
		return modelcatalog.Model{}, false, nil
	}
	in, out := 1.0, 2.0
	return modelcatalog.Model{ID: id, DisplayName: id, InputUSDPerMTok: &in, OutputUSDPerMTok: &out, PriceSource: "litellm",
		ContextWindows: []int{200_000}, ReasoningEfforts: []string{"low", "high"}}, true, nil
}

func (f *fakeCatalog) Price(_ context.Context, _, id string, window int) (modelcatalog.Price, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return modelcatalog.Price{}, false, errors.New("the catalogs are unreachable")
	}
	if strings.HasPrefix(id, "unpriced-") {
		return modelcatalog.Price{}, false, nil
	}
	in, out := 1.0, 2.0
	if id == "claude-opus-5-5" {
		in, out = 5, 25
	}
	if window > 200_000 {
		in, out = in*2, out*2
	}
	return modelcatalog.Price{InputUSDPerMTok: in, OutputUSDPerMTok: out, Source: "litellm"}, true, nil
}

func decodeProvider(t *testing.T, body string) providerReply {
	t.Helper()
	var p providerReply
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return p
}

// A person picks an upstream model, an effort and a window; the id, the ref,
// the label and the prices are Frankie's, and a price in the request is ignored.
func TestProviderSaveWorksOutVariantsAndTheirPrices(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	p := e.create(`{"kind":"anthropic","name":"anthropic","api_key":"sk-ant-secret","models":[
		{"upstream_id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","reasoning_effort":"high","context_window":1000000,
		 "input_usd_per_mtok":0.01,"output_usd_per_mtok":0.01},
		{"upstream_id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","reasoning_effort":"low"},
		{"upstream_id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5"},
		{"id":"claude-opus-5-5"}]}`)
	if len(p.Models) != 4 {
		t.Fatalf("models = %+v", p.Models)
	}
	long, low, plain, legacy := p.Models[0], p.Models[1], p.Models[2], p.Models[3]
	if long.ID != "claude-sonnet-5-5-high-1m" || long.Ref != "anthropic/claude-sonnet-5-5-high-1m" || long.UpstreamID != "claude-sonnet-5-5" ||
		long.Label != "Claude Sonnet 5.5 - High, 1M" || *long.ContextWindow != 1_000_000 {
		t.Errorf("the 1M variant = %+v", long)
	}
	if *long.InputUSDPerMTok != 2 || *long.OutputUSDPerMTok != 4 || long.PriceSource != "litellm" || long.PriceFetchedAt == nil {
		t.Errorf("a price typed in the request was kept, or the long-context price missed: %+v", long)
	}
	if low.ID != "claude-sonnet-5-5-low" || low.Label != "Claude Sonnet 5.5 - Low" || *low.InputUSDPerMTok != 1 {
		t.Errorf("the low variant = %+v", low)
	}
	if plain.ID != "claude-sonnet-5-5" || plain.ReasoningEffort != "" || plain.ContextWindow != nil || plain.Label != "Claude Sonnet 5.5" {
		t.Errorf("the default variant = %+v", plain)
	}
	if legacy.ID != "claude-opus-5-5" || legacy.UpstreamID != "claude-opus-5-5" || *legacy.InputUSDPerMTok != 5 {
		t.Errorf("a model named by id alone = %+v", legacy)
	}
}

func TestProviderSaveRefusesAModelNoCatalogPrices(t *testing.T) { // M14, D170, invariant 1
	e := newProviderEnv(t, true)
	status, body := e.do(e.admin, http.MethodPost, "/api/providers", `{"kind":"openai","name":"o","api_key":"k","models":[{"upstream_id":"unpriced-x","reasoning_effort":"high"}]}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "no catalog has a price") || !strings.Contains(body, "unpriced-x") {
		t.Errorf("an unpriced model = %d %s, want 400 saying why", status, body)
	}
	if rows, _ := e.st.ListModelProviders(t.Context()); len(rows) != 0 {
		t.Errorf("a refused save left %d providers", len(rows))
	}

	e.catalog.down = true
	status, body = e.do(e.admin, http.MethodPost, "/api/providers", `{"kind":"openai","name":"o","api_key":"k","models":[{"id":"gpt-x"}]}`)
	if status != http.StatusBadGateway || !strings.Contains(body, "could not be read") {
		t.Errorf("catalogs down = %d %s, want 502", status, body)
	}
}

// A model a provider already serves keeps its price when the catalog cannot be
// read or no longer knows it, so editing a provider never takes a model away.
func TestProviderEditKeepsAStoredPriceTheCatalogLacks(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	cat := e.catalog
	p := e.create(`{"kind":"openai","name":"o","api_key":"k","models":[{"upstream_id":"gpt-x","reasoning_effort":"high"}]}`)
	before := p.Models[0]

	cat.mu.Lock()
	cat.down = true
	cat.mu.Unlock()
	status, body := e.do(e.admin, http.MethodPut, "/api/providers/"+p.ID.String(),
		`{"name":"renamed","models":[{"id":"gpt-x-high","upstream_id":"gpt-x","reasoning_effort":"high","rpm":10}]}`)
	if status != http.StatusOK {
		t.Fatalf("edit with the catalogs down = %d %s", status, body)
	}
	after := decodeProvider(t, body).Models[0]
	if *after.InputUSDPerMTok != *before.InputUSDPerMTok || after.PriceSource != before.PriceSource || *after.RPM != 10 {
		t.Errorf("after = %+v, before = %+v", after, before)
	}

	// A new variant is another model: with the catalogs down it has no price.
	status, body = e.do(e.admin, http.MethodPut, "/api/providers/"+p.ID.String(),
		`{"models":[{"upstream_id":"gpt-x","reasoning_effort":"low"}]}`)
	if status != http.StatusBadGateway {
		t.Errorf("a new variant with the catalogs down = %d %s, want 502", status, body)
	}
}

func TestDiscoverListsModelsWithTheRequestKey(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	in, out := 3.0, 15.0
	e.catalog.models = []modelcatalog.Model{{ID: "claude-sonnet-5-5", DisplayName: "Claude Sonnet 5.5", ContextWindows: []int{200_000, 1_000_000},
		DefaultContextWindow: 200_000, ReasoningEfforts: []string{"low", "medium", "high"}, InputUSDPerMTok: &in, OutputUSDPerMTok: &out, PriceSource: "litellm"}}

	status, body := e.do(e.admin, http.MethodPost, "/api/providers/discover", `{"kind":"anthropic","api_key":"sk-ant-typed","api_base":"https://example.test/"}`)
	if status != http.StatusOK {
		t.Fatalf("discover = %d %s", status, body)
	}
	var got struct {
		Models []modelcatalog.Model `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Models) != 1 || got.Models[0].ID != "claude-sonnet-5-5" ||
		got.Models[0].ContextWindows[1] != 1_000_000 || *got.Models[0].InputUSDPerMTok != 3 {
		t.Errorf("models = %+v, %v", got.Models, err)
	}
	if e.catalog.gotKey != "sk-ant-typed" || e.catalog.gotKind != "anthropic" || e.catalog.gotBase != "https://example.test" {
		t.Errorf("the catalog was asked with kind=%q base=%q key=%q", e.catalog.gotKind, e.catalog.gotBase, e.catalog.gotKey)
	}
	if strings.Contains(body, "sk-ant") || strings.Contains(e.logs.String(), "sk-ant") {
		t.Errorf("the key leaked: body %s log %s", body, e.logs.String())
	}

	for name, tc := range map[string]struct {
		tok, body string
		want      int
	}{
		"member":       {e.member, `{"kind":"anthropic","api_key":"k"}`, http.StatusForbidden},
		"viewer":       {e.viewer, `{"kind":"anthropic","api_key":"k"}`, http.StatusForbidden},
		"unknown kind": {e.admin, `{"kind":"cohere","api_key":"k"}`, http.StatusBadRequest},
		"no key":       {e.admin, `{"kind":"anthropic"}`, http.StatusBadRequest},
		"bad base":     {e.admin, `{"kind":"anthropic","api_key":"k","api_base":"ftp://x"}`, http.StatusBadRequest},
	} {
		if status, body := e.do(tc.tok, http.MethodPost, "/api/providers/discover", tc.body); status != tc.want {
			t.Errorf("%s: %d %s, want %d", name, status, body, tc.want)
		}
	}
}

// Editing a provider lists its models with the key it already holds; the key
// is opened here and goes to the provider, not back to the browser.
func TestDiscoverUsesTheStoredKeyOfAProvider(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	p := e.create(anthropicBody)
	status, body := e.do(e.admin, http.MethodPost, "/api/providers/discover", `{"provider_id":"`+p.ID.String()+`"}`)
	if status != http.StatusOK || e.catalog.gotKey != "sk-ant-super-secret" || e.catalog.gotKind != "anthropic" {
		t.Fatalf("discover = %d %s; asked with key %q kind %q", status, body, e.catalog.gotKey, e.catalog.gotKind)
	}
	if strings.Contains(body, "sk-ant") || strings.Contains(e.logs.String(), "sk-ant") {
		t.Errorf("the stored key leaked: %s", body)
	}
	if status, _ := e.do(e.admin, http.MethodPost, "/api/providers/discover", `{"provider_id":"00000000-0000-0000-0000-000000000000"}`); status != http.StatusNotFound {
		t.Errorf("an unknown provider = %d, want 404", status)
	}
}

func TestDiscoverExplainsWhyTheListFailed(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	e.catalog.discoverErr = &modelcatalog.StatusError{Host: "api.anthropic.com", Code: 401, Body: "invalid x-api-key"}
	status, body := e.do(e.admin, http.MethodPost, "/api/providers/discover", `{"kind":"anthropic","api_key":"sk-ant-typed"}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "rejected the API key") || strings.Contains(body, "sk-ant") {
		t.Errorf("a rejected key = %d %s", status, body)
	}
	e.catalog.discoverErr = errors.New("modelcatalog: reach api.anthropic.com: connection refused")
	status, body = e.do(e.admin, http.MethodPost, "/api/providers/discover", `{"kind":"anthropic","api_key":"sk-ant-typed"}`)
	if status != http.StatusBadGateway || !strings.Contains(body, "connection refused") {
		t.Errorf("an unreachable provider = %d %s", status, body)
	}
}

func TestLookupPricesACustomModelID(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	status, body := e.do(e.admin, http.MethodPost, "/api/providers/lookup", `{"kind":"openai","id":"gpt-custom"}`)
	if status != http.StatusOK || !strings.Contains(body, `"found":true`) || !strings.Contains(body, `"price_source":"litellm"`) {
		t.Errorf("a priced id = %d %s", status, body)
	}
	status, body = e.do(e.admin, http.MethodPost, "/api/providers/lookup", `{"kind":"openai","id":"unpriced-custom"}`)
	if status != http.StatusOK || !strings.Contains(body, `"found":false`) {
		t.Errorf("an unknown id = %d %s", status, body)
	}
	if status, _ := e.do(e.member, http.MethodPost, "/api/providers/lookup", `{"kind":"openai","id":"x"}`); status != http.StatusForbidden {
		t.Errorf("a member = %d, want 403", status)
	}
}

// The role and workflow editors list each variant with its label.
func TestModelsAPILabelsVariants(t *testing.T) { // M14, D170
	e := newProviderEnv(t, true)
	e.create(`{"kind":"anthropic","name":"anthropic","api_key":"k","models":[
		{"upstream_id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","reasoning_effort":"medium"},{"id":"claude-opus-5-5"}]}`)
	status, body := e.do(e.member, http.MethodGet, "/api/models", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/models = %d %s", status, body)
	}
	var got struct {
		Models []struct {
			Ref, Model, Label string
			In                *float64 `json:"input_usd_per_mtok"`
			Out               *float64 `json:"output_usd_per_mtok"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Models) != 2 {
		t.Fatalf("models = %s, %v", body, err)
	}
	// The picker shows what a catalog charges, so every model carries its price.
	for _, m := range got.Models {
		if m.In == nil || m.Out == nil {
			t.Errorf("%s has no price in %s", m.Ref, body)
		}
	}
	if m := got.Models[1]; m.Ref != "anthropic/claude-sonnet-5-5-medium" || m.Model != "claude-sonnet-5-5-medium" || m.Label != "Claude Sonnet 5.5 - Medium" {
		t.Errorf("variant = %+v", m)
	}
	if m := got.Models[0]; m.Ref != "anthropic/claude-opus-5-5" || m.Label != "" {
		t.Errorf("model from before variants = %+v", m)
	}
}
