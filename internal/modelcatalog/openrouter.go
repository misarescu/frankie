package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultOpenRouterBase is OpenRouter's API, whose model list is public and
// carries each model's prices, context length and supported parameters.
const DefaultOpenRouterBase = "https://openrouter.ai/api/v1"

// orModel is one entry of OpenRouter's model list.
type orModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"context_length"`
	Pricing       struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
	} `json:"pricing"`
	SupportedParameters []string `json:"supported_parameters"`
}

// entry converts the model to a catalog entry; false when it has no usable
// price (OpenRouter's routers price at -1).
func (m orModel) entry() (Entry, bool) {
	in, err1 := strconv.ParseFloat(m.Pricing.Prompt, 64)
	out, err2 := strconv.ParseFloat(m.Pricing.Completion, 64)
	if err1 != nil || err2 != nil || in < 0 || out < 0 {
		return Entry{}, false
	}
	return Entry{InputUSDPerMTok: in * 1e6, OutputUSDPerMTok: out * 1e6, MaxInputTokens: m.ContextLength,
		Reasoning: slices.Contains(m.SupportedParameters, "reasoning"), Source: SourceOpenRouter}, true
}

// OpenRouter reads OpenRouter's public model list: as a catalog for any kind of
// provider, whose models it lists under a vendor prefix, and as the listing of
// an OpenRouter provider itself.
type OpenRouter struct {
	HTTP *http.Client
	// BaseURL is the API root; DefaultOpenRouterBase when empty.
	BaseURL string
	// TTL is how long a fetched list is used; 6 hours by default.
	TTL time.Duration

	mu     sync.Mutex
	at     time.Time
	models []orModel
}

// vendors are the prefixes OpenRouter gives each provider kind's models.
var vendors = map[string]string{"anthropic": "anthropic/", "openai": "openai/", "gemini": "google/"}

func (o *OpenRouter) client() *http.Client {
	if o.HTTP != nil {
		return o.HTTP
	}
	return http.DefaultClient
}

// fetch reads the list at base, with key when there is one.
func (o *OpenRouter) fetch(ctx context.Context, base, key string) ([]orModel, error) {
	if base == "" {
		base = DefaultOpenRouterBase
	}
	var out struct {
		Data []orModel `json:"data"`
	}
	headers := map[string]string{}
	if key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	if err := getJSON(ctx, o.client(), strings.TrimRight(base, "/")+"/models", headers, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// cached returns the public list, refetching it when stale and keeping the old
// one when the fetch fails.
func (o *OpenRouter) cached(ctx context.Context) ([]orModel, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ttl := o.TTL
	if ttl == 0 {
		ttl = 6 * time.Hour
	}
	if o.models != nil && time.Since(o.at) < ttl {
		return o.models, nil
	}
	models, err := o.fetch(ctx, o.BaseURL, "")
	if err != nil {
		if o.models != nil {
			return o.models, nil
		}
		return nil, err
	}
	o.models, o.at = models, time.Now()
	return o.models, nil
}

// Lookup finds the model in OpenRouter's public list. For an OpenRouter
// provider the id is the list's own; for another kind it is matched under the
// vendor's prefix with the id spelled the way OpenRouter does.
func (o *OpenRouter) Lookup(ctx context.Context, kind, id string) (Entry, bool, error) {
	prefix, vendor := "", kind != "openrouter"
	if vendor {
		if prefix = vendors[kind]; prefix == "" {
			return Entry{}, false, nil
		}
	}
	models, err := o.cached(ctx)
	if err != nil {
		return Entry{}, false, err
	}
	want := normalize(id)
	for _, m := range models {
		hit := m.ID == id
		if vendor {
			hit = strings.HasPrefix(m.ID, prefix) && normalize(strings.TrimPrefix(m.ID, prefix)) == want
		}
		if !hit {
			continue
		}
		if e, ok := m.entry(); ok {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// maxBody bounds what is read from a provider's answer.
const maxBody = 16 << 20

// getJSON GETs url with headers and decodes the JSON answer. The error names
// the status and the start of the body but never the headers, which hold the
// API key.
func getJSON(ctx context.Context, hc *http.Client, url string, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("modelcatalog: build the request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		// net/url errors carry the URL, which may hold a query; none holds a key.
		return fmt.Errorf("modelcatalog: reach %s: %w", req.URL.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("modelcatalog: read the answer of %s: %w", req.URL.Host, err)
	}
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Host: req.URL.Host, Code: resp.StatusCode, Body: snippet(body)}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("modelcatalog: %s did not answer with a model list: %w", req.URL.Host, err)
	}
	return nil
}

// StatusError is a provider answering something other than 200.
type StatusError struct {
	Host string
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("modelcatalog: %s answered %d: %s", e.Host, e.Code, e.Body)
}

// Rejected reports a key or permission the provider refused.
func (e *StatusError) Rejected() bool {
	return e.Code == http.StatusUnauthorized || e.Code == http.StatusForbidden
}

func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
