package jira

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/tracker"
)

// fastRetry makes waiting out a transient error instant.
var fastRetry = transient.Policy{Min: time.Millisecond, Max: time.Millisecond, After: func(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	c <- time.Now()
	return c
}}

// testConn serves h as a Jira site and returns a token connection to it.
func testConn(t *testing.T, h http.Handler) tracker.Connection {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return tracker.Connection{Kind: tracker.KindJira, Auth: "token", BaseURL: srv.URL, Username: "me@example.test", Token: "tok"}
}

func testTracker(t *testing.T, h http.Handler) *Tracker {
	t.Helper()
	tr, err := New(Options{Retry: fastRetry}).Tracker(testConn(t, h), "FS")
	if err != nil {
		t.Fatal(err)
	}
	return tr.(*Tracker)
}

func TestNewClientAuth(t *testing.T) {
	tests := []struct {
		name     string
		conn     tracker.Connection
		wantBase string
		wantAuth string
		wantErr  string
	}{
		{"token", tracker.Connection{Auth: "token", BaseURL: "https://x.atlassian.net/", Username: "a@b.test", Token: "t"},
			"https://x.atlassian.net", "Basic YUBiLnRlc3Q6dA==", ""},
		{"oauth", tracker.Connection{Auth: "oauth", BaseURL: "https://x.atlassian.net", CloudID: "cid-1", Token: "acc"},
			"https://api.atlassian.com/ex/jira/cid-1", "Bearer acc", ""},
		{"token without site", tracker.Connection{Auth: "token", Username: "a", Token: "t"}, "", "", "site URL"},
		{"token without email", tracker.Connection{Auth: "token", BaseURL: "https://x", Token: "t"}, "", "", "email"},
		{"oauth without cloud id", tracker.Connection{Auth: "oauth", Token: "t"}, "", "", "cloud ID"},
		{"unknown auth", tracker.Connection{Auth: "magic"}, "", "", "unknown auth"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := newClient(tt.conn, Options{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.base != tt.wantBase || c.auth != tt.wantAuth {
				t.Errorf("base %q auth %q, want %q %q", c.base, c.auth, tt.wantBase, tt.wantAuth)
			}
		})
	}
}

func TestClientSendsCredentialsAndJSON(t *testing.T) {
	var got *http.Request
	c, err := newClient(testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"ok":true}`))
	})), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ OK bool }
	if err := c.do(context.Background(), "POST", "/rest/api/3/x", map[string]int{"a": 1}, &out); err != nil {
		t.Fatal(err)
	}
	user, pass, _ := got.BasicAuth()
	if user != "me@example.test" || pass != "tok" || got.Header.Get("Content-Type") != "application/json" || got.Header.Get("Accept") != "application/json" || !out.OK {
		t.Errorf("request %v %+v", got.Header, out)
	}
}

func TestClientAPIErrorMessage(t *testing.T) {
	c, err := newClient(testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"errorMessages":["bad thing"],"errors":{"parent":"cannot be set","summary":"required"}}`))
	})), Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = c.do(context.Background(), "POST", "/x", nil, nil)
	if !isStatus(err, 400) || err.Error() != "jira: status 400: bad thing; parent: cannot be set; summary: required" {
		t.Errorf("err = %v", err)
	}
}

func TestClientWaitsOutTransientErrors(t *testing.T) {
	var calls int
	tests := []struct {
		name      string
		method    string
		fail      int
		wantCalls int
		wantErr   bool
	}{
		{"rate limited GET", "GET", 429, 2, false},
		{"rate limited POST", "POST", 429, 2, false},
		{"503 on a GET", "GET", 503, 2, false},
		{"503 on a POST is not repeated", "POST", 503, 1, true},
		{"404 is an answer", "GET", 404, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls = 0
			c, err := newClient(testConn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(tt.fail)
					return
				}
				_, _ = w.Write([]byte(`{}`))
			})), Options{Retry: fastRetry})
			if err != nil {
				t.Fatal(err)
			}
			err = c.do(context.Background(), tt.method, "/x", nil, nil)
			if (err != nil) != tt.wantErr || calls != tt.wantCalls {
				t.Errorf("err %v after %d calls, want error %v after %d", err, calls, tt.wantErr, tt.wantCalls)
			}
		})
	}
}
