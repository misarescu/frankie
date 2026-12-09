package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/verifymap"
)

// startVerifyMapRequest is the body of POST /api/projects/{project}/verify/map.
type startVerifyMapRequest struct {
	// Kind is "map" (write the feature map, the default) or "maintain"
	// (bring an existing one up to date).
	Kind string `json:"kind"`
}

// startVerifyMapResponse names the issue that was written and started.
type startVerifyMapResponse struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
}

// startVerifyMap writes the issue that makes or keeps the project's feature
// map (M20, D217, D251): POST /api/projects/{project}/verify/map
// {"kind": "map"|"maintain"}. The issue is labelled verify-map or
// verify-maintain, which selects the built-in workflow, and it starts through
// the scheduler like any other (D62). It answers 202 with the issue's key; 409
// says why the issue is not written (the project has no verify targets, the map
// exists already or does not exist yet, or one of these issues is open); 503
// says issues cannot be written here.
func (s *Server) startVerifyMap(w http.ResponseWriter, r *http.Request) {
	var req startVerifyMapRequest
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	kind := verifymap.Kind(req.Kind)
	switch kind {
	case "":
		kind = verifymap.KindMap
	case verifymap.KindMap, verifymap.KindMaintain:
	default:
		http.Error(w, `kind must be "map" or "maintain"`, http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	wr := s.writer()
	if wr == nil {
		http.Error(w, "this deployment cannot write issues", http.StatusServiceUnavailable)
		return
	}
	src, err := s.readVerifySource(ctx, p.ID, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	switch m := featureMap(src.Files, src.SHA); {
	case !src.Project.Verify.Configured():
		http.Error(w, "the project has no verify targets: add one to verify.targets in .factory/config.yaml first", http.StatusConflict)
		return
	case kind == verifymap.KindMap && m.Present:
		http.Error(w, "the project has a feature map already: ask for an update instead", http.StatusConflict)
		return
	case kind == verifymap.KindMaintain && !m.Present:
		http.Error(w, "the project has no feature map yet: ask for one first", http.StatusConflict)
		return
	}
	by := actorName(r)
	svc := &verifymap.Service{Issues: s.Store, Writer: wr, PublicURL: s.Auth.PublicURL}
	issue, err := svc.Open(ctx, p.ID, kind, by)
	var needSplit *store.SplitNeededError
	switch {
	case errors.Is(err, verifymap.ErrOpen), errors.Is(err, store.ErrConflict), errors.As(err, &needSplit):
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	case err != nil && issue.Key != "":
		// Written, but not started: the person starts it from the board.
		s.Log.Warn("verify map issue not started", "project", p.KeyPrefix, "issue", issue.Key, "err", err)
		http.Error(w, "the issue "+issue.Key+" was written but could not be started: "+err.Error(), http.StatusBadGateway)
		return
	case err != nil:
		s.Log.Error("write verify map issue", "project", p.KeyPrefix, "err", err)
		http.Error(w, "could not write the issue: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.Log.Info("verify map issue started", "project", p.KeyPrefix, "kind", kind, "issue", issue.Key, "by", by)
	writeJSONStatus(w, http.StatusAccepted, startVerifyMapResponse{Key: issue.Key, Kind: string(kind)})
}
