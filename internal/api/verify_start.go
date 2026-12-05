package api

import (
	"errors"
	"net/http"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// startVerifyRequest is the body of POST /api/projects/{project}/verify/runs.
type startVerifyRequest struct {
	Target string `json:"target"`
}

// startVerifyResponse names the run that was started.
type startVerifyResponse struct {
	ID string `json:"id"`
}

// startVerifyRun starts a Verify run of a target on demand (M20, D217, D249):
// POST /api/projects/{project}/verify/runs {"target": "<name>"}. It answers 202
// with the run's id; the run itself is read from the run's pages. A target the
// project's config does not have is 404, one that does not allow runs on
// demand 400, one with a run active 409 (as is a repository whose config
// cannot start a run), and 503 says workflows are not running.
func (s *Server) startVerifyRun(w http.ResponseWriter, r *http.Request) {
	var req startVerifyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !config.ValidVerifyTargetName(req.Target) {
		http.Error(w, "target is not a target name", http.StatusBadRequest)
		return
	}
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	if s.Verifier == nil {
		http.Error(w, "workflows are not running", http.StatusServiceUnavailable)
		return
	}
	by := actorName(r)
	id, err := s.Verifier.Start(r.Context(), activities.VerifyStart{ProjectID: p.ID, Target: req.Target, Trigger: domain.VerifyTriggerOnDemand, By: by})
	switch {
	case errors.Is(err, activities.ErrVerifyTargetUnknown):
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case errors.Is(err, activities.ErrVerifyNotOnDemand):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, activities.ErrVerifyTargetBusy), errors.Is(err, activities.ErrVerifyConfig):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		s.Log.Error("start verify run", "project", p.KeyPrefix, "target", req.Target, "err", err)
		http.Error(w, "could not start the run", http.StatusBadGateway)
		return
	}
	s.Log.Info("verify run started", "project", p.KeyPrefix, "target", req.Target, "run", id, "by", by)
	writeJSONStatus(w, http.StatusAccepted, startVerifyResponse{ID: id.String()})
}
