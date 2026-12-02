package transient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestClassifyStatus(t *testing.T) {
	retryAfter := http.Header{"Retry-After": {"7"}}
	for _, tt := range []struct {
		name   string
		method string
		status int
		header http.Header
		body   string
		want   bool
		after  time.Duration
	}{
		{"500 on GET", "GET", 500, nil, "", true, 0},
		{"500 on PUT", "PUT", 500, nil, "", true, 0},
		{"500 on POST is not repeated", "POST", 500, nil, "", false, 0},
		{"503 on PATCH is not repeated", "PATCH", 503, nil, "", false, 0},
		{"502 on GET", "GET", 502, nil, "bad gateway", true, 0},
		{"429 on POST", "POST", 429, retryAfter, "", true, 7 * time.Second},
		{"secondary rate limit without Retry-After", "POST", 403, nil, "You have exceeded a secondary rate limit.", true, time.Minute},
		{"403 with Retry-After", "GET", 403, retryAfter, "", true, 7 * time.Second},
		{"plain 403", "GET", 403, nil, "Resource not accessible", false, 0},
		{"401", "GET", 401, nil, "", false, 0},
		{"404", "GET", 404, nil, "", false, 0},
		{"422", "PUT", 422, nil, "", false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, ok := ClassifyStatus(tt.method, tt.status, tt.header, tt.body)
			if ok != tt.want || d.After != tt.after {
				t.Errorf("= %+v, %v; want retry %v after %s", d, ok, tt.want, tt.after)
			}
		})
	}
}

func TestClassifyTransport(t *testing.T) {
	dns := &net.DNSError{Err: "no such host"}
	dial := &net.OpError{Op: "dial", Err: errors.New("refused")}
	reset := &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}
	for _, tt := range []struct {
		name   string
		method string
		err    error
		want   bool
	}{
		{"dns on POST", "POST", dns, true},
		{"dial on POST", "POST", dial, true},
		{"EOF on GET", "GET", io.EOF, true},
		{"EOF on POST", "POST", io.EOF, false},
		{"unexpected EOF on PUT", "PUT", io.ErrUnexpectedEOF, true},
		{"read error is not known to be a reset", "GET", reset, false},
		{"canceled", "GET", context.Canceled, false},
		{"tls", "GET", errors.New("tls: bad certificate"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok := ClassifyTransport(tt.method, tt.err); ok != tt.want {
				t.Errorf("retry = %v, want %v", ok, tt.want)
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"":                              0,
		"12":                            12 * time.Second,
		"junk":                          0,
		"Wed, 02 Dec 2026 03:00:30 GMT": 30 * time.Second,
		"Wed, 02 Dec 2026 02:59:00 GMT": 0,
	} {
		if got := RetryAfter(http.Header{"Retry-After": {in}}, now); got != want {
			t.Errorf("RetryAfter(%q) = %s, want %s", in, got, want)
		}
	}
}

func fakePolicy(waits *[]time.Duration) Policy {
	return Policy{Min: time.Second, Max: 4 * time.Second, ReadWindow: 10 * time.Second, WriteWindow: 20 * time.Second,
		After: func(d time.Duration) <-chan time.Time {
			*waits = append(*waits, d)
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		}}
}

func TestBackoffDoublesToMaxAndStopsAtWindow(t *testing.T) {
	var waits []time.Duration
	b := fakePolicy(&waits).Begin(t.Context(), false)
	for b.Wait(t.Context(), Decision{Reason: "x"}) {
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if len(waits) != 3 || waits[0] != want[0] || waits[1] != want[1] || waits[2] != want[2] {
		t.Errorf("waits = %v, want %v (next 4s would pass the 10s read window)", waits, want)
	}
}

func TestBackoffHonorsHostWaitAndRefusesOneBeyondTheWindow(t *testing.T) {
	var waits []time.Duration
	b := fakePolicy(&waits).Begin(t.Context(), true)
	if !b.Wait(t.Context(), Decision{After: 15 * time.Second}) || waits[0] != 15*time.Second {
		t.Fatalf("waits = %v", waits)
	}
	if b.Wait(t.Context(), Decision{After: 15 * time.Second}) {
		t.Error("waited past the write window")
	}
}

func TestBackoffTellsOnWaitAndStopsAtADeadline(t *testing.T) {
	var waits []time.Duration
	var told []string
	ctx := WithOnWait(t.Context(), func(reason string, _ time.Duration) { told = append(told, reason) })
	b := fakePolicy(&waits).Begin(ctx, false)
	if !b.Wait(ctx, Decision{Reason: "status 500"}) || len(told) != 1 || told[0] != "status 500" {
		t.Errorf("told = %v", told)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if b.Wait(short, Decision{}) {
		t.Error("waited although the deadline is closer than the wait and its margin")
	}
}
