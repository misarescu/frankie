// Package transient is how the git host connectors wait out a host's passing
// errors: a 500 that clears in seconds, a secondary rate limit, a dropped
// connection. A step that fails on one costs the whole run; waiting costs
// seconds. It decides what is worth repeating (only what cannot do harm twice)
// and how long to wait, and it tells the caller's activity about each wait so
// the activity can heartbeat.
package transient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultMin         = time.Second
	defaultMax         = 30 * time.Second
	defaultReadWindow  = time.Minute
	defaultWriteWindow = 3 * time.Minute
	// unspecifiedRateLimitWait is GitHub's advice for a secondary rate limit
	// that names no Retry-After: wait at least a minute.
	unspecifiedRateLimitWait = time.Minute
	// deadlineMargin is left for the caller to report a failure that outlasts
	// the waiting, when the context has a deadline (an activity's timeout).
	deadlineMargin = 5 * time.Second
)

// Policy bounds the waiting. The zero value uses the defaults: waits of 1 s
// doubling to 30 s, up to a minute in all for a read (callers poll anyway) and
// 3 minutes for a write.
type Policy struct {
	Min, Max                time.Duration
	ReadWindow, WriteWindow time.Duration
	// After returns a channel that fires after d; tests replace it.
	After func(d time.Duration) <-chan time.Time
}

// Decision says why a failed request is worth repeating, and for how long the
// host asked to wait (zero: back off as usual).
type Decision struct {
	Reason string
	After  time.Duration
}

// IsWrite says whether a method changes something, which gets the longer window.
func IsWrite(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

// idempotent methods may be sent again after an answer or a failure that does
// not say whether the first got through: a second PUT or DELETE leaves what
// the first left. The caller of a PUT that is not naturally idempotent (a
// merge) guards it, e.g. by reading the state again.
func idempotent(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// ClassifyStatus says whether a non-2xx answer is worth repeating. A rate
// limit (429, or a 403 naming a secondary rate limit or a Retry-After) was
// refused before it ran, so any method may be repeated. A 500, 502, 503 or 504
// may have run, so only an idempotent method is. Anything else is a real answer.
func ClassifyStatus(method string, status int, header http.Header, body string) (Decision, bool) {
	switch status {
	case http.StatusTooManyRequests:
		return Decision{Reason: "rate limited", After: RetryAfter(header, time.Now())}, true
	case http.StatusForbidden:
		after := RetryAfter(header, time.Now())
		text := strings.ToLower(body)
		switch {
		case strings.Contains(text, "secondary rate limit"), strings.Contains(text, "abuse detection"):
			if after == 0 {
				after = unspecifiedRateLimitWait
			}
			return Decision{Reason: "secondary rate limit", After: after}, true
		case after > 0:
			return Decision{Reason: "rate limited", After: after}, true
		}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if idempotent(method) {
			return Decision{Reason: "status " + strconv.Itoa(status), After: RetryAfter(header, time.Now())}, true
		}
	}
	return Decision{}, false
}

// ClassifyTransport says whether a failure to get any answer is worth
// repeating. A DNS failure or refused connection never reached the host, so
// any method may be repeated; a dropped connection, EOF or timeout may have
// run, so only an idempotent method.
func ClassifyTransport(method string, err error) (Decision, bool) {
	if err == nil || errors.Is(err, context.Canceled) {
		return Decision{}, false
	}
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.As(err, &dns):
		return Decision{Reason: "address does not resolve"}, true
	case errors.Is(err, syscall.ECONNREFUSED), errors.As(err, &op) && op.Op == "dial":
		return Decision{Reason: "connection refused"}, true
	}
	if !idempotent(method) {
		return Decision{}, false
	}
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return Decision{Reason: "connection dropped"}, true
	case errors.As(err, &ne) && ne.Timeout():
		return Decision{Reason: "timed out"}, true
	}
	return Decision{}, false
}

// RetryAfter reads a Retry-After header, seconds or an HTTP date; zero when
// absent or unreadable.
func RetryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return max(time.Duration(secs)*time.Second, 0)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

type onWaitKey struct{}

// WithOnWait returns a context whose requests tell fn about each wait before
// it starts, with why and for how long. An activity uses it to heartbeat.
func WithOnWait(ctx context.Context, fn func(reason string, wait time.Duration)) context.Context {
	return context.WithValue(ctx, onWaitKey{}, fn)
}

// Backoff is the waiting of one request.
type Backoff struct {
	p       Policy
	onWait  func(string, time.Duration)
	next    time.Duration
	window  time.Duration
	elapsed time.Duration
}

// Begin starts the waiting of one request; write picks the longer window.
func (p Policy) Begin(ctx context.Context, write bool) *Backoff {
	b := &Backoff{p: p, next: p.Min, window: p.ReadWindow}
	if b.next <= 0 {
		b.next = defaultMin
	}
	if b.p.Max <= 0 {
		b.p.Max = defaultMax
	}
	if write {
		b.window = p.WriteWindow
		if b.window <= 0 {
			b.window = defaultWriteWindow
		}
	} else if b.window <= 0 {
		b.window = defaultReadWindow
	}
	if b.p.After == nil {
		b.p.After = time.After
	}
	b.onWait, _ = ctx.Value(onWaitKey{}).(func(string, time.Duration))
	return b
}

// Wait sleeps before the next attempt and reports whether to make it. It
// returns false, without sleeping, when the wait the host asks for or the
// backoff would pass the window or the context's deadline, and false when the
// context ends first.
func (b *Backoff) Wait(ctx context.Context, d Decision) bool {
	wait := b.next
	if d.After > 0 {
		wait = d.After
	}
	if b.elapsed+wait > b.window {
		return false
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < wait+deadlineMargin {
		return false
	}
	if b.onWait != nil {
		b.onWait(d.Reason, wait)
	}
	select {
	case <-ctx.Done():
		return false
	case <-b.p.After(wait):
	}
	b.elapsed += wait
	b.next = min(b.next*2, b.p.Max)
	return true
}
