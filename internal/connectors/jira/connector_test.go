package jira

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/tracker"
)

func TestConnectorTrackerNeedsScope(t *testing.T) {
	if _, err := New(Options{}).Tracker(tracker.Connection{Auth: "token", BaseURL: "https://x", Username: "a", Token: "t"}, " "); err == nil {
		t.Error("an empty project key should be refused")
	}
	tr, err := New(Options{}).Tracker(tracker.Connection{Auth: "token", BaseURL: "https://x", Username: "a", Token: "t"}, "FS")
	if err != nil || tr.Kind() != tracker.KindJira || tr.Scope() != "FS" {
		t.Fatalf("tracker %v, %v", tr, err)
	}
	if c := tr.Capabilities(); !c.SubIssues || !c.Blockers || !c.BodyUpdate || !c.OwnKeys || !c.Filter {
		t.Errorf("capabilities = %+v", c)
	}
}

func TestConnectorTest(t *testing.T) {
	conn := testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/myself" {
			t.Errorf("path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"displayName":"Mihai"}`))
	}))
	got, err := New(Options{}).Test(context.Background(), conn)
	if err != nil || got != "Authenticated as Mihai" {
		t.Errorf("Test = %q, %v", got, err)
	}
}

func TestConnectorTestBadCredentials(t *testing.T) {
	conn := testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	if _, err := New(Options{}).Test(context.Background(), conn); !isStatus(err, 401) {
		t.Errorf("err = %v", err)
	}
}

func TestConnectorScopesPages(t *testing.T) {
	conn := testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("startAt") == "0" {
			_, _ = w.Write([]byte(`{"values":[{"key":"FS","name":"Factory"},{"key":"OPS","name":"Ops"}],"isLast":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"values":[{"key":"X","name":"Ex"}],"isLast":true}`))
	}))
	got, err := New(Options{}).Scopes(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != (tracker.Scope{Key: "FS", Name: "Factory"}) || got[2].Key != "X" {
		t.Errorf("scopes = %+v", got)
	}
}

func TestConnectorOAuth(t *testing.T) {
	o := New(Options{}).OAuth()
	if o.AuthorizeURL != "https://auth.atlassian.com/authorize" || o.TokenURL != "https://auth.atlassian.com/oauth/token" || !o.TokenJSON || o.ScopeSeparator != " " {
		t.Errorf("oauth = %+v", o)
	}
	if o.Params.Get("audience") != "api.atlassian.com" || o.Params.Get("prompt") != "consent" {
		t.Errorf("params = %v", o.Params)
	}
	want := "read:jira-work write:jira-work read:jira-user manage:jira-webhook offline_access"
	if got := strings.Join(o.Scopes, o.ScopeSeparator); got != want {
		t.Errorf("scopes = %q", got)
	}
}

func TestConnectorAuthorized(t *testing.T) {
	const sites = `[
		{"id":"conf-1","url":"https://other.atlassian.net","scopes":["read:confluence-content.all"]},
		{"id":"cloud-a","url":"https://a.atlassian.net","scopes":["read:jira-work"]},
		{"id":"cloud-b","url":"https://b.atlassian.net/","scopes":["read:jira-work","write:jira-work"]}]`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token/accessible-resources" || r.Header.Get("Authorization") != "Bearer acc" {
			t.Errorf("request %s %v", r.URL.Path, r.Header)
		}
		_, _ = w.Write([]byte(sites))
	}))
	defer api.Close()
	c := New(Options{APIBase: api.URL})
	tests := []struct {
		name    string
		baseURL string
		wantID  string
		wantURL string
		wantErr bool
	}{
		{"first Jira site", "", "cloud-a", "https://a.atlassian.net", false},
		{"matching base URL", "https://B.atlassian.net", "cloud-b", "https://b.atlassian.net", false},
		{"base URL not reachable", "https://c.atlassian.net", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.Authorized(context.Background(), tracker.Connection{Auth: "oauth", Token: "acc", BaseURL: tt.baseURL})
			if (err != nil) != tt.wantErr || got.CloudID != tt.wantID || (!tt.wantErr && got.BaseURL != tt.wantURL) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestConnectorAuthorizedNoJiraSite(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "c", "url": "https://c", "scopes": []string{"read:confluence-content.all"}}})
	}))
	defer api.Close()
	if _, err := New(Options{APIBase: api.URL}).Authorized(context.Background(), tracker.Connection{Token: "acc"}); err == nil {
		t.Error("a token that reaches no Jira site should be refused")
	}
}

func TestOAuthTrackerUsesGateway(t *testing.T) {
	var path string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"displayName":"App"}`))
	}))
	defer api.Close()
	c := New(Options{APIBase: api.URL})
	got, err := c.Test(context.Background(), tracker.Connection{Auth: "oauth", Token: "acc", CloudID: "cid"})
	if err != nil || got != "Authenticated as App" || path != "/ex/jira/cid/rest/api/3/myself" {
		t.Errorf("got %q %v at %s", got, err, path)
	}
}
