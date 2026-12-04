package linear

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/tracker"
)

// gqlCall is one request a fake Linear received.
type gqlCall struct {
	Query string
	Vars  map[string]any
	Auth  string
}

// gqlReply is what the fake answers: data, or GraphQL errors.
type gqlReply struct {
	Data   any
	Errors []map[string]any
}

// fakeLinear serves h for every GraphQL request and records them.
func fakeLinear(t *testing.T, h func(c gqlCall) gqlReply) (*httptest.Server, *[]gqlCall) {
	t.Helper()
	var calls []gqlCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body: %v", err)
		}
		c := gqlCall{Query: req.Query, Vars: req.Variables, Auth: r.Header.Get("Authorization")}
		calls = append(calls, c)
		rep := h(c)
		body := map[string]any{"data": rep.Data}
		if rep.Errors != nil {
			body["errors"] = rep.Errors
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func instantRetry() transient.Policy {
	return transient.Policy{Min: time.Millisecond, After: func(time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		c <- time.Now()
		return c
	}}
}

func testConnector(srv *httptest.Server) Connector {
	return Connector{HTTP: srv.Client(), Endpoint: srv.URL, Retry: instantRetry()}
}

func tokenConn() tracker.Connection {
	return tracker.Connection{Kind: tracker.KindLinear, Auth: "token", Token: "lin_api_key"}
}

func TestClientAuthorizationHeader(t *testing.T) {
	tests := []struct {
		name string
		conn tracker.Connection
		want string
	}{
		{"api key is sent bare", tracker.Connection{Auth: "token", Token: "lin_api_x"}, "lin_api_x"},
		{"oauth token is a bearer", tracker.Connection{Auth: "oauth", Token: "tok"}, "Bearer tok"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := fakeLinear(t, func(gqlCall) gqlReply {
				return gqlReply{Data: map[string]any{"viewer": map[string]any{"name": "Ada"}, "organization": map[string]any{"name": "Acme"}}}
			})
			if _, err := testConnector(srv).Test(t.Context(), tc.conn); err != nil {
				t.Fatal(err)
			}
			if got := (*calls)[0].Auth; got != tc.want {
				t.Errorf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClientGraphQLErrorIsAPIError(t *testing.T) {
	srv, _ := fakeLinear(t, func(gqlCall) gqlReply {
		return gqlReply{Errors: []map[string]any{{"message": "Entity not found: Issue", "extensions": map[string]any{"code": "INPUT_ERROR"}}}}
	})
	c, err := testConnector(srv).client(tokenConn())
	if err != nil {
		t.Fatal(err)
	}
	err = c.do(t.Context(), `query { viewer { name } }`, nil, nil)
	var ae *APIError
	if !errors.As(err, &ae) || !ae.notFound() || ae.rateLimited() {
		t.Fatalf("err = %v, want a not-found APIError", err)
	}
}

func TestClientWaitsOutARateLimit(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Rate limit exceeded","extensions":{"code":"RATELIMITED"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
	}))
	defer srv.Close()
	c, _ := testConnector(srv).client(tokenConn())
	for _, query := range []string{`query { x }`, `mutation { y }`} {
		n.Store(0)
		var out struct{ OK bool }
		if err := c.do(t.Context(), query, nil, &out); err != nil || !out.OK {
			t.Errorf("%q: err = %v, ok = %v; want it repeated after the rate limit", query, err, out.OK)
		}
		if n.Load() != 2 {
			t.Errorf("%q: %d requests, want 2", query, n.Load())
		}
	}
}

func TestClientRepeatsAQueryAfterAServerErrorButNotAMutation(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
	}))
	defer srv.Close()
	c, _ := testConnector(srv).client(tokenConn())
	tests := []struct {
		query string
		more  bool
	}{{`query { x }`, true}, {`mutation { y }`, false}}
	for _, tc := range tests {
		n.Store(0)
		err := c.do(t.Context(), tc.query, nil, nil)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusBadGateway || !strings.Contains(ae.Error(), "bad gateway") {
			t.Fatalf("%q: err = %v", tc.query, err)
		}
		if (n.Load() > 1) != tc.more {
			t.Errorf("%q: %d requests, repeated = %v, want %v", tc.query, n.Load(), n.Load() > 1, tc.more)
		}
	}
}
