package activities

import (
	"context"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/misarescu/frankie/internal/connectors/transient"
)

// withProviderWaits returns a context for calls to the git host that tells
// the activity about each wait the connector makes for a transient error: a
// log line, and a heartbeat so Temporal does not time the activity out while
// it waits. It is for activities that call the host and run under a heartbeat
// timeout or that may sit in a retry for a minute or more.
func withProviderWaits(ctx context.Context) context.Context {
	return transient.WithOnWait(ctx, func(reason string, wait time.Duration) {
		activity.GetLogger(ctx).Warn("waiting out a git host error", "reason", reason, "retryIn", wait)
		activity.RecordHeartbeat(ctx, "git host: "+reason)
	})
}
