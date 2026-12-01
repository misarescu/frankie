//go:build smoke

// Smoke test of where a model variant's reasoning effort and context window
// take effect (D170): in the gateway, as deployment-level litellm_params, and
// whether they survive a harness that sends its own reasoning parameters. It
// runs against the real LiteLLM image the chart pins and fake providers that
// record what they receive:
//
//	go test -tags smoke -count=1 -v -timeout 15m -run '^TestSmokeEffortAndContext$' ./internal/gateway/
package gateway

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type seenRequest struct {
	Path   string
	Header http.Header
	Body   map[string]any
}

// recordingProvider answers like OpenAI, Anthropic or Gemini by path and
// records every request it gets.
type recordingProvider struct {
	mu   sync.Mutex
	seen []seenRequest
}

func (p *recordingProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	p.mu.Lock()
	p.seen = append(p.seen, seenRequest{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(r.URL.Path, "/messages"):
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude",
			"content": []any{map[string]any{"type": "text", "text": "hi"}}, "stop_reason": "end_turn",
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5}})
	case strings.Contains(r.URL.Path, "generateContent"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hi"}}}, "finishReason": "STOP"}},
			"usageMetadata": map[string]any{"promptTokenCount": 10, "candidatesTokenCount": 5, "totalTokenCount": 15}})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "created": 1, "model": "m1",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "hi"}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}})
	}
}

func (p *recordingProvider) last(t *testing.T) seenRequest {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) == 0 {
		t.Fatal("the provider saw no request")
	}
	return p.seen[len(p.seen)-1]
}

func TestSmokeEffortAndContext(t *testing.T) {
	c, base := startLiteLLM(t)
	prov := &recordingProvider{}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewUnstartedServer(prov)
	_ = upstream.Listener.Close()
	upstream.Listener = lis
	upstream.Start()
	t.Cleanup(upstream.Close)
	_, port, _ := net.SplitHostPort(lis.Addr().String())
	host := "http://host.docker.internal:" + port

	specs := []ModelSpec{
		{Name: "v/openai-high", Model: "openai/m1", APIKey: "k", APIBase: host + "/openai/v1", ReasoningEffort: "high"},
		{Name: "v/claude-high-1m", Model: "anthropic/claude-sonnet-4-5", APIKey: "k", APIBase: host + "/anthropic",
			ReasoningEffort: "high", Headers: map[string]string{"anthropic-beta": "context-1m-2025-08-07"}},
		{Name: "v/gemini-high", Model: "gemini/gemini-2.5-pro", APIKey: "k", APIBase: host + "/gemini", ReasoningEffort: "high"},
	}
	if _, err := c.SyncModels(t.Context(), specs); err != nil {
		t.Fatal(err)
	}
	key, err := c.CreateKey(t.Context(), KeyRequest{RunID: "eff", Models: []string{"v/openai-high", "v/claude-high-1m", "v/gemini-high"}, MaxBudgetUSD: 1, TTL: 3600e9})
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, body string, hdr map[string]string) int {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, base+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Logf("POST %s -> %d %s", path, resp.StatusCode, b)
		}
		return resp.StatusCode
	}
	last := func() seenRequest { return prov.last(t) }
	str := func(v any) string { s, _ := v.(string); return s }
	sub := func(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }

	// The cost map the catalog reads prices from.
	raw, err := c.CostMap(t.Context())
	var costs map[string]struct {
		In float64 `json:"input_cost_per_token"`
	}
	if err != nil || json.Unmarshal(raw, &costs) != nil || costs["claude-sonnet-4-5"].In <= 0 {
		t.Fatalf("CostMap: %d bytes, %v", len(raw), err)
	}

	// OpenAI chat completions, the API opencode, pi and codex speak: the
	// deployment's effort applies when the harness sends none, and a harness
	// that sends its own wins.
	post("/v1/chat/completions", `{"model":"v/openai-high","messages":[{"role":"user","content":"hi"}]}`, nil)
	if got := str(last().Body["reasoning_effort"]); got != "high" {
		t.Errorf("openai, no effort from the harness: the provider saw %q, want the deployment's high", got)
	}
	post("/v1/chat/completions", `{"model":"v/openai-high","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`, nil)
	if got := str(last().Body["reasoning_effort"]); got != "low" {
		t.Errorf("openai, harness effort low: the provider saw %q, want the harness's low", got)
	}

	// Anthropic Messages, the API Claude Code speaks.
	post("/v1/messages", `{"model":"v/claude-high-1m","max_tokens":4096,"messages":[{"role":"user","content":"hi"}]}`, nil)
	seen := last()
	if th := sub(seen.Body, "thinking"); str(th["type"]) != "enabled" || seen.Header.Get("Anthropic-Beta") != "context-1m-2025-08-07" {
		t.Errorf("anthropic, nothing from the harness: thinking %v, beta %q; want the deployment's effort as thinking and its 1M beta", th, seen.Header.Get("Anthropic-Beta"))
	}
	post("/v1/messages", `{"model":"v/claude-high-1m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"anthropic-beta": "interleaved-thinking-2025-05-14"})
	seen = last()
	if th := sub(seen.Body, "thinking"); th["budget_tokens"] != float64(2048) {
		t.Errorf("anthropic, harness thinking: %v, want the harness's budget", th)
	}
	// This is why a 1M window is also set in Claude Code's own environment.
	if got := seen.Header.Get("Anthropic-Beta"); strings.Contains(got, "context-1m") {
		t.Errorf("a client's anthropic-beta no longer replaces the deployment's: %q", got)
	}

	// Gemini.
	post("/v1/chat/completions", `{"model":"v/gemini-high","messages":[{"role":"user","content":"hi"}]}`, nil)
	if tc := sub(sub(last().Body, "generationConfig"), "thinkingConfig"); tc == nil {
		t.Errorf("gemini, nothing from the harness: %v, want the deployment's effort as a thinking config", last().Body)
	}
}
