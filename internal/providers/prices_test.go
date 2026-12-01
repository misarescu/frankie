package providers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/modelcatalog"
	"github.com/misarescu/frankie/internal/store"
)

// fakePrices prices a model by its upstream id and window, and records the asks.
type fakePrices struct {
	prices map[string]modelcatalog.Price
	err    error
	asked  []string
}

func (f *fakePrices) Price(_ context.Context, kind, id string, window int) (modelcatalog.Price, bool, error) {
	f.asked = append(f.asked, kind+"/"+id)
	p, ok := f.prices[id]
	if ok && window > 200_000 {
		p.InputUSDPerMTok *= 2
		p.OutputUSDPerMTok *= 2
	}
	return p, ok, f.err
}

// The refresh stores what the catalog says, with its name and the time, leaves
// a model the catalog does not know at the price it has, and registers only
// what changed.
func TestRefreshPricesStoresTheCatalogsAnswer(t *testing.T) { // M14, D170
	svc, gw, box := newService(t)
	ctx := t.Context()
	window := 1_000_000
	old := time.Now().Add(-48 * time.Hour)
	p, err := svc.Store.CreateModelProvider(ctx, store.NewModelProvider{Kind: "anthropic", Name: "anthropic", SealedKey: seal(t, box, "sk-ant"), Models: []store.ProviderModel{
		{ID: "claude-sonnet-5-5", InputUSDPerMTok: f64(1), OutputUSDPerMTok: f64(1)}, // a price a Helm seed set
		{ID: "claude-sonnet-5-5-1m", UpstreamID: "claude-sonnet-5-5", ContextWindow: &window, InputUSDPerMTok: f64(6), OutputUSDPerMTok: f64(22.5), PriceSource: "litellm", PriceFetchedAt: &old},
		{ID: "claude-opus-5-5"}, // never priced
		{ID: "custom-model", InputUSDPerMTok: f64(9), OutputUSDPerMTok: f64(9)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	svc.Prices = &fakePrices{prices: map[string]modelcatalog.Price{
		"claude-sonnet-5-5": {InputUSDPerMTok: 3, OutputUSDPerMTok: 15, Source: "litellm"},
		"claude-opus-5-5":   {InputUSDPerMTok: 5, OutputUSDPerMTok: 25, Source: "litellm"},
	}}

	n, err := svc.RefreshPrices(ctx)
	if err != nil || n != 3 {
		t.Fatalf("RefreshPrices = %d, %v; want 3 changed", n, err)
	}
	got, _ := svc.Store.GetModelProvider(ctx, p.ID)
	by := map[string]store.ProviderModel{}
	for _, m := range got.Models {
		by[m.ID] = m
	}
	if m := by["claude-sonnet-5-5"]; *m.InputUSDPerMTok != 3 || *m.OutputUSDPerMTok != 15 || m.PriceSource != "litellm" || m.PriceFetchedAt == nil {
		t.Errorf("the seeded price was not replaced: %+v", m)
	}
	if m := by["claude-sonnet-5-5-1m"]; *m.InputUSDPerMTok != 6 || *m.OutputUSDPerMTok != 30 || !m.PriceFetchedAt.After(old) {
		t.Errorf("the 1M variant = %+v, want the long-context price", m)
	}
	if m := by["claude-opus-5-5"]; !m.Priced() || *m.InputUSDPerMTok != 5 {
		t.Errorf("a model never priced = %+v", m)
	}
	if m := by["custom-model"]; *m.InputUSDPerMTok != 9 || m.PriceSource != "" {
		t.Errorf("a model the catalog lacks lost its price: %+v", m)
	}
	if gw.count() != 1 {
		t.Errorf("registered %d times, want once for the changes", gw.count())
	}

	// Nothing changed since: nothing is written or registered.
	n, err = svc.RefreshPrices(ctx)
	if err != nil || n != 0 || gw.count() != 1 {
		t.Errorf("second refresh = %d, %v, %d registrations", n, err, gw.count())
	}
}

func TestRefreshPricesKeepsStoredPricesWhenTheCatalogIsDown(t *testing.T) { // M14, D170
	svc, _, box := newService(t)
	ctx := t.Context()
	p, err := svc.Store.CreateModelProvider(ctx, store.NewModelProvider{Kind: "openai", Name: "openai", SealedKey: seal(t, box, "k"),
		Models: []store.ProviderModel{{ID: "gpt-x", InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(8)}}})
	if err != nil {
		t.Fatal(err)
	}
	svc.Prices = &fakePrices{err: errors.New("unreachable")}
	n, err := svc.RefreshPrices(ctx)
	if n != 0 || err == nil {
		t.Errorf("RefreshPrices = %d, %v; want 0 and the failure", n, err)
	}
	got, _ := svc.Store.GetModelProvider(ctx, p.ID)
	if m := got.Models[0]; *m.InputUSDPerMTok != 2 {
		t.Errorf("price after a failed refresh = %+v", m)
	}

	svc.Prices = nil
	if _, err := svc.RefreshPrices(ctx); !errors.Is(err, ErrNoCatalog) {
		t.Errorf("no catalog = %v, want ErrNoCatalog", err)
	}
}

func TestRunPriceRefreshStopsWithoutACatalog(t *testing.T) { // M14, D170
	svc, _, _ := newService(t)
	done := make(chan struct{})
	go func() { svc.RunPriceRefresh(t.Context(), time.Hour); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunPriceRefresh kept running with no catalog")
	}
}
