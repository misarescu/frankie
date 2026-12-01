package modelcatalog

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func ids(ls []listed) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.ID)
	}
	return out
}

// Anthropic: GET /v1/models with x-api-key, paginated, with the model's own
// context window and effort capabilities when the API gives them.
func TestListAnthropic(t *testing.T) { // M14, D170
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("x-api-key")+"|"+r.Header.Get("anthropic-version"))
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("after_id") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","max_input_tokens":1000000,
				"capabilities":{"thinking":{"supported":true},"effort":{"supported":true,"low":{"supported":true},"high":{"supported":true},"max":{"supported":false}}}}],
				"has_more":true,"last_id":"claude-sonnet-5-5"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-haiku-4-5","display_name":"Claude Haiku 4.5","capabilities":{"thinking":{"supported":false}}}],"has_more":false}`))
	}))
	defer srv.Close()

	c := &Catalog{OpenRouter: &OpenRouter{}}
	got, err := c.list(t.Context(), "anthropic", srv.URL+"/", "sk-ant-key")
	if err != nil || !slices.Equal(ids(got), []string{"claude-sonnet-5-5", "claude-haiku-4-5"}) {
		t.Fatalf("list = %v, %v", ids(got), err)
	}
	if len(keys) != 2 || keys[0] != "sk-ant-key|2023-06-01" {
		t.Errorf("requests carried %v", keys)
	}
	s, h := got[0], got[1]
	slices.Sort(s.Efforts)
	if s.DisplayName != "Claude Sonnet 5.5" || s.MaxInput != 1_000_000 || s.Reasoning == nil || !*s.Reasoning || !slices.Equal(s.Efforts, []string{"high", "low"}) {
		t.Errorf("sonnet = %+v", s)
	}
	if h.Reasoning == nil || *h.Reasoning || h.MaxInput != 0 {
		t.Errorf("haiku = %+v", h)
	}
}

// OpenAI: GET /models with a bearer key; models that cannot chat are dropped.
func TestListOpenAIDropsModelsThatCannotChat(t *testing.T) { // M14, D170
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.1"},{"id":"text-embedding-3-small"},{"id":"whisper-1"},{"id":"dall-e-3"},{"id":"gpt-5-codex"},{"id":"gpt-realtime"},{"id":"o3"},{"id":"tts-1"}]}`))
	}))
	defer srv.Close()
	got, err := (&Catalog{}).list(t.Context(), "openai", srv.URL, "sk-oai")
	if err != nil || !slices.Equal(ids(got), []string{"gpt-5.1", "gpt-5-codex", "o3"}) || auth != "Bearer sk-oai" {
		t.Errorf("list = %v, %v; auth %q", ids(got), err, auth)
	}
}

// Gemini: GET /v1beta/models, the key in a header and never in the URL, with
// the input token limit and the thinking flag; only generateContent models.
func TestListGemini(t *testing.T) { // M14, D170
	var urls, keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		urls = append(urls, r.URL.String())
		keys = append(keys, r.Header.Get("x-goog-api-key"))
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = w.Write([]byte(`{"models":[
				{"name":"models/gemini-4-neon","displayName":"Gemini 4 Neon","inputTokenLimit":2000000,"thinking":true,"supportedGenerationMethods":["generateContent","countTokens"]},
				{"name":"models/text-embedding-004","displayName":"Embedding","inputTokenLimit":2048,"supportedGenerationMethods":["embedContent"]}],"nextPageToken":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-4-flash","displayName":"Gemini 4 Flash","inputTokenLimit":1000000,"thinking":false,"supportedGenerationMethods":["generateContent"]}]}`))
	}))
	defer srv.Close()
	got, err := (&Catalog{}).list(t.Context(), "gemini", srv.URL, "AIza-secret")
	if err != nil || !slices.Equal(ids(got), []string{"gemini-4-neon", "gemini-4-flash"}) {
		t.Fatalf("list = %v, %v", ids(got), err)
	}
	for i, u := range urls {
		if strings.Contains(u, "AIza") || keys[i] != "AIza-secret" {
			t.Errorf("request %d: url %q key %q; the key belongs in the header", i, u, keys[i])
		}
	}
	if n := got[0]; n.MaxInput != 2_000_000 || n.Reasoning == nil || !*n.Reasoning || n.DisplayName != "Gemini 4 Neon" {
		t.Errorf("neon = %+v", n)
	}
}

// OpenRouter: its list carries prices, context length and the parameters a
// model supports, which say whether it reasons.
func TestListOpenRouterCarriesPricesAndReasoning(t *testing.T) { // M14, D170
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(openRouterList))
	}))
	defer srv.Close()
	c := &Catalog{OpenRouter: &OpenRouter{}}
	got, err := c.list(t.Context(), "openrouter", srv.URL, "sk-or")
	if err != nil || auth != "Bearer sk-or" || len(got) != 4 {
		t.Fatalf("list = %v, %v; auth %q", ids(got), err, auth)
	}
	s := got[0]
	if s.ID != "anthropic/claude-sonnet-4.5" || s.Price == nil || s.Price.InputUSDPerMTok != 3 || s.MaxInput != 1_000_000 || s.Reasoning == nil || !*s.Reasoning {
		t.Errorf("sonnet = %+v", s)
	}
	if got[3].Price != nil {
		t.Errorf("the router carried a price: %+v", got[3].Price)
	}
	if _, err := c.list(t.Context(), "cohere", "", "k"); err == nil {
		t.Error("an unknown kind was listed")
	}
}
