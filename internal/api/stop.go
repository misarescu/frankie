package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// Canceler cancels a run's workflow (D226); nil when the control plane runs
// without Temporal. The Temporal client is one.
type Canceler interface {
	CancelWorkflow(ctx context.Context, workflowID, runID string) error
}

// stopResponse lists the issues stopped (D226).
type stopResponse struct {
	Stopped []string `json:"stopped"`
}

// stopIssues stops running issues (D226): POST /api/issues/stop {keys}. Each
// issue's run is canceled and ends canceled, the issue goes back to ready and
// the scheduler leaves it until someone starts it again. An issue that is not
// running is refused with 409 and none are stopped.
func (s *Server) stopIssues(w http.ResponseWriter, r *http.Request) {
	var req startRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Keys) == 0 || len(req.Keys) > maxStartKeys {
		http.Error(w, fmt.Sprintf("keys must name 1 to %d issues", maxStartKeys), http.StatusBadRequest)
		return
	}
	if s.Canceler == nil {
		http.Error(w, "workflows are not running", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	ids, ok := s.issueIDs(w, r, req.Keys)
	if !ok {
		return
	}
	by := actorName(r)
	stopped, err := s.Store.StopIssues(ctx, ids, by)
	if errors.Is(err, domain.ErrCannotStop) {
		http.Error(w, strings.TrimPrefix(err.Error(), "store: stop issues: "), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := stopResponse{Stopped: []string{}}
	var failed []string
	for _, st := range stopped {
		out.Stopped = append(out.Stopped, st.Issue.Key)
		if st.Run == nil {
			continue
		}
		// The stop is recorded on the run, so a cancel that fails here is
		// still taken as a stop once the run ends; say so rather than hide it.
		if err := s.Canceler.CancelWorkflow(ctx, st.Run.TemporalWorkflowID, st.Run.TemporalRunID); err != nil {
			s.Log.Error("cancel stopped run", "issue", st.Issue.Key, "run", st.Run.ID, "err", err)
			failed = append(failed, st.Issue.Key)
		}
	}
	s.Log.Info("stopped", "issues", out.Stopped, "by", by)
	if len(failed) > 0 {
		http.Error(w, "stopped "+strings.Join(out.Stopped, ", ")+", but the runs of "+strings.Join(failed, ", ")+" could not be canceled; try again", http.StatusBadGateway)
		return
	}
	writeJSON(w, out)
}

// issueIDs resolves issue keys, answering 404 for one that does not exist.
func (s *Server) issueIDs(w http.ResponseWriter, r *http.Request, keys []string) ([]uuid.UUID, bool) {
	ids := make([]uuid.UUID, 0, len(keys))
	for _, key := range keys {
		is, err := s.Store.GetIssueByKey(r.Context(), key)
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "no such issue: "+key, http.StatusNotFound)
			return nil, false
		}
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return nil, false
		}
		ids = append(ids, is.ID)
	}
	return ids, true
}
