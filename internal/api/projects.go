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
	// Repositories are every linked repository in the project's order; the
	// primary is also in Repository (D172).
	Repositories []projectLinkJSON `json:"repositories"`
}

// projectLinkJSON is a linked repository as the project picker shows it.
type projectLinkJSON struct {
	ID         uuid.UUID              `json:"id"`
	FullName   string                 `json:"full_name"`
	BaseBranch string                 `json:"base_branch"`
	Provider   domain.GitProviderKind `json:"provider"`
	Primary    bool                   `json:"primary"`
	Position   int                    `json:"position"`
}

// listProjects lists every project by name (M5, enriched with primary repository in M11).
func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	byProject := map[uuid.UUID]store.ActiveProjectRepo{}
	links := map[uuid.UUID][]projectLinkJSON{}
	if linked, err := s.Store.ListLinkedProjectRepos(r.Context()); err == nil {
		for _, a := range linked {
			if a.Primary {
				byProject[a.ProjectID] = a
			}
			// The query lists each project's repositories in their order.
			links[a.ProjectID] = append(links[a.ProjectID], projectLinkJSON{ID: a.RepositoryID, FullName: a.FullName, BaseBranch: a.BaseBranch, Provider: a.Provider, Primary: a.Primary, Position: a.Position})
		}
	}
	out := make([]projectJSON, len(projects))
	for i, p := range projects {
		item := projectJSON{ID: p.ID, Name: p.Name, KeyPrefix: p.KeyPrefix, Repositories: links[p.ID]}
		if item.Repositories == nil {
			item.Repositories = []projectLinkJSON{}
		}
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
