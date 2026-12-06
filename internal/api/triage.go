package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// triageInboxJSON is a triage waiting for a person in the inbox (D220, D270):
// the workflow triage picked with its reason, and the candidates a person may
// choose instead.
type triageInboxJSON struct {
	Key       string   `json:"key"`
	Type      string   `json:"type"`
	Title     string   `json:"title"`
	Project   string   `json:"project"`
	Labels    []string `json:"labels"`
	SourceRef string   `json:"source_ref,omitempty"`
	// RequestedBy asked to start the issue or a parent of it.
	RequestedBy string                `json:"requested_by,omitempty"`
	Triage      domain.TriageDecision `json:"triage"`
}

// listTriage lists the triage decisions waiting for a person (`triage:
// confirm`): GET /api/triage.
func (s *Server) listTriage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	issues, err := s.Store.ListAwaitingTriage(ctx)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	visibleAll, visible, err := s.visibleProjects(ctx)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	projects := map[string]string{}
	out := make([]triageInboxJSON, 0, len(issues))
	for _, is := range issues {
		if !sees(visibleAll, visible, is.ProjectID) || is.Triage == nil {
			continue
		}
		name, ok := projects[is.ProjectID.String()]
		if !ok {
			p, err := s.Store.GetProject(ctx, is.ProjectID)
			if err != nil {
				http.Error(w, "store error", http.StatusInternalServerError)
				return
			}
			name = p.Name
			projects[is.ProjectID.String()] = name
		}
		out = append(out, triageInboxJSON{Key: is.Key, Type: string(is.Type), Title: is.Title, Project: name, Labels: nonNilStrings(is.Labels),
			SourceRef: is.SourceRef, RequestedBy: s.requester(r, is), Triage: *is.Triage})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// triageDecisionRequest is the body of POST /api/issues/{key}/triage.
type triageDecisionRequest struct {
	// Workflow is the workflow the issue runs: the one triage picked confirms
	// the pick, any other candidate overrides it.
	Workflow string `json:"workflow"`
}

// decideTriage confirms or overrides the workflow triage picked for an issue:
// POST /api/issues/{key}/triage. It works while the pick awaits a person
// (`triage: confirm`), and until the run starts on a pick the run would have
// used as it was (D270).
func (s *Server) decideTriage(w http.ResponseWriter, r *http.Request) {
	var req triageDecisionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	workflow := strings.TrimSpace(req.Workflow)
	if workflow == "" {
		http.Error(w, "workflow is required", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	is, err := s.Store.GetIssueByKey(ctx, r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such issue", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	by := actorName(r)
	d, err := s.Store.DecideTriage(ctx, is.ID, workflow, by, time.Now().UTC())
	switch {
	case errors.Is(err, store.ErrNotCandidate):
		http.Error(w, workflow+" is not one of the workflows triage chose among", http.StatusBadRequest)
		return
	case errors.Is(err, store.ErrConflict):
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("triage decided", "issue", is.Key, "workflow", d.Workflow, "state", d.State, "by", by)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(d)
}
