package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/tracker"
)

// atlassianAPI is where OAuth calls go: https://api.atlassian.com/ex/jira/<cloud id>.
const atlassianAPI = "https://api.atlassian.com"

// Options adjusts a Connector; the zero value is production behaviour.
type Options struct {
	// HTTPClient makes every request; nil means a client with a 30 s timeout.
	HTTPClient *http.Client
	// APIBase replaces https://api.atlassian.com (OAuth calls and the
	// accessible-resources lookup), for tests.
	APIBase string
	// Statuses overrides, per Frankie status ("running", "merged",
	// "released", "canceled"), the name of the Jira status a write-back moves
	// an issue to (D233 (3), `tracker.statuses`).
	Statuses map[string]string
	// Retry bounds the waiting out of a transient error.
	Retry transient.Policy
}

func (o Options) httpClient() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (o Options) apiBase() string {
	if o.APIBase != "" {
		return strings.TrimRight(o.APIBase, "/")
	}
	return atlassianAPI
}

// client talks to one Jira site with one connection's credentials.
type client struct {
	base  string // https://<site>.atlassian.net or https://api.atlassian.com/ex/jira/<cloud id>
	site  string // the site's web URL, for issue links
	auth  string // Authorization header value
	http  *http.Client
	retry transient.Policy
}

func newClient(conn tracker.Connection, o Options) (*client, error) {
	c := &client{http: o.httpClient(), retry: o.Retry, site: strings.TrimRight(conn.BaseURL, "/")}
	switch conn.Auth {
	case "oauth":
		if conn.CloudID == "" {
			return nil, errors.New("jira: an OAuth connection needs its cloud ID (authorize it first)")
		}
		if conn.Token == "" {
			return nil, errors.New("jira: an OAuth connection needs an access token")
		}
		c.base = o.apiBase() + "/ex/jira/" + url.PathEscape(conn.CloudID)
		c.auth = "Bearer " + conn.Token
	case "token", "":
		if conn.BaseURL == "" {
			return nil, errors.New("jira: a token connection needs the site URL (https://<site>.atlassian.net)")
		}
		if conn.Username == "" || conn.Token == "" {
			return nil, errors.New("jira: a token connection needs the account email and an API token")
		}
		c.base = c.site
		c.auth = basicAuth(conn.Username, conn.Token)
	default:
		return nil, fmt.Errorf("jira: unknown auth %q", conn.Auth)
	}
	return c, nil
}

func basicAuth(user, token string) string {
	req := http.Request{Header: http.Header{}}
	req.SetBasicAuth(user, token)
	return req.Header.Get("Authorization")
}

// APIError is a non-2xx answer from Jira.
type APIError struct {
	Status  int
	Message string
	Header  http.Header
	Body    string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("jira: status %d", e.Status)
	}
	return fmt.Sprintf("jira: status %d: %s", e.Status, e.Message)
}

// StatusCode is the HTTP status of the answer.
func (e *APIError) StatusCode() int { return e.Status }

func apiError(resp *http.Response, body []byte) *APIError {
	e := &APIError{Status: resp.StatusCode, Header: resp.Header, Body: string(body)}
	var j struct {
		ErrorMessages []string          `json:"errorMessages"`
		Errors        map[string]string `json:"errors"`
		Message       string            `json:"message"`
	}
	if json.Unmarshal(body, &j) == nil {
		var parts []string
		parts = append(parts, j.ErrorMessages...)
		keys := make([]string, 0, len(j.Errors))
		for k := range j.Errors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			parts = append(parts, k+": "+j.Errors[k])
		}
		if j.Message != "" {
			parts = append(parts, j.Message)
		}
		e.Message = strings.Join(parts, "; ")
	}
	if e.Message == "" {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		e.Message = msg
	}
	return e
}

// do sends a JSON request to path (relative to the site's base, with its
// query) and decodes a 2xx answer into out when out is not nil. A transient
// failure is waited out, as the git host connectors do (transient).
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("jira: encode %s: %w", path, err)
		}
	}
	backoff := c.retry.Begin(ctx, transient.IsWrite(method))
	for {
		data, err := c.once(ctx, method, c.base+path, raw)
		if err == nil {
			if out != nil && len(bytes.TrimSpace(data)) > 0 {
				if err := json.Unmarshal(data, out); err != nil {
					return fmt.Errorf("jira: decode %s: %w", path, err)
				}
			}
			return nil
		}
		d, again := c.classify(method, err)
		if !again || !backoff.Wait(ctx, d) {
			return err
		}
	}
}

func (c *client) classify(method string, err error) (transient.Decision, bool) {
	var ae *APIError
	if errors.As(err, &ae) {
		return transient.ClassifyStatus(method, ae.Status, ae.Header, ae.Body)
	}
	return transient.ClassifyTransport(method, err)
}

func (c *client) once(ctx context.Context, method, target string, raw []byte) ([]byte, error) {
	var rd io.Reader
	if raw != nil {
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, fmt.Errorf("jira: %w", err)
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jira: %s %s: %w", method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("jira: read %s: %w", req.URL.Path, err)
	}
	if resp.StatusCode/100 != 2 {
		return data, apiError(resp, data)
	}
	return data, nil
}

// isStatus reports whether err is a Jira answer with one of the statuses.
func isStatus(err error, statuses ...int) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, s := range statuses {
		if ae.Status == s {
			return true
		}
	}
	return false
}
