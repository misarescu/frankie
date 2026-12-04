// Package linear is the Linear issue tracker connector (M19, D213, D235): one
// team's issues read and written over Linear's GraphQL API.
package linear

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/tracker"
)

// Connector builds and inspects Linear trackers.
type Connector struct {
	// HTTP sends the requests; nil uses http.DefaultClient.
	HTTP *http.Client
	// Endpoint overrides DefaultEndpoint, for tests.
	Endpoint string
	// Retry bounds the waiting for a rate limit or a passing error.
	Retry transient.Policy
}

var _ tracker.Connector = Connector{}

// Kind is tracker.KindLinear.
func (Connector) Kind() tracker.Kind { return tracker.KindLinear }

// client builds the GraphQL client of conn.
func (c Connector) client(conn tracker.Connection) (*client, error) {
	if conn.Token == "" {
		return nil, errors.New("linear: the connection has no token")
	}
	var authorization string
	switch conn.Auth {
	case "token":
		authorization = conn.Token
	case "oauth":
		authorization = "Bearer " + conn.Token
	default:
		return nil, fmt.Errorf("linear: unknown auth %q (want token or oauth)", conn.Auth)
	}
	h := c.HTTP
	if h == nil {
		h = http.DefaultClient
	}
	endpoint := c.Endpoint
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	return &client{http: h, endpoint: endpoint, authorization: authorization, retry: c.Retry}, nil
}

// Tracker builds the tracker of the team with key scope.
func (c Connector) Tracker(conn tracker.Connection, scope string) (tracker.Tracker, error) {
	return c.NewTracker(conn, scope)
}

// NewTracker is Tracker with options, for a project that names its own states.
func (c Connector) NewTracker(conn tracker.Connection, scope string, opts ...Option) (*Tracker, error) {
	if strings.TrimSpace(scope) == "" {
		return nil, errors.New("linear: a tracker needs a team key")
	}
	cl, err := c.client(conn)
	if err != nil {
		return nil, err
	}
	t := &Tracker{c: cl, scope: scope}
	for _, o := range opts {
		o(t)
	}
	return t, nil
}

// Test says who conn's token acts as. An app token has no person behind it, so
// the organization is named too.
func (c Connector) Test(ctx context.Context, conn tracker.Connection) (string, error) {
	cl, err := c.client(conn)
	if err != nil {
		return "", err
	}
	var data struct {
		Viewer       struct{ Name string } `json:"viewer"`
		Organization struct{ Name string } `json:"organization"`
	}
	if err := cl.do(ctx, `query { viewer { name } organization { name } }`, nil, &data); err != nil {
		return "", err
	}
	who := data.Viewer.Name
	switch {
	case who == "" && data.Organization.Name == "":
		who = "an unnamed account"
	case who == "":
		who = data.Organization.Name
	case data.Organization.Name != "":
		who += " in " + data.Organization.Name
	}
	return "Authenticated as " + who, nil
}

// Scopes lists the teams conn can read.
func (c Connector) Scopes(ctx context.Context, conn tracker.Connection) ([]tracker.Scope, error) {
	cl, err := c.client(conn)
	if err != nil {
		return nil, err
	}
	var out []tracker.Scope
	after := ""
	for range maxPages {
		var data struct {
			Teams struct {
				Nodes    []struct{ Key, Name string }
				PageInfo pageInfo
			}
		}
		vars := map[string]any{"first": 100}
		if after != "" {
			vars["after"] = after
		}
		if err := cl.do(ctx, `query($first: Int!, $after: String) { teams(first: $first, after: $after) { nodes { key name } pageInfo { hasNextPage endCursor } } }`, vars, &data); err != nil {
			return nil, err
		}
		for _, n := range data.Teams.Nodes {
			out = append(out, tracker.Scope{Key: n.Key, Name: n.Name})
		}
		if !data.Teams.PageInfo.HasNextPage || data.Teams.PageInfo.EndCursor == "" {
			break
		}
		after = data.Teams.PageInfo.EndCursor
	}
	return out, nil
}

// OAuth is Linear's authorization code flow. Frankie authorizes as the app
// (actor=app, D232). The admin scope, which webhookCreate needs, is user-actor
// only in Linear's docs, so it is not asked for: a deployment that wants
// Frankie to register webhooks itself connects with an administrator's
// personal API key.
func (Connector) OAuth() tracker.OAuth {
	return tracker.OAuth{
		AuthorizeURL:   "https://linear.app/oauth/authorize",
		TokenURL:       "https://api.linear.app/oauth/token",
		Scopes:         []string{"read", "write", "issues:create", "comments:create"},
		ScopeSeparator: ",",
		Params:         url.Values{"actor": {"app"}},
	}
}

// Authorized returns conn unchanged: Linear has no site to discover.
func (Connector) Authorized(_ context.Context, conn tracker.Connection) (tracker.Connection, error) {
	return conn, nil
}
