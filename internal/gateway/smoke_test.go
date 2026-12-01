//go:build smoke

// Smoke test of the model registration against the real LiteLLM image the
// chart pins (D166). It needs Docker and the test Postgres (mise run db:up),
// pulls a 2 GB image the first time, and under emulation (an arm64 laptop)
// takes about three minutes, so it only runs on demand:
//
//	go test -tags smoke -count=1 -v -timeout 15m -run '^TestSmokeRealLiteLLM$' ./internal/gateway/
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// pinnedImage reads the image the chart deploys, so this test follows the pin.
func pinnedImage(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/helm/frankie/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*image:\s*(ghcr\.io/berriai/litellm\S+)`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("no LiteLLM image in values.yaml")
	}
	return string(m[1])
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %s: %v\n%s%s", strings.Join(args, " "), err, out.String(), errb.String())
	}
	return strings.TrimSpace(out.String())
}

func TestSmokeRealLiteLLM(t *testing.T) {
	c, base := startLiteLLM(t)
	// A provider that answers like OpenAI and records the key it was called with.
	var upstreamKey string
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamKey = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "x", "object": "chat.completion", "created": 1, "model": "m1",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "hi"}}},
			"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": 500, "total_tokens": 1500},
		})
	}))
	_ = upstream.Listener.Close()
	upstream.Listener = lis
	upstream.Start()
	t.Cleanup(upstream.Close)
	_, upPort, _ := net.SplitHostPort(lis.Addr().String())

	spec := ModelSpec{Name: "smoke/m1", Model: "openai/m1", APIKey: "upstream-key", APIBase: "http://host.docker.internal:" + upPort + "/v1",
		InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(12)}
	res, err := c.SyncModels(t.Context(), []ModelSpec{spec})
	if err != nil || len(res.Added) != 1 {
		t.Fatalf("SyncModels = %+v, %v", res, err)
	}
	if res, err = c.SyncModels(t.Context(), []ModelSpec{spec}); err != nil || len(res.Added)+len(res.Removed) != 0 {
		t.Fatalf("second sync = %+v, %v; want nothing", res, err)
	}

	chat := func(key string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/v1/chat/completions",
			strings.NewReader(`{"model":"smoke/m1","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	vkey, err := c.CreateKey(t.Context(), KeyRequest{RunID: "smoke", Models: []string{"smoke/m1"}, MaxBudgetUSD: 1, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := chat(vkey); code != http.StatusOK {
		t.Fatalf("chat through the registered model = %d %s", code, body)
	}
	if upstreamKey != "Bearer upstream-key" {
		t.Errorf("the provider saw %q, want the stored key", upstreamKey)
	}
	// 1000 input tokens at 2 USD/MTok and 500 output at 12: 0.008 USD.
	var spend float64
	for range 10 {
		time.Sleep(time.Second)
		if spend, err = c.KeySpend(t.Context(), "run-smoke"); err == nil && spend > 0 {
			break
		}
	}
	if spend < 0.0079 || spend > 0.0081 {
		t.Errorf("spend = %v, want 0.008 from the prices Frankie registered", spend)
	}

	// A new key replaces the model without a gap, and removing it stops serving it.
	rotated := spec
	rotated.APIKey = "rotated-key"
	if res, err = c.SyncModels(t.Context(), []ModelSpec{rotated}); err != nil || len(res.Added) != 1 || len(res.Removed) != 1 {
		t.Fatalf("rotation = %+v, %v", res, err)
	}
	if code, body := chat(vkey); code != http.StatusOK || upstreamKey != "Bearer rotated-key" {
		t.Fatalf("after rotation: %d %s, provider saw %q", code, body, upstreamKey)
	}
	if res, err = c.SyncModels(t.Context(), nil); err != nil || len(res.Removed) != 1 {
		t.Fatalf("removal = %+v, %v", res, err)
	}
	if code, _ := chat(vkey); code != http.StatusBadRequest {
		t.Errorf("a removed model still answers: %d", code)
	}
}
