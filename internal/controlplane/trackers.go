package controlplane

import (
	"net/http"
	"time"

	"github.com/misarescu/frankie/internal/connectors/jira"
	"github.com/misarescu/frankie/internal/connectors/linear"
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
)

// trackerCallTimeout bounds one request to a tracker's API; the connectors
// also retry a rate limit or a passing error within their own policy.
const trackerCallTimeout = 30 * time.Second

// trackerConnectors is the connector of each tracker connection kind the
// control plane can reach (D213, D241). A project that names a connection
// whose kind has none reports it (trackerconn.ErrNoConnector) instead of
// falling back to its git host.
func trackerConnectors() map[tracker.Kind]tracker.Connector {
	hc := &http.Client{Timeout: trackerCallTimeout}
	return map[tracker.Kind]tracker.Connector{
		tracker.KindJira:   jira.New(jira.Options{HTTPClient: hc}),
		tracker.KindLinear: linear.Connector{HTTP: hc},
	}
}

// newTrackerResolver finds each project's tracker: the connection and scope it
// names through conns (nil without the credentials key, when no project can
// name one), else its primary repository's git host (D213 (1), D230).
func newTrackerResolver(st *store.Store, hosts *router.Router, conns *trackerconn.Service) tracker.Resolver {
	r := &tracker.HostResolver{Repos: st, Hosts: hosts}
	if conns != nil {
		r.Named = &trackerconn.Resolver{Service: conns}
	}
	return r
}
