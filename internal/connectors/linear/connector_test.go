package linear

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/tracker"
)

func TestConnectorTrackerValidatesItsInputs(t *testing.T) {
	tests := []struct {
		name  string
		conn  tracker.Connection
		scope string
		err   string
	}{
		{"ok", tokenConn(), "FL", ""},
		{"oauth ok", tracker.Connection{Auth: "oauth", Token: "t"}, "FL", ""},
		{"no scope", tokenConn(), " ", "team key"},
		{"no token", tracker.Connection{Auth: "token"}, "FL", "no token"},
		{"unknown auth", tracker.Connection{Auth: "basic", Token: "t"}, "FL", "unknown auth"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := Connector{}.Tracker(tc.conn, tc.scope)
			if tc.err == "" {
				if err != nil || tr == nil || tr.Kind() != tracker.KindLinear {
					t.Fatalf("Tracker = %v, %v", tr, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
		})
	}
}

func TestConnectorTestNamesWhoActs(t *testing.T) {
	tests := []struct {
		name        string
		viewer, org string
		want        string
	}{
		{"person", "Ada", "Acme", "Authenticated as Ada in Acme"},
		{"app token without a person", "", "Acme", "Authenticated as Acme"},
		{"neither", "", "", "Authenticated as an unnamed account"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeLinear(t, func(c gqlCall) gqlReply {
				return gqlReply{Data: map[string]any{"viewer": map[string]any{"name": tc.viewer}, "organization": map[string]any{"name": tc.org}}}
			})
			got, err := testConnector(srv).Test(t.Context(), tokenConn())
			if err != nil || got != tc.want {
				t.Fatalf("Test = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestConnectorScopesPages(t *testing.T) {
	srv, calls := fakeLinear(t, func(c gqlCall) gqlReply {
		if c.Vars["after"] == nil {
			return gqlReply{Data: map[string]any{"teams": map[string]any{
				"nodes":    []map[string]any{{"key": "FL", "name": "Frankie"}},
				"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "c1"},
			}}}
		}
		return gqlReply{Data: map[string]any{"teams": map[string]any{
			"nodes":    []map[string]any{{"key": "OPS", "name": "Operations"}},
			"pageInfo": map[string]any{"hasNextPage": false},
		}}}
	})
	got, err := testConnector(srv).Scopes(t.Context(), tokenConn())
	if err != nil {
		t.Fatal(err)
	}
	want := []tracker.Scope{{Key: "FL", Name: "Frankie"}, {Key: "OPS", Name: "Operations"}}
	if !slices.Equal(got, want) {
		t.Errorf("Scopes = %v, want %v", got, want)
	}
	if len(*calls) != 2 || (*calls)[1].Vars["after"] != "c1" {
		t.Errorf("calls = %v, want a second page after c1", *calls)
	}
}

func TestConnectorOAuth(t *testing.T) {
	o := Connector{}.OAuth()
	if o.AuthorizeURL != "https://linear.app/oauth/authorize" || o.TokenURL != "https://api.linear.app/oauth/token" {
		t.Errorf("urls = %s, %s", o.AuthorizeURL, o.TokenURL)
	}
	if o.ScopeSeparator != "," || o.TokenJSON || o.Params.Get("actor") != "app" {
		t.Errorf("separator %q, tokenJSON %v, actor %q", o.ScopeSeparator, o.TokenJSON, o.Params.Get("actor"))
	}
	for _, s := range []string{"read", "write", "issues:create", "comments:create"} {
		if !slices.Contains(o.Scopes, s) {
			t.Errorf("scopes %v lack %s", o.Scopes, s)
		}
	}
	if slices.Contains(o.Scopes, "admin") {
		t.Error("admin is user-actor only and cannot go with actor=app")
	}
}

func TestConnectorAuthorizedKeepsTheConnection(t *testing.T) {
	conn := tracker.Connection{Auth: "oauth", Token: "t"}
	got, err := Connector{HTTP: http.DefaultClient}.Authorized(t.Context(), conn)
	if err != nil || got != conn {
		t.Fatalf("Authorized = %v, %v", got, err)
	}
}
