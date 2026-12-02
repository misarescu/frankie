package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const missingTable = `{"error":{"message":"The table public.LiteLLM_VerificationToken does not exist in the current database.","type":"internal_server_error"}}`

func TestNotReady(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"missing table", &StatusError{Code: 500, Body: missingTable}, true},
		{"database unreachable", &StatusError{Code: 500, Body: "Can't reach database server at `db:5432`"}, true},
		{"other 500", &StatusError{Code: 500, Body: `{"error":"boom"}`}, false},
		{"502", &StatusError{Code: 502}, true},
		{"503", &StatusError{Code: 503}, true},
		{"504", &StatusError{Code: 504}, true},
		{"401", &StatusError{Code: 401, Body: "bad key"}, false},
		{"403", &StatusError{Code: 403}, false},
		{"400 validation", &StatusError{Code: 400, Body: "budget too high"}, false},
		{"budget exceeded", &StatusError{Code: 400, Body: "ExceededBudget"}, false},
		{"connection refused", fmt.Errorf("gateway: /key/generate: %w", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), true},
		{"connection reset", fmt.Errorf("gateway: x: %w", syscall.ECONNRESET), true},
		{"eof", fmt.Errorf("gateway: x: %w", io.EOF), true},
		{"dns", fmt.Errorf("gateway: x: %w", &net.DNSError{Err: "no such host"}), true},
		{"context canceled", fmt.Errorf("gateway: x: %w", context.Canceled), false},
		{"unrelated", errors.New("encode failed"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := NotReady(tc.err); got != tc.want {
				t.Errorf("NotReady(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func newReadyClient(t *testing.T, url string, window time.Duration) *Client {
	t.Helper()
	c, err := New(url, "sk-master")
	if err != nil {
		t.Fatal(err)
	}
	c.readyWindow, c.readyMin = window, time.Millisecond
	return c
}

var keyReq = KeyRequest{RunID: "r", Models: []string{"m"}, MaxBudgetUSD: 1, TTL: time.Hour}

func TestCreateKeyWaitsForGateway(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			http.Error(w, missingTable, http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"key":"sk-run-1"}`))
	}))
	t.Cleanup(srv.Close)
	c := newReadyClient(t, srv.URL, 5*time.Second)
	var waits []string
	in := keyReq
	in.OnWait = func(reason string, _ time.Duration) { waits = append(waits, reason) }
	key, err := c.CreateKey(t.Context(), in)
	if err != nil || key != "sk-run-1" {
		t.Fatalf("CreateKey = %q, %v", key, err)
	}
	if calls.Load() != 3 || len(waits) != 2 || !strings.Contains(waits[0], "database not ready") {
		t.Errorf("calls = %d, waits = %v", calls.Load(), waits)
	}
}

func TestCreateKeyDoesNotWaitForARefusal(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "bad master key", http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	c := newReadyClient(t, srv.URL, 5*time.Second)
	in := keyReq
	in.OnWait = func(string, time.Duration) { t.Error("waited for a 401") }
	var se *StatusError
	if _, err := c.CreateKey(t.Context(), in); !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d", calls.Load())
	}
}

func TestCreateKeyGivesUpOnAGatewayThatStaysDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	c := newReadyClient(t, srv.URL, 50*time.Millisecond)
	_, err := c.CreateKey(t.Context(), keyReq)
	var se *StatusError
	if err == nil || !errors.As(err, &se) || se.Code != 503 || !strings.Contains(err.Error(), "gateway "+srv.URL+" still not ready") {
		t.Fatalf("err = %v", err)
	}
}
