package providers

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/misarescu/frankie/internal/modelcatalog"
)

// PriceCatalog answers what a model costs (modelcatalog.Catalog).
type PriceCatalog interface {
	Price(ctx context.Context, kind, id string, contextWindow int) (modelcatalog.Price, bool, error)
}

// ErrNoCatalog means this control plane has no price catalog.
var ErrNoCatalog = errors.New("providers: no price catalog is configured")

// DefaultPriceRefresh is how often the catalog's prices are read again.
const DefaultPriceRefresh = 24 * time.Hour

// samePrice reports whether two prices are the same to a millionth of a cent.
func samePrice(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// RefreshPrices reads every model's price from the catalog and stores the ones
// that changed, with the catalog's name and the time (D170). A model the
// catalog does not know keeps the price it has, which is how a price a Helm
// seed set stays until a catalog answers. It returns how many prices it
// changed and, when any did, registers them with the gateway.
func (s *Service) RefreshPrices(ctx context.Context) (int, error) {
	if s.Prices == nil {
		return 0, ErrNoCatalog
	}
	rows, err := s.Store.ListModelProviders(ctx)
	if err != nil {
		return 0, err
	}
	changed := 0
	var errs []error
	for _, p := range rows {
		for _, m := range p.Models {
			window := 0
			if m.ContextWindow != nil {
				window = *m.ContextWindow
			}
			price, found, err := s.Prices.Price(ctx, p.Kind, m.Upstream(), window)
			if err != nil {
				errs = append(errs, fmt.Errorf("price %s: %w", m.ID, err))
			}
			if !found {
				continue
			}
			if m.Priced() && m.PriceSource == price.Source && samePrice(*m.InputUSDPerMTok, price.InputUSDPerMTok) && samePrice(*m.OutputUSDPerMTok, price.OutputUSDPerMTok) {
				continue
			}
			if err := s.Store.SetModelPrice(ctx, m.ID, price.InputUSDPerMTok, price.OutputUSDPerMTok, price.Source, time.Now()); err != nil {
				return changed, err
			}
			changed++
		}
	}
	if changed > 0 {
		if _, err := s.Reconcile(ctx); err != nil && !errors.Is(err, ErrNoGateway) && !errors.Is(err, ErrNoKey) {
			errs = append(errs, err)
		}
	}
	return changed, errors.Join(errs...)
}

// RunPriceRefresh refreshes the prices now and then every interval until ctx
// ends. A failure is logged and tried again at the next interval; the prices
// stored stay in force.
func (s *Service) RunPriceRefresh(ctx context.Context, interval time.Duration) {
	for {
		n, err := s.RefreshPrices(ctx)
		switch {
		case errors.Is(err, ErrNoCatalog):
			return
		case err != nil:
			s.Log.Warn("refreshing model prices failed", "error", err)
		case n > 0:
			s.Log.Info("model prices refreshed from the catalog", "changed", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
