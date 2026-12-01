package store

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"
)

func price(v float64) *float64 { return &v }
func lim(v int) *int           { return &v }

func providerNames(ps []ModelProvider) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func TestModelProviderCRUD(t *testing.T) { // M14, D166
	ctx := t.Context()
	s := newTestStore(t)

	anth, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "anthropic", Name: "anthropic", SealedKey: []byte("sealed-1"), By: "mihai",
		Models: []ProviderModel{{ID: "claude-sonnet-5-5"}, {ID: "claude-opus-5-5"}}})
	if err != nil {
		t.Fatalf("CreateModelProvider: %v", err)
	}
	if !anth.HasKey() || anth.CreatedBy != "mihai" || anth.APIBase != "" {
		t.Fatalf("created = %+v", anth)
	}
	or, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "openrouter", Name: "or", SealedKey: []byte("sealed-2"), APIBase: "https://openrouter.ai/api/v1",
		Models: []ProviderModel{{ID: "openai/gpt-5.6-terra", InputUSDPerMTok: price(2), OutputUSDPerMTok: price(12), RPM: lim(60), TPM: lim(100000)}}})
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.ListModelProviders(ctx)
	if err != nil || !slices.Equal(providerNames(list), []string{"anthropic", "or"}) {
		t.Fatalf("list = %v, %v", providerNames(list), err)
	}
	if len(list[0].Models) != 2 {
		t.Errorf("anthropic models = %+v", list[0].Models)
	}
	m := list[1].Models[0]
	if m.ID != "openai/gpt-5.6-terra" || *m.InputUSDPerMTok != 2 || *m.OutputUSDPerMTok != 12 || *m.RPM != 60 || *m.TPM != 100000 || list[1].APIBase != "https://openrouter.ai/api/v1" {
		t.Errorf("openrouter model = %+v, base %q", m, list[1].APIBase)
	}
	if list[0].Models[0].InputUSDPerMTok != nil || list[0].Models[0].RPM != nil {
		t.Errorf("unset price or limit came back set: %+v", list[0].Models[0])
	}

	// A name, and a model id served by another provider, are taken.
	if _, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "openai", Name: "or", SealedKey: []byte("k"), Models: []ProviderModel{{ID: "gpt-x"}}}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name = %v, want ErrConflict", err)
	}
	if _, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "openai", Name: "openai", SealedKey: []byte("k"), Models: []ProviderModel{{ID: "claude-opus-5-5"}}}); !errors.Is(err, ErrConflict) {
		t.Errorf("model id of another provider = %v, want ErrConflict", err)
	}
	if got, _ := s.ListModelProviders(ctx); len(got) != 2 {
		t.Errorf("a refused create left %d providers", len(got))
	}
	if _, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "cohere", Name: "c", Models: []ProviderModel{{ID: "x"}}}); err == nil {
		t.Error("an unknown kind was stored")
	}

	// Without a key the stored one stays; models are replaced; the kind stays.
	upd, err := s.UpdateModelProvider(ctx, UpdateModelProvider{ID: anth.ID, Name: "anthropic", APIBase: "http://gw", By: "ana",
		Models: []ProviderModel{{ID: "claude-sonnet-5-5", InputUSDPerMTok: price(3)}, {ID: "claude-haiku-5-5"}}})
	if err != nil {
		t.Fatalf("UpdateModelProvider: %v", err)
	}
	if !bytes.Equal(upd.SealedKey, []byte("sealed-1")) || upd.APIBase != "http://gw" || upd.UpdatedBy != "ana" || upd.CreatedBy != "mihai" || upd.Kind != "anthropic" {
		t.Errorf("updated = %+v", upd)
	}
	got, err := s.GetModelProvider(ctx, anth.ID)
	if err != nil || len(got.Models) != 2 || got.Models[0].ID != "claude-haiku-5-5" && got.Models[1].ID != "claude-haiku-5-5" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	// A key replaces the old one, and a model may move to another provider only through that one.
	if upd, err = s.UpdateModelProvider(ctx, UpdateModelProvider{ID: anth.ID, SealedKey: []byte("sealed-3"), Models: got.Models}); err != nil || !bytes.Equal(upd.SealedKey, []byte("sealed-3")) || upd.Name != "anthropic" {
		t.Fatalf("key rotation = %+v, %v", upd, err)
	}
	if _, err := s.UpdateModelProvider(ctx, UpdateModelProvider{ID: or.ID, Models: []ProviderModel{{ID: "claude-haiku-5-5"}}}); !errors.Is(err, ErrConflict) {
		t.Errorf("taking another provider's model = %v, want ErrConflict", err)
	}
	if again, _ := s.GetModelProvider(ctx, or.ID); len(again.Models) != 1 || again.Models[0].ID != "openai/gpt-5.6-terra" {
		t.Errorf("a refused update changed the models: %+v", again.Models)
	}
	if _, err := s.UpdateModelProvider(ctx, UpdateModelProvider{ID: anth.ID, Name: "or"}); !errors.Is(err, ErrConflict) {
		t.Errorf("renaming onto a taken name = %v, want ErrConflict", err)
	}

	if err := s.DeleteModelProvider(ctx, or.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteModelProvider(ctx, or.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
	if _, err := s.GetModelProvider(ctx, or.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete = %v, want ErrNotFound", err)
	}
	// Its model id is free again: deleting a provider removed its models.
	if _, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "openai", Name: "oa", SealedKey: []byte("k"), Models: []ProviderModel{{ID: "openai/gpt-5.6-terra"}}}); err != nil {
		t.Errorf("reusing a deleted provider's model: %v", err)
	}
}

