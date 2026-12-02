package api

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// projectRepoJSON is a repository linked to a project, in the project's order.
type projectRepoJSON struct {
	ID             uuid.UUID              `json:"id"`
	ConnectionID   uuid.UUID              `json:"connection_id"`
	ConnectionName string                 `json:"connection_name"`
	Provider       domain.GitProviderKind `json:"provider"`
	FullName       string                 `json:"full_name"`
	BaseBranch     string                 `json:"base_branch"`
	Primary        bool                   `json:"primary"`
	Position       int                    `json:"position"`
}

func toProjectRepoJSON(in []store.ProjectRepo) []projectRepoJSON {
	out := make([]projectRepoJSON, len(in))
	for i, r := range in {
		out[i] = projectRepoJSON{ID: r.RepositoryID, ConnectionID: r.ConnectionID, ConnectionName: r.ConnectionName, Provider: r.Provider,
			FullName: r.FullName, BaseBranch: r.BaseBranch, Primary: r.Primary, Position: r.Position}
	}
	return out
}

// projectFromPath resolves the {project} key prefix of a route, answering 404
// and 500 itself.
func (s *Server) projectFromPath(w http.ResponseWriter, r *http.Request) (domain.Project, bool) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return domain.Project{}, false
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return domain.Project{}, false
	}
	return p, true
}

// listProjectRepositories lists a project's repositories in order:
// GET /api/projects/{project}/repositories.
func (s *Server) listProjectRepositories(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	repos, err := s.Store.ListProjectRepos(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, toProjectRepoJSON(repos))
}

// linkProjectRepository links a registered repository, last in the order:
// POST /api/projects/{project}/repositories {repository_id}.
func (s *Server) linkProjectRepository(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RepositoryID uuid.UUID `json:"repository_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.RepositoryID == uuid.Nil {
		http.Error(w, "repository_id is required", http.StatusBadRequest)
		return
	}
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	repos, err := s.Store.LinkRepositoryToProject(r.Context(), p.ID, req.RepositoryID, by)
	if !writeRepositoryChange(w, err, "repository not found") {
		return
	}
	s.Log.Info("project repository linked", "project", p.Name, "repository", req.RepositoryID, "by", by)
	writeJSONStatus(w, http.StatusCreated, toProjectRepoJSON(repos))
}

// unlinkProjectRepository unlinks a non-primary repository:
// DELETE /api/projects/{project}/repositories/{id}.
func (s *Server) unlinkProjectRepository(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid repository id", http.StatusBadRequest)
		return
	}
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	repos, err := s.Store.UnlinkRepositoryFromProject(r.Context(), p.ID, id, by)
	if !writeRepositoryChange(w, err, "the project has no such repository") {
		return
	}
	s.Log.Info("project repository unlinked", "project", p.Name, "repository", id, "by", by)
	writeJSON(w, toProjectRepoJSON(repos))
}

// orderProjectRepositories sets the order, first to last:
// PUT /api/projects/{project}/repositories/order {ids: [...]}.
func (s *Server) orderProjectRepositories(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []uuid.UUID `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	repos, err := s.Store.ReorderProjectRepositories(r.Context(), p.ID, req.IDs, by)
	if !writeRepositoryChange(w, err, "no such project") {
		return
	}
	s.Log.Info("project repository order changed", "project", p.Name, "by", by)
	writeJSON(w, toProjectRepoJSON(repos))
}

// writeRepositoryChange answers the failure of a link, unlink or reorder, and
// reports whether there was none.
func writeRepositoryChange(w http.ResponseWriter, err error, notFound string) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, notFound, http.StatusNotFound)
	case errors.Is(err, store.ErrPrimaryRepository):
		http.Error(w, "the primary repository carries the project's issues and .factory/, so it stays linked", http.StatusConflict)
	case errors.Is(err, store.ErrLastRepository):
		http.Error(w, "a project keeps at least one repository", http.StatusConflict)
	case errors.Is(err, store.ErrRepositoryLinked):
		http.Error(w, "the project has the repository already", http.StatusConflict)
	case errors.Is(err, store.ErrPrimaryElsewhere):
		http.Error(w, "the repository is the primary of another project, so a project with no repository cannot take it as its primary", http.StatusConflict)
	case errors.Is(err, store.ErrRepositoryHasIssues):
		http.Error(w, "issues of the project that have not ended name the repository with a `Repo:` line: finish or change them first", http.StatusConflict)
	case errors.Is(err, store.ErrBadOrder):
		http.Error(w, "ids must list every linked repository once", http.StatusBadRequest)
	default:
		http.Error(w, "store error", http.StatusInternalServerError)
	}
	return false
}
