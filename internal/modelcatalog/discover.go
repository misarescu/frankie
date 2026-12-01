package modelcatalog

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Default API bases of the provider kinds, as the gateway is given them.
const (
	defaultAnthropicBase = "https://api.anthropic.com"
	defaultOpenAIBase    = "https://api.openai.com/v1"
	defaultGeminiBase    = "https://generativelanguage.googleapis.com"
)

// listed is a model as a provider's own list gives it: whatever the list
// carries, and nothing the list does not. Zero means not given.
type listed struct {
	ID          string
	DisplayName string
	MaxInput    int
	// Reasoning is nil when the list does not say; Efforts when it names them.
	Reasoning *bool
	Efforts   []string
	Price     *Entry
}

// maxPages bounds a paginated model list.
const maxPages = 20

// list reads the models the provider offers with key, in the provider's order.
func (c *Catalog) list(ctx context.Context, kind, apiBase, key string) ([]listed, error) {
	switch kind {
	case "anthropic":
		return c.listAnthropic(ctx, apiBase, key)
	case "openai":
		return c.listOpenAI(ctx, apiBase, key)
	case "gemini":
		return c.listGemini(ctx, apiBase, key)
	case "openrouter":
		return c.listOpenRouter(ctx, apiBase, key)
	}
	return nil, fmt.Errorf("modelcatalog: unknown provider kind %q", kind)
}

func (c *Catalog) listAnthropic(ctx context.Context, base, key string) ([]listed, error) {
	if base == "" {
		base = defaultAnthropicBase
	}
	var out []listed
	after := ""
	for range maxPages {
		var page struct {
			Data []struct {
				ID             string `json:"id"`
				DisplayName    string `json:"display_name"`
				MaxInputTokens int    `json:"max_input_tokens"`
				Capabilities   struct {
					Thinking *struct {
						Supported bool `json:"supported"`
					} `json:"thinking"`
					// Effort maps a level to whether the model takes it; a
					// "supported" key says whether it takes effort at all.
					Effort map[string]any `json:"effort"`
				} `json:"capabilities"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		u := strings.TrimRight(base, "/") + "/v1/models?limit=1000"
		if after != "" {
			u += "&after_id=" + url.QueryEscape(after)
		}
		if err := getJSON(ctx, c.client(), u, map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01"}, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			l := listed{ID: m.ID, DisplayName: m.DisplayName, MaxInput: m.MaxInputTokens}
			if t := m.Capabilities.Thinking; t != nil {
				l.Reasoning = &t.Supported
			}
			for level, v := range m.Capabilities.Effort {
				if flag, ok := v.(map[string]any); ok && flag["supported"] == true {
					l.Efforts = append(l.Efforts, level)
				}
			}
			out = append(out, l)
		}
		if !page.HasMore || page.LastID == "" {
			break
		}
		after = page.LastID
	}
	return out, nil
}

// notChat are the markers of OpenAI models that cannot answer a chat: the list
// does not say which do.
var notChat = []string{"embedding", "whisper", "tts", "dall-e", "moderation", "image", "audio", "realtime", "transcribe", "babbage", "davinci", "sora"}

func (c *Catalog) listOpenAI(ctx context.Context, base, key string) ([]listed, error) {
	if base == "" {
		base = defaultOpenAIBase
	}
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := getJSON(ctx, c.client(), strings.TrimRight(base, "/")+"/models", map[string]string{"Authorization": "Bearer " + key}, &page); err != nil {
		return nil, err
	}
	var out []listed
	for _, m := range page.Data {
		if slices.ContainsFunc(notChat, func(s string) bool { return strings.Contains(m.ID, s) }) {
			continue
		}
		out = append(out, listed{ID: m.ID})
	}
	return out, nil
}

func (c *Catalog) listGemini(ctx context.Context, base, key string) ([]listed, error) {
	if base == "" {
		base = defaultGeminiBase
	}
	var out []listed
	token := ""
	for range maxPages {
		var page struct {
			Models []struct {
				Name             string   `json:"name"`
				DisplayName      string   `json:"displayName"`
				InputTokenLimit  int      `json:"inputTokenLimit"`
				Thinking         *bool    `json:"thinking"`
				SupportedMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := strings.TrimRight(base, "/") + "/v1beta/models?pageSize=1000"
		if token != "" {
			u += "&pageToken=" + url.QueryEscape(token)
		}
		// The key goes in a header, not the query, so it is in no URL.
		if err := getJSON(ctx, c.client(), u, map[string]string{"x-goog-api-key": key}, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			if !slices.Contains(m.SupportedMethods, "generateContent") {
				continue
			}
			out = append(out, listed{ID: strings.TrimPrefix(m.Name, "models/"), DisplayName: m.DisplayName, MaxInput: m.InputTokenLimit, Reasoning: m.Thinking})
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	return out, nil
}

func (c *Catalog) listOpenRouter(ctx context.Context, base, key string) ([]listed, error) {
	models, err := c.OpenRouter.fetch(ctx, base, key)
	if err != nil {
		return nil, err
	}
	out := make([]listed, 0, len(models))
	for _, m := range models {
		l := listed{ID: m.ID, DisplayName: m.Name, MaxInput: m.ContextLength}
		if e, ok := m.entry(); ok {
			l.Price, l.Reasoning = &e, &e.Reasoning
		}
		out = append(out, l)
	}
	return out, nil
}