// A variant keeps its upstream id, effort, window and where its price came
// from, and a row without them (every one from before D170) reads as its own
// upstream model with the default effort and window.
func TestModelProviderVariants(t *testing.T) { // M14, D170
	ctx := t.Context()
	s := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	window := 1_000_000
	p, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "anthropic", Name: "anthropic", SealedKey: []byte("k"), Models: []ProviderModel{
		{ID: "claude-sonnet-5-5-high-1m", UpstreamID: "claude-sonnet-5-5", DisplayName: "Claude Sonnet 5.5", ReasoningEffort: "high", ContextWindow: &window,
			InputUSDPerMTok: price(6), OutputUSDPerMTok: price(22.5), PriceSource: "litellm", PriceFetchedAt: &at},
		{ID: "claude-opus-5-5", UpstreamID: "claude-opus-5-5", InputUSDPerMTok: price(5), OutputUSDPerMTok: price(25)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetModelProvider(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	opus, sonnet := got.Models[0], got.Models[1]
	if sonnet.UpstreamID != "claude-sonnet-5-5" || sonnet.Upstream() != "claude-sonnet-5-5" || sonnet.DisplayName != "Claude Sonnet 5.5" || sonnet.ReasoningEffort != "high" ||
		*sonnet.ContextWindow != 1_000_000 || sonnet.PriceSource != "litellm" || !sonnet.PriceFetchedAt.Equal(at) || !sonnet.Priced() {
		t.Errorf("variant = %+v", sonnet)
	}
	if opus.UpstreamID != "" || opus.Upstream() != "claude-opus-5-5" || opus.ReasoningEffort != "" || opus.ContextWindow != nil || opus.PriceSource != "" || opus.PriceFetchedAt != nil {
		t.Errorf("model from before variants = %+v", opus)
	}

	later := at.Add(24 * time.Hour)
	if err := s.SetModelPrice(ctx, "claude-opus-5-5", 5.5, 27, "openrouter", later); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetModelProvider(ctx, p.ID)
	if m := got.Models[0]; *m.InputUSDPerMTok != 5.5 || *m.OutputUSDPerMTok != 27 || m.PriceSource != "openrouter" || !m.PriceFetchedAt.Equal(later) {
		t.Errorf("after the refresh = %+v", m)
	}
	if err := s.SetModelPrice(ctx, "no-such-model", 1, 1, "litellm", later); err != nil {
		t.Errorf("a price for a model that is gone = %v, want nothing", err)
	}
}

func TestSeedModelProvidersOnce(t *testing.T) { // M14, D166
	ctx := t.Context()
	s := newTestStore(t)

	if added, err := s.SeedModelProvidersOnce(ctx, nil); err != nil || added != nil {
		t.Fatalf("empty seed = %v, %v", added, err)
	}
	seeds := []NewModelProvider{
		{Kind: "anthropic", Name: "anthropic", SealedKey: []byte("k1"), By: "system:helm-seed", Models: []ProviderModel{{ID: "claude-sonnet-5-5"}}},
		{Kind: "anthropic", Name: "preview", APIBase: "http://prod-gateway:4000", Models: []ProviderModel{{ID: "claude-opus-5-5"}}}, // no key yet
	}
	added, err := s.SeedModelProvidersOnce(ctx, seeds)
	if err != nil || !slices.Equal(added, []string{"anthropic", "preview"}) {
		t.Fatalf("seed = %v, %v", added, err)
	}
	list, _ := s.ListModelProviders(ctx)
	if len(list) != 2 || list[1].HasKey() || list[1].APIBase != "http://prod-gateway:4000" {
		t.Fatalf("seeded = %+v", list)
	}

	// Once: a provider removed in the UI does not come back.
	if err := s.DeleteModelProvider(ctx, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if added, err = s.SeedModelProvidersOnce(ctx, seeds); err != nil || added != nil {
		t.Fatalf("second seed = %v, %v", added, err)
	}
	if list, _ = s.ListModelProviders(ctx); len(list) != 1 {
		t.Errorf("after the second seed: %v", providerNames(list))
	}
}

func TestSeedModelProvidersOnceKeepsWhatIsThere(t *testing.T) { // M14, D166
	ctx := t.Context()
	s := newTestStore(t)
	if _, err := s.CreateModelProvider(ctx, NewModelProvider{Kind: "openai", Name: "mine", SealedKey: []byte("k"), Models: []ProviderModel{{ID: "gpt-x"}}}); err != nil {
		t.Fatal(err)
	}
	added, err := s.SeedModelProvidersOnce(ctx, []NewModelProvider{
		{Kind: "openai", Name: "mine", Models: []ProviderModel{{ID: "gpt-y"}}},                 // name taken
		{Kind: "openrouter", Name: "or", Models: []ProviderModel{{ID: "gpt-x"}, {ID: "kimi"}}}, // one id taken
		{Kind: "openrouter", Name: "or2", Models: []ProviderModel{{ID: "gpt-x"}}},              // every id taken
	})
	if err != nil || !slices.Equal(added, []string{"or"}) {
		t.Fatalf("seed = %v, %v", added, err)
	}
	list, _ := s.ListModelProviders(ctx)
	if len(list) != 2 || len(list[1].Models) != 1 || list[1].Models[0].ID != "kimi" {
		t.Errorf("providers = %+v", list)
	}
}
