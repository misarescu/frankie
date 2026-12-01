package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func newCatalog(t *testing.T, listing string) (*Catalog, string) {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(listing)) }))
	t.Cleanup(provider.Close)
	var calls int
	c := New(nil, fetchCostMap(costMap, &calls))
	c.OpenRouter = &OpenRouter{BaseURL: failingServer(t).URL} // the public list is not reached in these tests
	return c, provider.URL
}

func failingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	t.Cleanup(srv.Close)
	return srv
}

// A provider's list gives ids and sometimes windows; the gateway's cost map
// completes it with prices, windows and efforts, and Anthropic's 1M window is
// offered next to the default 200K.
func TestDiscoverCompletesTheProvidersListFromTheCatalogs(t *testing.T) { // M14, D170
	c, base := newCatalog(t, `{"data":[
		{"id":"claude-sonnet-4-5","display_name":"Claude Sonnet 4.5"},
		{"id":"claude-brand-new","display_name":"Brand New"}],"has_more":false}`)
	got, err := c.Discover(t.Context(), "anthropic", base, "sk-ant")
	if err != nil || len(got) != 2 {
		t.Fatalf("Discover = %+v, %v", got, err)
	}
	var sonnet, fresh Model
	for _, m := range got {
		if m.ID == "claude-sonnet-4-5" {
			sonnet = m
		} else {
			fresh = m
		}
	}
	if !slices.Equal(sonnet.ContextWindows, []int{200_000, 1_000_000}) || sonnet.DefaultContextWindow != 200_000 ||
		!slices.Equal(sonnet.ReasoningEfforts, []string{"low", "medium", "high"}) ||
		sonnet.InputUSDPerMTok == nil || *sonnet.InputUSDPerMTok != 3 || *sonnet.OutputUSDPerMTok != 15 || sonnet.PriceSource != SourceLiteLLM {
		t.Errorf("sonnet = %+v", sonnet)
	}
	// A model no catalog knows is listed, without a price, so the page can say it cannot be saved.
	if fresh.DisplayName != "Brand New" || fresh.InputUSDPerMTok != nil || fresh.PriceSource != "" || len(fresh.ContextWindows) != 0 || len(fresh.ReasoningEfforts) != 0 {
		t.Errorf("a model no catalog knows = %+v", fresh)
	}
}

func TestDiscoverUsesTheListsOwnWindowAndEfforts(t *testing.T) { // M14, D170
	c, base := newCatalog(t, `{"data":[{"id":"claude-sonnet-4-5","display_name":"S","max_input_tokens":200000,
		"capabilities":{"effort":{"low":{"supported":true},"medium":{"supported":false},"max":{"supported":true}}}}]}`)
	got, err := c.Discover(t.Context(), "anthropic", base, "k")
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if !slices.Equal(got[0].ContextWindows, []int{200_000}) || !slices.Equal(got[0].ReasoningEfforts, []string{"low", "max"}) {
		t.Errorf("model = %+v; the list's own window and efforts win over the cost map", got[0])
	}
}

// A model with no thinking offers no effort, whatever the cost map says.
func TestDiscoverOffersNoEffortToAModelThatDoesNotThink(t *testing.T) { // M14, D170
	c, base := newCatalog(t, `{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","inputTokenLimit":1048576,"thinking":false,"supportedGenerationMethods":["generateContent"]}]}`)
	got, err := c.Discover(t.Context(), "gemini", base, "k")
	if err != nil || len(got) != 1 || len(got[0].ReasoningEfforts) != 0 || got[0].InputUSDPerMTok == nil {
		t.Errorf("Discover = %+v, %v", got, err)
	}
}

func TestDiscoverSortsByName(t *testing.T) { // M14, D170
	c, base := newCatalog(t, `{"data":[{"id":"b","display_name":"Beta"},{"id":"a","display_name":"alpha"},{"id":"c"}]}`)
	got, _ := c.Discover(t.Context(), "anthropic", base, "k")
	if names := []string{got[0].DisplayName, got[1].DisplayName, got[2].DisplayName}; !slices.Equal(names, []string{"alpha", "Beta", "c"}) {
		t.Errorf("order = %v", names)
	}
}

