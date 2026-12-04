package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
)

// DefaultEndpoint is Linear's GraphQL API.
const DefaultEndpoint = "https://api.linear.app/graphql"

// maxResponseBytes bounds what one answer may weigh.
const maxResponseBytes = 8 << 20

// GraphQLError is one entry of a GraphQL response's "errors".
type GraphQLError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code                   string `json:"code"`
		Type                   string `json:"type"`
		UserPresentableMessage string `json:"userPresentableMessage"`
	} `json:"extensions"`
}

// APIError is a failed Linear call: a non-2xx answer, or a 2xx one carrying
// GraphQL errors.
type APIError struct {
	Status int
	Errors []GraphQLError
	// Body is the start of the answer when it is not a GraphQL error list.
	Body   string
	Header http.Header
}

func (e *APIError) Error() string {
	if len(e.Errors) > 0 {
		msgs := make([]string, 0, len(e.Errors))
		for _, g := range e.Errors {
			msgs = append(msgs, g.Message)
		}
		return fmt.Sprintf("linear: %s", strings.Join(msgs, "; "))
	}
	return fmt.Sprintf("linear: status %d: %s", e.Status, e.Body)
}

// rateLimited says Linear refused the call for its rate or complexity budget.
func (e *APIError) rateLimited() bool {
	if e.Status == http.StatusTooManyRequests {
		return true
	}
	for _, g := range e.Errors {
		if g.Extensions.Code == "RATELIMITED" {
			return true
		}
	}
	return false
}

// notFound says the entity a call named does not exist (or is not visible).
func (e *APIError) notFound() bool {
	for _, g := range e.Errors {
		text := strings.ToLower(g.Message + " " + g.Extensions.UserPresentableMessage)
		if strings.Contains(text, "entity not found") || strings.Contains(text, "could not find") {
			return true
		}
	}
	return false
}

// client sends GraphQL requests with one connection's credentials.
type client struct {
	http     *http.Client
	endpoint string
	// authorization is the Authorization header: the bare key for a personal
	// API key, "Bearer <token>" for an OAuth token.
	authorization string
	retry         transient.Policy
}

func isMutation(query string) bool {
	return strings.HasPrefix(strings.TrimSpace(query), "mutation")
}

// do sends one query or mutation and decodes its data into out (when not
// nil). A rate limit is waited out, a passing server error too when the call
// is a query (transient); a mutation that may have run is never repeated.
func (c *client) do(ctx context.Context, query string, vars map[string]any, out any) error {
	payload, err := json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{query, vars})
	if err != nil {
		return fmt.Errorf("linear: encode request: %w", err)
	}
	write := isMutation(query)
	method := http.MethodGet // a query is safe to send twice
	if write {
		method = http.MethodPost
	}
	backoff := c.retry.Begin(ctx, write)
	for {
		err := c.once(ctx, payload, out)
		if err == nil {
			return nil
		}
		d, again := c.classify(method, err)
		if !again || !backoff.Wait(ctx, d) {
			return err
		}
	}
}

func (c *client) once(ctx context.Context, payload []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("linear: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.authorization)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("linear: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("linear: read answer: %w", err)
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []GraphQLError  `json:"errors"`
	}
	decodeErr := json.Unmarshal(raw, &envelope)
	if len(envelope.Errors) > 0 {
		return &APIError{Status: resp.StatusCode, Errors: envelope.Errors, Header: resp.Header}
	}
	if resp.StatusCode/100 != 2 {
		body := string(raw)
		if len(body) > 300 {
			body = body[:300]
		}
		return &APIError{Status: resp.StatusCode, Body: body, Header: resp.Header}
	}
	if decodeErr != nil {
		return fmt.Errorf("linear: decode answer: %w", decodeErr)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("linear: decode data: %w", err)
	}
	return nil
}

// classify says whether err of a call with method is worth repeating.
func (c *client) classify(method string, err error) (transient.Decision, bool) {
	var ae *APIError
	if asAPIError(err, &ae) {
		if ae.rateLimited() {
			return transient.Decision{Reason: "rate limited", After: resetAfter(ae.Header, time.Now())}, true
		}
		if len(ae.Errors) == 0 {
			return transient.ClassifyStatus(method, ae.Status, ae.Header, ae.Body)
		}
		return transient.Decision{}, false
	}
	return transient.ClassifyTransport(method, err)
}

// resetAfter reads Linear's X-RateLimit-Requests-Reset (epoch milliseconds);
// zero when absent.
func resetAfter(h http.Header, now time.Time) time.Duration {
	ms, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Requests-Reset")), 10, 64)
	if err != nil {
		return transient.RetryAfter(h, now)
	}
	return max(time.UnixMilli(ms).Sub(now), 0)
}
