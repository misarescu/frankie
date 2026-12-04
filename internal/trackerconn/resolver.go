package trackerconn

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// Resolver finds the tracker of a project that names a tracker connection
// (D213 (1), D237): the project's connection and scope turned into a
// connector's Tracker, with the OAuth access token refreshed before it expires
// and the status names of the project's config applied (D233 (3)). It is the
// tracker.Named of the control plane's tracker.HostResolver.
type Resolver struct {
	Service *Service
}

var _ tracker.Named = (*Resolver)(nil)

// ForProject returns the project's tracker, or ok false when it names none and
// takes its issues from its primary repository's host. A connection that needs
// to be authorized again is ErrNeedsReauth or ErrNotAuthorized, and a kind
// without a registered connector ErrNoConnector, so a caller reports why the
// project's issues cannot be reached instead of reading its repository's
// host as the tracker.
func (r *Resolver) ForProject(ctx context.Context, projectID uuid.UUID) (tracker.Tracker, bool, error) {
	pt, err := r.Service.Store.GetProjectTracker(ctx, projectID)
	if err != nil {
		return nil, false, fmt.Errorf("trackerconn: project tracker: %w", err)
	}
	if pt.ConnectionID == nil {
		return nil, false, nil
	}
	conn, err := r.Service.Connection(ctx, *pt.ConnectionID)
	if err != nil {
		return nil, false, err
	}
	c, err := r.Service.Connector(conn.Kind)
	if err != nil {
		return nil, false, err
	}
	t, err := c.Tracker(conn, pt.Scope)
	if err != nil {
		return nil, false, fmt.Errorf("trackerconn: %s tracker of %s: %w", conn.Kind, pt.Scope, err)
	}
	if namer, ok := t.(tracker.StatusNamer); ok {
		if names := statusNames(pt.Statuses); len(names) > 0 {
			t = namer.WithStatusNames(names)
		}
	}
	return t, true, nil
}

// statusNames maps the config's start, complete and cancel to the statuses
// Frankie writes them at.
func statusNames(names map[string]string) map[domain.IssueStatus]string {
	out := make(map[domain.IssueStatus]string, len(names))
	for key, status := range map[string]domain.IssueStatus{"start": domain.IssueRunning, "complete": domain.IssueMerged, "cancel": domain.IssueCanceled} {
		if n := names[key]; n != "" {
			out[status] = n
		}
	}
	return out
}
