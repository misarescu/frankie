package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/misarescu/frankie/internal/store"
)

// getStepMetrics serves GET /api/metrics/steps?project=<name>&since=<RFC3339>
// &until=<RFC3339>: the project's agent steps created in the window, with the
// startup times, node and usage the density measurements read (M21, D277).
// until defaults to now; since is required.
func (s *Server) getStepMetrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, err := time.Parse(time.RFC3339, q.Get("since"))
	if err != nil {
		http.Error(w, "since must be an RFC 3339 time", http.StatusBadRequest)
		return
	}
	until := time.Now()
	if v := q.Get("until"); v != "" {
		if until, err = time.Parse(time.RFC3339, v); err != nil {
			http.Error(w, "until must be an RFC 3339 time", http.StatusBadRequest)
			return
		}
	}
	p, err := s.Store.GetProjectByName(r.Context(), q.Get("project"))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown project", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	steps, err := s.Store.ListAgentStepMetrics(r.Context(), p.ID, since, until)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(steps)
}
