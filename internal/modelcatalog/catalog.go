package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
)

// Source is a catalog of model prices and capabilities.
type Source interface {
	// Lookup finds a model of the provider kind by the id the provider knows it
	// by. A model the catalog does not have is not found, not an error.
	Lookup(ctx context.Context, kind, id string) (Entry, bool, error)
}

// Catalog answers what a provider offers and what a model costs (D170).
type Catalog struct {
	HTTP       *http.Client
	OpenRouter *OpenRouter
	// LiteLLM is the gateway's cost map; nil when the gateway is not configured.
	LiteLLM *LiteLLM
}

// New builds a Catalog that reads LiteLLM's cost map with costMap (nil: none)
// and OpenRouter's public list.
func New(hc *http.Client, costMap CostMapFunc) *Catalog {
	c := &Catalog{HTTP: hc, OpenRouter: &OpenRouter{HTTP: hc}}
	if costMap != nil {
		c.LiteLLM = &LiteLLM{Fetch: costMap}
	}
	return c
}

func (c *Catalog) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// sources are the catalogs to ask for a model of kind, best first: an
// OpenRouter model is priced by OpenRouter, any other by the gateway's own cost
// map, with OpenRouter's list for what the map lacks (a model newer than the
// pinned gateway).
func (c *Catalog) sources(kind string) []Source {
	var out []Source
	add := func(s Source, ok bool) {
		if ok {
			out = append(out, s)
		}
	}
	if kind == "openrouter" {
		add(c.OpenRouter, c.OpenRouter != nil)
		add(c.LiteLLM, c.LiteLLM != nil)
		return out
	}
	add(c.LiteLLM, c.LiteLLM != nil)
	add(c.OpenRouter, c.OpenRouter != nil)
	return out
}

// Info is what the first catalog that knows the model says. An error means a
// catalog could not be read and none that could be read knew the model.
func (c *Catalog) Info(ctx context.Context, kind, id string) (Entry, bool, error) {
	var errs []error
	for _, s := range c.sources(kind) {
		e, ok, err := s.Lookup(ctx, kind, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			return e, true, nil
		}
	}
	return Entry{}, false, errors.Join(errs...)
}

// Price is the model's price for a variant that asks for contextWindow tokens
// (0 for the model's default), from the first catalog that has one.
func (c *Catalog) Price(ctx context.Context, kind, id string, contextWindow int) (Price, bool, error) {
	e, ok, err := c.Info(ctx, kind, id)
	if !ok {
		return Price{}, false, err
	}
	in, out := e.priceAt(contextWindow)
	return Price{InputUSDPerMTok: in, OutputUSDPerMTok: out, Source: e.Source}, true, nil
}

// Discover lists the models the provider offers, read from its own API with
// key, each completed from the catalogs with what the list lacks. The key is
// sent to the provider only and appears in no error.
func (c *Catalog) Discover(ctx context.Context, kind, apiBase, key string) ([]Model, error) {
	ls, err := c.list(ctx, kind, apiBase, key)
	if err != nil {
		return nil, redact(err, key)
	}
	out := make([]Model, 0, len(ls))
	for _, l := range ls {
		out = append(out, c.describe(ctx, kind, l))
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].DisplayName) < strings.ToLower(out[j].DisplayName)
	})
	return out, nil
}

// Describe is what the catalogs know of one model id the provider's list did
// not offer, for a custom id; false when none knows it.
func (c *Catalog) Describe(ctx context.Context, kind, id string) (Model, bool, error) {
	e, ok, err := c.Info(ctx, kind, id)
	if !ok {
		return Model{}, false, err
	}
	return c.describe(ctx, kind, listed{ID: id, Price: &e}), true, nil
}

// describe completes a listed model from the catalogs and works out the
// windows and efforts a variant of it can ask for.
func (c *Catalog) describe(ctx context.Context, kind string, l listed) Model {
	var e Entry
	var known bool
	if l.Price != nil {
		e, known = *l.Price, true
	} else if got, ok, _ := c.Info(ctx, kind, l.ID); ok {
		e, known = got, true
	}
	m := Model{ID: l.ID, DisplayName: l.DisplayName, ContextWindows: []int{}, ReasoningEfforts: []string{}}
	if m.DisplayName == "" {
		m.DisplayName = l.ID
	}
	if known {
		in, out := e.InputUSDPerMTok, e.OutputUSDPerMTok
		m.InputUSDPerMTok, m.OutputUSDPerMTok, m.PriceSource = &in, &out, e.Source
	}
	max := l.MaxInput
	if max == 0 {
		max = e.MaxInputTokens
	}
	// Anthropic serves 200K by default and 1M on request, with a beta header
	// the gateway adds (D170); every other model has the one window it has.
	switch {
	case max == 0:
	case kind == "anthropic" && max >= 1_000_000:
		m.ContextWindows, m.DefaultContextWindow = []int{200_000, max}, 200_000
	default:
		m.ContextWindows, m.DefaultContextWindow = []int{max}, max
	}
	switch {
	case len(l.Efforts) > 0:
		m.ReasoningEfforts = SortEfforts(l.Efforts)
	case l.Reasoning != nil && !*l.Reasoning:
	case (l.Reasoning != nil && *l.Reasoning) || e.Reasoning:
		if levels := e.efforts(); len(levels) > 0 {
			m.ReasoningEfforts = levels
		} else {
			m.ReasoningEfforts = append(m.ReasoningEfforts, DefaultEfforts...)
		}
	}
	return m
}

// redact removes key from err's message.
func redact(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return redacted{strings.ReplaceAll(err.Error(), key, "***"), err}
}

type redacted struct {
	msg string
	err error
}

func (r redacted) Error() string { return r.msg }
func (r redacted) Unwrap() error { return r.err }
