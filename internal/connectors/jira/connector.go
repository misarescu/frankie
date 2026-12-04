// Package jira is the Jira Cloud tracker connector (M19, D236): a project's
// issues over REST API v3, with token (email and API token) or OAuth 2.0 (3LO)
// authentication, Atlassian Document Format converted to and from Markdown,
// and webhooks for both ways of authenticating.
package jira

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/tracker"
)

// Connector builds Jira trackers; it implements tracker.Connector.
type Connector struct {
	opts Options
}

var _ tracker.Connector = (*Connector)(nil)

// New returns the Jira connector.
func New(opts Options) *Connector { return &Connector{opts: opts} }

// Kind is tracker.KindJira.
func (*Connector) Kind() tracker.Kind { return tracker.KindJira }

// Tracker builds the tracker of one Jira project (scope is its key, "FS").
func (c *Connector) Tracker(conn tracker.Connection, scope string) (tracker.Tracker, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return nil, errors.New("jira: a tracker needs a project key")
	}
	cl, err := newClient(conn, c.opts)
	if err != nil {
		return nil, err
	}
	return &Tracker{c: cl, project: scope, statuses: c.opts.Statuses}, nil
}

// Test checks the credentials with /myself.
func (c *Connector) Test(ctx context.Context, conn tracker.Connection) (string, error) {
	cl, err := newClient(conn, c.opts)
	if err != nil {
		return "", err
	}
	var me struct {
		DisplayName string `json:"displayName"`
	}
	if err := cl.do(ctx, "GET", "/rest/api/3/myself", nil, &me); err != nil {
		return "", err
	}
	return "Authenticated as " + me.DisplayName, nil
}

// Scopes lists the projects the connection can see.
func (c *Connector) Scopes(ctx context.Context, conn tracker.Connection) ([]tracker.Scope, error) {
	cl, err := newClient(conn, c.opts)
	if err != nil {
		return nil, err
	}
	var scopes []tracker.Scope
	startAt := 0
	for {
		var page struct {
			Values []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"values"`
			IsLast bool `json:"isLast"`
		}
		q := url.Values{"startAt": {fmt.Sprint(startAt)}, "maxResults": {"100"}}
		if err := cl.do(ctx, "GET", "/rest/api/3/project/search?"+q.Encode(), nil, &page); err != nil {
			return nil, fmt.Errorf("jira: list projects: %w", err)
		}
		for _, p := range page.Values {
			scopes = append(scopes, tracker.Scope{Key: p.Key, Name: p.Name})
		}
		if page.IsLast || len(page.Values) == 0 {
			return scopes, nil
		}
		startAt += len(page.Values)
	}
}

// OAuth is Atlassian's authorization code flow (3LO). Scopes are the Jira
// platform's classic scopes plus offline_access for a refresh token.
func (*Connector) OAuth() tracker.OAuth {
	return tracker.OAuth{
		AuthorizeURL:   "https://auth.atlassian.com/authorize",
		TokenURL:       "https://auth.atlassian.com/oauth/token",
		Scopes:         []string{"read:jira-work", "write:jira-work", "read:jira-user", "manage:jira-webhook", "offline_access"},
		ScopeSeparator: " ",
		Params:         url.Values{"audience": {"api.atlassian.com"}, "prompt": {"consent"}},
		TokenJSON:      true,
	}
}

// Authorized learns the site an OAuth token can reach: the connection's
// BaseURL when it names one of the accessible sites, else the first site with
// Jira scopes. It fills BaseURL and CloudID.
func (c *Connector) Authorized(ctx context.Context, conn tracker.Connection) (tracker.Connection, error) {
	if conn.Token == "" {
		return conn, errors.New("jira: no access token to look up the site with")
	}
	cl := &client{base: c.opts.apiBase(), auth: "Bearer " + conn.Token, http: c.opts.httpClient(), retry: c.opts.Retry}
	var sites []struct {
		ID     string   `json:"id"`
		URL    string   `json:"url"`
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := cl.do(ctx, "GET", "/oauth/token/accessible-resources", nil, &sites); err != nil {
		return conn, fmt.Errorf("jira: accessible resources: %w", err)
	}
	want := strings.TrimRight(strings.ToLower(conn.BaseURL), "/")
	for _, s := range sites {
		jiraScoped := false
		for _, sc := range s.Scopes {
			if strings.Contains(sc, "jira") {
				jiraScoped = true
			}
		}
		if !jiraScoped || (want != "" && strings.TrimRight(strings.ToLower(s.URL), "/") != want) {
			continue
		}
		conn.CloudID = s.ID
		conn.BaseURL = strings.TrimRight(s.URL, "/")
		return conn, nil
	}
	if want != "" {
		return conn, fmt.Errorf("jira: the token cannot reach the Jira site %s", conn.BaseURL)
	}
	return conn, errors.New("jira: the token reaches no Jira site")
}
