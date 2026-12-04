package jira

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/tracker"
)

// dynamicEvents are the events a dynamic webhook (OAuth 2.0 apps) may ask for
// that Frankie reads; changes to links and fields arrive as jira:issue_updated.
var dynamicEvents = []string{"jira:issue_created", "jira:issue_updated", "jira:issue_deleted", "comment_created"}

// adminEvents are the events of an admin (system) webhook, which also include
// the issue link events.
var adminEvents = []string{"jira:issue_created", "jira:issue_updated", "jira:issue_deleted", "comment_created", "issuelink_created", "issuelink_deleted"}

// webhookLife is how long a dynamic webhook lives unless refreshed.
const webhookLife = 30 * 24 * time.Hour

// ErrNotAdmin says the account cannot register admin webhooks.
var ErrNotAdmin = errors.New("jira: registering a webhook needs an account with the Jira administrator global permission")

// Registrar registers webhooks with conn's credentials: dynamic webhooks for an
// OAuth connection, admin webhooks for a token connection.
func (c *Connector) Registrar(conn tracker.Connection) tracker.Registrar {
	return &registrar{conn: conn, opts: c.opts}
}

type registrar struct {
	conn tracker.Connection
	opts Options
}

// EnsureWebhook makes the project's webhook exist and deliver to hookURL. An
// OAuth connection's dynamic webhook (deliveries signed with the app's client
// secret, so secret is unused) is refreshed when one exists for the project and
// created otherwise, and its expiry, 30 days out, is returned. A token
// connection's admin webhook named "Frankie <scope>" is signed with secret,
// updated when it exists and never expires (the zero time).
func (r *registrar) EnsureWebhook(ctx context.Context, scope, hookURL, secret string) (time.Time, error) {
	cl, err := newClient(r.conn, r.opts)
	if err != nil {
		return time.Time{}, err
	}
	if r.conn.Auth == "oauth" {
		return ensureDynamic(ctx, cl, scope, hookURL)
	}
	return time.Time{}, ensureAdmin(ctx, cl, scope, hookURL, secret)
}

func jqlFilter(scope string) string { return "project = " + jqlString(scope) }

type dynamicHook struct {
	ID        int64    `json:"id"`
	JQLFilter string   `json:"jqlFilter"`
	URL       string   `json:"url"`
	Events    []string `json:"events"`
	Expires   string   `json:"expirationDate"`
}

func ensureDynamic(ctx context.Context, cl *client, scope, hookURL string) (time.Time, error) {
	jql := jqlFilter(scope)
	var existing *dynamicHook
	var stale []int64
	for startAt := 0; ; {
		var page struct {
			Values []dynamicHook `json:"values"`
			IsLast bool          `json:"isLast"`
		}
		q := url.Values{"startAt": {fmt.Sprint(startAt)}, "maxResults": {"100"}}
		if err := cl.do(ctx, "GET", "/rest/api/3/webhook?"+q.Encode(), nil, &page); err != nil {
			return time.Time{}, fmt.Errorf("jira: list webhooks: %w", err)
		}
		for i, h := range page.Values {
			switch {
			case h.JQLFilter != jql:
			case h.URL != "" && !connectors.SameHookURL(h.URL, hookURL):
				stale = append(stale, h.ID) // the receiver moved
			case existing == nil:
				existing = &page.Values[i]
			}
		}
		if page.IsLast || len(page.Values) == 0 {
			break
		}
		startAt += len(page.Values)
	}
	if len(stale) > 0 {
		if err := cl.do(ctx, "DELETE", "/rest/api/3/webhook", map[string]any{"webhookIds": stale}, nil); err != nil {
			return time.Time{}, fmt.Errorf("jira: delete webhooks: %w", err)
		}
	}
	id := int64(0)
	if existing != nil {
		id = existing.ID
	} else {
		var out struct {
			Results []struct {
				ID     int64    `json:"createdWebhookId"`
				Errors []string `json:"errors"`
			} `json:"webhookRegistrationResult"`
		}
		body := map[string]any{"url": hookURL, "webhooks": []map[string]any{{"jqlFilter": jql, "events": dynamicEvents}}}
		if err := cl.do(ctx, "POST", "/rest/api/3/webhook", body, &out); err != nil {
			return time.Time{}, fmt.Errorf("jira: register webhook: %w", err)
		}
		if len(out.Results) == 0 {
			return time.Time{}, errors.New("jira: register webhook: no result")
		}
		if res := out.Results[0]; len(res.Errors) > 0 || res.ID == 0 {
			return time.Time{}, fmt.Errorf("jira: register webhook: %s", strings.Join(res.Errors, "; "))
		}
		id = out.Results[0].ID
	}
	var refreshed struct {
		Expires string `json:"expirationDate"`
	}
	if err := cl.do(ctx, "PUT", "/rest/api/3/webhook/refresh", map[string]any{"webhookIds": []int64{id}}, &refreshed); err != nil {
		return time.Time{}, fmt.Errorf("jira: refresh webhook: %w", err)
	}
	if t := parseUpdated(refreshed.Expires); !t.IsZero() {
		return t, nil
	}
	return time.Now().Add(webhookLife), nil
}

type adminHook struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Self string `json:"self"`
}

func ensureAdmin(ctx context.Context, cl *client, scope, hookURL, secret string) error {
	name := "Frankie " + scope
	var hooks []adminHook
	if err := cl.do(ctx, "GET", "/rest/webhooks/1.0/webhook", nil, &hooks); err != nil {
		return adminErr(err, "list webhooks")
	}
	body := map[string]any{
		"name":   name,
		"url":    hookURL,
		"events": adminEvents,
		"filters": map[string]string{
			"issue-related-events-section": jqlFilter(scope),
		},
		"excludeBody": false,
		"enabled":     true,
	}
	if secret != "" {
		body["secret"] = secret
	}
	for _, h := range hooks {
		if h.Name != name {
			continue
		}
		path := "/rest/webhooks/1.0/webhook/"
		if i := strings.LastIndex(h.Self, "/"); i >= 0 {
			path += h.Self[i+1:]
		}
		return adminErr(cl.do(ctx, "PUT", path, body, nil), "update webhook")
	}
	return adminErr(cl.do(ctx, "POST", "/rest/webhooks/1.0/webhook", body, nil), "register webhook")
}

// adminErr says what a missing permission means; other errors pass.
func adminErr(err error, what string) error {
	if err == nil {
		return nil
	}
	if isStatus(err, 401, 403) {
		return fmt.Errorf("%w (%s: %w)", ErrNotAdmin, what, err)
	}
	return fmt.Errorf("jira: %s: %w", what, err)
}
