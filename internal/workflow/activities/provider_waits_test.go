package activities

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/misarescu/frankie/internal/connectors/github"
)

// A wait for a git host's transient error heartbeats, so an activity under a
// heartbeat timeout is not timed out while the connector backs off.
func TestWithProviderWaitsHeartbeatsEachWait(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("abc123\n"))
	}))
	defer srv.Close()
	client := github.NewClient("pat", srv.URL)

	var s testsuite.WorkflowTestSuite
	env := s.NewTestActivityEnvironment()
	resolve := func(ctx context.Context) (string, error) {
		return client.ResolveRef(withProviderWaits(ctx), "o/r", "main")
	}
	env.RegisterActivityWithOptions(resolve, activity.RegisterOptions{Name: "resolve"})
	var beats []converter.EncodedValues
	env.SetOnActivityHeartbeatListener(func(_ *activity.Info, details converter.EncodedValues) { beats = append(beats, details) })

	val, err := env.ExecuteActivity("resolve")
	if err != nil {
		t.Fatal(err)
	}
	var sha string
	if err := val.Get(&sha); err != nil || sha != "abc123" {
		t.Fatalf("sha = %q, err = %v", sha, err)
	}
	if len(beats) != 1 {
		t.Errorf("heartbeats = %v, want one for the one wait", beats)
	}
}
