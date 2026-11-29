package api

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// projectJSON is a project as the board's project picker shows it.
type projectJSON struct {
	ID         uuid.UUID              `json:"id"`
	Name       string                 `json:"name"`
	KeyPrefix  string                 `json:"key_prefix"`
	Provider   domain.GitProviderKind `json:"provider,omitempty"`
	Repository string                 `json:"repository,omitempty"`
	BaseBranch string                 `json:"base_branch,omitempty"`
}

// listProjects lists every project by name (M5, enriched with primary repository in M11).
func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	byProject := map[uuid.UUID]store.ActiveProjectRepo{}
	if active, err := s.Store.ListActiveProjectRepos(r.Context()); err == nil {
		for _, a := range active {
			byProject[a.ProjectID] = a
		}
	}
	out := make([]projectJSON, len(projects))
	for i, p := range projects {
		item := projectJSON{ID: p.ID, Name: p.Name, KeyPrefix: p.KeyPrefix}
		if a, ok := byProject[p.ID]; ok {
			item.Provider = a.Provider
			item.Repository = a.FullName
			item.BaseBranch = a.BaseBranch
		}
		out[i] = item
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
