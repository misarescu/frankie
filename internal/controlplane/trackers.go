package controlplane

import (
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
)

// trackerConnectors is the connector of each tracker connection kind the
// control plane can reach (D213). The Jira and Linear connectors add one line
// each here as they land; a project that names a connection whose kind has none
// reports it (trackerconn.ErrNoConnector) instead of falling back to its git host.
func trackerConnectors() map[tracker.Kind]tracker.Connector {
	return map[tracker.Kind]tracker.Connector{}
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
