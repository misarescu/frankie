package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// A gateway that has just started, restarted or lost its database answers
// admin calls with errors that pass by themselves. Waiting for it costs a
// step minutes; failing the step costs the run.
const (
	readyDeadline = 5 * time.Minute
	readyMinWait  = time.Second
	readyMaxWait  = 30 * time.Second
)

// notReadyBodies are the phrases of a 500 whose cause is the gateway's
// database not being there (yet): its schema migration has not run, or the
// database is unreachable.
var notReadyBodies = []string{
	"does not exist in the current database",
	"can't reach database server",
	"cannot reach database server",
	"unable to connect to database",
	"connection pool timeout",
	"no database connection",
}

// NotReady says whether err means the gateway is not ready, and why. Anything
// else (401, 403, a 400 validation error, an exceeded budget) is a real
// answer and the caller must see it at once.
func NotReady(err error) (reason string, ok bool) {
	if err == nil || errors.Is(err, context.Canceled) {
		return "", false
	}
	var se *StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return fmt.Sprintf("status %d", se.Code), true
		case http.StatusInternalServerError:
			body := strings.ToLower(se.Body)
			for _, p := range notReadyBodies {
				if strings.Contains(body, p) {
					return "database not ready: " + p, true
				}
			}
		}
		return "", false
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused", true
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection dropped", true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "gateway address does not resolve", true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out", true
	}
	return "", false
}

// whenReady runs call until it succeeds or fails with an answer other than
// "not ready", waiting with exponential backoff for up to the ready window.
// onWait, when set, is told each wait (the activity heartbeats and logs it).
func (c *Client) whenReady(ctx context.Context, onWait func(reason string, wait time.Duration), call func() error) error {
	window, wait := readyDeadline, readyMinWait
	if c.readyWindow > 0 {
		window, wait = c.readyWindow, c.readyMin
	}
	start := time.Now()
	for {
		err := call()
		reason, notReady := NotReady(err)
		if !notReady {
			return err
		}
		if time.Since(start)+wait > window {
			return fmt.Errorf("gateway %s still not ready after %s (%s): %w", c.baseURL, time.Since(start).Round(time.Millisecond), reason, err)
		}
		if onWait != nil {
			onWait(reason, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, readyMaxWait)
	}
}