// A provider that answers with the key in its error does not leak it.
func TestDiscoverRedactsTheKeyFromErrors(t *testing.T) { // M14, D170
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Incorrect API key provided: sk-live-123456", http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := New(nil, nil)
	_, err := c.Discover(t.Context(), "openai", srv.URL, "sk-live-123456")
	var se *StatusError
	if err == nil || strings.Contains(err.Error(), "sk-live-123456") || !strings.Contains(err.Error(), "***") || !errors.As(err, &se) || !se.Rejected() {
		t.Errorf("error = %v", err)
	}
}

// A model is priced by the gateway's own table first, OpenRouter's public list
// for what the table lacks, and an OpenRouter provider by OpenRouter first.
func TestPriceAsksTheCatalogsInOrder(t *testing.T) { // M14, D170
	var hits int
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":[
			{"id":"anthropic/claude-sonnet-4.5","pricing":{"prompt":"0.000009","completion":"0.000045"}},
			{"id":"openai/gpt-5.9","pricing":{"prompt":"0.000002","completion":"0.00001"}}]}`))
	}))
	defer or.Close()
	var calls int
	c := New(nil, fetchCostMap(costMap, &calls))
	c.OpenRouter = &OpenRouter{BaseURL: or.URL}
	ctx := t.Context()

	if p, ok, err := c.Price(ctx, "anthropic", "claude-sonnet-4-5", 0); err != nil || !ok || p.InputUSDPerMTok != 3 || p.Source != SourceLiteLLM {
		t.Errorf("the gateway's table first: %+v, %v, %v", p, ok, err)
	}
	if p, ok, _ := c.Price(ctx, "anthropic", "claude-sonnet-4-5", 1_000_000); !ok || p.InputUSDPerMTok != 6 || p.OutputUSDPerMTok != 22.5 {
		t.Errorf("1M window: %+v, %v", p, ok)
	}
	if p, ok, _ := c.Price(ctx, "openai", "gpt-5.9", 0); !ok || p.InputUSDPerMTok != 2 || p.Source != SourceOpenRouter {
		t.Errorf("a model newer than the table, from OpenRouter: %+v, %v", p, ok)
	}
	if _, ok, err := c.Price(ctx, "openai", "gpt-nowhere", 0); ok || err != nil {
		t.Errorf("a model no catalog has: %v, %v", ok, err)
	}
	// For an OpenRouter provider OpenRouter's own price comes first.
	if p, ok, _ := c.Price(ctx, "openrouter", "anthropic/claude-sonnet-4.5", 0); !ok || p.InputUSDPerMTok != 9 || p.Source != SourceOpenRouter {
		t.Errorf("openrouter provider: %+v, %v", p, ok)
	}
}

// With a catalog down, the other still answers; with both down and no
// answer, the error says so rather than claiming the model has no price.
func TestPriceSurvivesOneCatalogDown(t *testing.T) { // M14, D170
	down := New(nil, func(context.Context) ([]byte, error) { return nil, errors.New("gateway down") })
	down.OpenRouter = &OpenRouter{BaseURL: failingServer(t).URL}
	if _, ok, err := down.Price(t.Context(), "openai", "gpt-4o", 0); ok || err == nil {
		t.Errorf("both catalogs down: %v, %v; want the error", ok, err)
	}
	var calls int
	half := New(nil, fetchCostMap(costMap, &calls))
	half.OpenRouter = &OpenRouter{BaseURL: failingServer(t).URL}
	if p, ok, err := half.Price(t.Context(), "openai", "gpt-4o", 0); !ok || err != nil || p.InputUSDPerMTok != 2.5 {
		t.Errorf("one catalog down: %+v, %v, %v", p, ok, err)
	}
}

func TestDescribeAnIdTheProviderDidNotList(t *testing.T) { // M14, D170
	var calls int
	c := New(nil, fetchCostMap(costMap, &calls))
	c.OpenRouter = &OpenRouter{BaseURL: failingServer(t).URL}
	m, ok, err := c.Describe(t.Context(), "openai", "gpt-5.2")
	if err != nil || !ok || m.InputUSDPerMTok == nil || *m.InputUSDPerMTok != 1.75 || !slices.Contains(m.ReasoningEfforts, "xhigh") || m.DefaultContextWindow != 272_000 {
		t.Errorf("Describe = %+v, %v, %v", m, ok, err)
	}
	if _, ok, _ := c.Describe(t.Context(), "openai", "gpt-nowhere"); ok {
		t.Error("an unknown id was described")
	}
}
