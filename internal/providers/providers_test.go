package providers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// fakeGateway records the models it is asked to serve.
type fakeGateway struct {
	mu    sync.Mutex
	calls [][]gateway.ModelSpec
	err   error
}

func (f *fakeGateway) SyncModels(_ context.Context, want []gateway.ModelSpec) (gateway.SyncResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, want)
	if f.err != nil {
		return gateway.SyncResult{}, f.err
	}
	return gateway.SyncResult{Added: make([]string, len(want))}, nil
}

func (f *fakeGateway) last() []gateway.ModelSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return nil
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeGateway) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newService(t *testing.T) (*Service, *fakeGateway, *secrets.Box) {
	t.Helper()
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	gw := &fakeGateway{}
	svc := &Service{Store: storetest.New(t), Box: box, Gateway: gw, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Retry: 10 * time.Millisecond}
	return svc, gw, box
}

func seal(t *testing.T, box *secrets.Box, key string) []byte {
	t.Helper()
	b, err := box.Encrypt([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func f64(v float64) *float64 { return &v }

func TestReconcileRegistersEveryKeyedModel(t *testing.T) { // M14, D166
	svc, gw, box := newService(t)
	ctx := t.Context()
	rpm := 60
	for _, in := range []store.NewModelProvider{
		{Kind: "anthropic", Name: "anthropic", SealedKey: seal(t, box, "sk-ant"), Models: []store.ProviderModel{{ID: "claude-sonnet-5-5"}}},
		{Kind: "openrouter", Name: "or", SealedKey: seal(t, box, "sk-or"), APIBase: "https://openrouter.ai/api/v1",
			Models: []store.ProviderModel{{ID: "openai/gpt-5.6-terra", InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(12), RPM: &rpm}}},
		{Kind: "gemini", Name: "no-key-yet", Models: []store.ProviderModel{{ID: "gemini-3-pro"}}},
	} {
		if _, err := svc.Store.CreateModelProvider(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	want := []gateway.ModelSpec{
		{Name: "claude-sonnet-5-5", Model: "anthropic/claude-sonnet-5-5", APIKey: "sk-ant"},
		{Name: "openai/gpt-5.6-terra", Model: "openrouter/openai/gpt-5.6-terra", APIKey: "sk-or", APIBase: "https://openrouter.ai/api/v1",
			InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(12), RPM: &rpm},
	}
	got := gw.last()
	if len(got) != len(want) {
		t.Fatalf("registered %+v", got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Name != w.Name || g.Model != w.Model || g.APIKey != w.APIKey || g.APIBase != w.APIBase ||
			(w.InputUSDPerMTok != nil && *g.InputUSDPerMTok != *w.InputUSDPerMTok) || (w.RPM != nil && *g.RPM != *w.RPM) {
			t.Errorf("spec %d = %+v, want %+v", i, g, w)
		}
	}

	// What a run may use is what is registered: providers with a key.
	ps, err := svc.Providers(ctx)
	if err != nil || len(ps) != 2 || !ps.Serves("anthropic/claude-sonnet-5-5") || !ps.Serves("openrouter/openai/gpt-5.6-terra") || ps.Serves("gemini/gemini-3-pro") {
		t.Errorf("Providers = %+v, %v", ps, err)
	}

	// A deleted provider's models leave the next sync.
	rows, _ := svc.Store.ListModelProviders(ctx)
	if err := svc.Store.DeleteModelProvider(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := gw.last(); len(got) != 1 || got[0].Name != "openai/gpt-5.6-terra" {
		t.Errorf("after the delete: %+v", got)
	}
}

// A variant is served under its own name, calls the upstream model, and carries
// its effort and, for a 1M window, Anthropic's beta (D170).
func TestReconcileServesVariantsWithEffortAndWindow(t *testing.T) { // M14, D170
	svc, gw, box := newService(t)
	ctx := t.Context()
	window := 1_000_000
	if _, err := svc.Store.CreateModelProvider(ctx, store.NewModelProvider{Kind: "anthropic", Name: "anthropic", SealedKey: seal(t, box, "sk-ant"), Models: []store.ProviderModel{
		{ID: "claude-sonnet-5-5-high-1m", UpstreamID: "claude-sonnet-5-5", DisplayName: "Claude Sonnet 5.5", ReasoningEffort: "high", ContextWindow: &window,
			InputUSDPerMTok: f64(6), OutputUSDPerMTok: f64(22.5), PriceSource: "litellm"},
		{ID: "claude-sonnet-5-5-low", UpstreamID: "claude-sonnet-5-5", DisplayName: "Claude Sonnet 5.5", ReasoningEffort: "low"},
		{ID: "claude-opus-5-5"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	by := map[string]gateway.ModelSpec{}
	for _, s := range gw.last() {
		by[s.Name] = s
	}
	long := by["claude-sonnet-5-5-high-1m"]
	if long.Model != "anthropic/claude-sonnet-5-5" || long.ReasoningEffort != "high" || long.Headers["anthropic-beta"] != "context-1m-2025-08-07" || *long.InputUSDPerMTok != 6 {
		t.Errorf("1M variant = %+v", long)
	}
	low := by["claude-sonnet-5-5-low"]
	if low.Model != "anthropic/claude-sonnet-5-5" || low.ReasoningEffort != "low" || len(low.Headers) != 0 {
		t.Errorf("low variant = %+v", low)
	}
	if opus := by["claude-opus-5-5"]; opus.Model != "anthropic/claude-opus-5-5" || opus.ReasoningEffort != "" || len(opus.Headers) != 0 {
		t.Errorf("model from before variants = %+v", opus)
	}

	ps, err := svc.Providers(ctx)
	if err != nil || !ps.Serves("anthropic/claude-sonnet-5-5-high-1m") || ps.BetaOf("claude-sonnet-5-5-high-1m") != "context-1m-2025-08-07" || ps.BetaOf("claude-sonnet-5-5-low") != "" {
		t.Errorf("Providers = %+v, %v", ps, err)
	}
	labels := map[string]string{}
	for _, m := range ps.Models() {
		labels[m.Model] = m.Label
	}
	if labels["claude-sonnet-5-5-high-1m"] != "Claude Sonnet 5.5 - High, 1M" || labels["claude-sonnet-5-5-low"] != "Claude Sonnet 5.5 - Low" || labels["claude-opus-5-5"] != "" {
		t.Errorf("labels = %v", labels)
	}
}

func TestReconcileWithoutWhatItNeeds(t *testing.T) { // M14, D166
	svc, _, box := newService(t)
	svc.Gateway = nil
	if _, err := svc.Reconcile(t.Context()); !errors.Is(err, ErrNoGateway) {
		t.Errorf("no gateway: %v", err)
	}
	svc.Gateway = &fakeGateway{}
	other, _ := secrets.NewBox([]byte("another-key-another-key-another!"))
	if _, err := svc.Store.CreateModelProvider(t.Context(), store.NewModelProvider{Kind: "openai", Name: "oa", SealedKey: seal(t, other, "k"), Models: []store.ProviderModel{{ID: "gpt-x"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reconcile(t.Context()); err == nil {
		t.Error("a key sealed with another deployment key was opened")
	}
	svc.Box = nil
	if _, err := svc.Reconcile(t.Context()); !errors.Is(err, ErrNoKey) {
		t.Errorf("no credentials key: %v", err)
	}
	_ = box
}

func TestRunReconcilesAtStartAndRetriesAfterAFailure(t *testing.T) { // M14, D166
	svc, gw, _ := newService(t)
	gw.err = errors.New("gateway still starting")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { svc.Run(ctx, time.Hour); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for gw.count() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d attempts", gw.count())
		}
		time.Sleep(5 * time.Millisecond)
	}
	gw.mu.Lock()
	gw.err = nil
	gw.mu.Unlock()
	cancel()
	<-done
}

func TestRunStopsWhenThereIsNothingToRegisterWith(t *testing.T) { // M14, D166
	svc, _, _ := newService(t)
	svc.Gateway = nil
	done := make(chan struct{})
	go func() { svc.Run(t.Context(), time.Hour); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept going without a gateway")
	}
}

func TestSeedOnceSealsKeysAndSeedsOnce(t *testing.T) { // M14, D166
	svc, _, box := newService(t)
	ctx := t.Context()
	rpm := 30
	seeds := []Seed{
		{Name: "anthropic", Kind: "anthropic", Key: "sk-ant", Models: []SeedModel{{ID: "claude-sonnet-5-5"}}},
		{Name: "openrouter", Kind: "openrouter", RPM: &rpm, Models: []SeedModel{{ID: "openai/gpt-5.6-terra", InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(12)}}},
	}
	if err := ValidateSeeds(seeds); err != nil {
		t.Fatal(err)
	}
	if err := svc.SeedOnce(ctx, seeds); err != nil {
		t.Fatal(err)
	}
	rows, _ := svc.Store.ListModelProviders(ctx)
	if len(rows) != 2 || !rows[0].HasKey() || rows[1].HasKey() {
		t.Fatalf("seeded = %+v", rows)
	}
	if bytes.Contains(rows[0].SealedKey, []byte("sk-ant")) {
		t.Error("the key is stored in the clear")
	}
	if key, err := box.Decrypt(rows[0].SealedKey); err != nil || string(key) != "sk-ant" {
		t.Errorf("stored key = %q, %v", key, err)
	}
	if *rows[1].Models[0].RPM != 30 || rows[0].CreatedBy != "system:helm-seed" {
		t.Errorf("seeded rows = %+v", rows)
	}
	// A key-less provider is registered once a key is set, not before.
	if ps, _ := svc.Providers(ctx); len(ps) != 1 || ps[0].Name != "anthropic" {
		t.Errorf("served = %+v", ps)
	}

	if err := svc.SeedOnce(ctx, seeds); err != nil {
		t.Fatal(err)
	}
	if again, _ := svc.Store.ListModelProviders(ctx); len(again) != 2 {
		t.Errorf("second seed changed the table: %d rows", len(again))
	}
}

func TestSeedOnceWithoutAKeyOrSeeds(t *testing.T) { // M14, D166
	svc, _, _ := newService(t)
	if err := svc.SeedOnce(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	svc.Box = nil
	if err := svc.SeedOnce(t.Context(), []Seed{{Name: "a", Kind: "anthropic", Models: []SeedModel{{ID: "m"}}}}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := svc.Store.ListModelProviders(t.Context()); len(rows) != 0 {
		t.Errorf("seeded %d providers without a credentials key", len(rows))
	}
}

func TestValidateSeeds(t *testing.T) { // M14, D166
	if err := ValidateSeeds(nil); err != nil {
		t.Errorf("no seeds: %v", err)
	}
	for name, seeds := range map[string][]Seed{
		"unknown kind":      {{Name: "x", Kind: "acme", Models: []SeedModel{{ID: "m"}}}},
		"model twice":       {{Name: "a", Kind: "openai", Models: []SeedModel{{ID: "m"}}}, {Name: "b", Kind: "openrouter", Models: []SeedModel{{ID: "m"}}}},
		"no models":         {{Name: "a", Kind: "openai"}},
		"unusable model id": {{Name: "a", Kind: "openai", Models: []SeedModel{{ID: "has space"}}}},
	} {
		if err := ValidateSeeds(seeds); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
