package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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
	// IssuesByStatus, IssueCount, OpenIssues and MemberOverrides feed the
	// Settings > Projects page (D183); open means not merged, released, failed
	// or canceled.
	IssuesByStatus  map[domain.IssueStatus]int `json:"issues_by_status"`
	IssueCount      int                        `json:"issue_count"`
	OpenIssues      int                        `json:"open_issues"`
	MemberOverrides int                        `json:"member_overrides"`
}

// projectLinkJSON is a linked repository as the project picker shows it.
type projectLinkJSON struct {
	ID         uuid.UUID              `json:"id"`
	FullName   string                 `json:"full_name"`
	BaseBranch string                 `json:"base_branch"`
	Provider   domain.GitProviderKind `json:"provider"`
	Primary    bool                   `json:"primary"`
	Position   int                    `json:"position"`
	// AlsoIn are the other projects that link the repository, by name: it can
	// belong to several (D190).
	AlsoIn []projectRefJSON `json:"also_in"`
}

// projectRefJSON names a project.
type projectRefJSON struct {
	Name      string `json:"name"`
	KeyPrefix string `json:"key_prefix"`
}

// listProjects lists the projects the caller sees by name: every project for an
// administrator, else the ones they belong to (M5, enriched with primary
// repository in M11, D187).
func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	all, err := s.Store.ListProjects(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	visibleAll, visible, err := s.visibleProjects(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	projects := all[:0:0]
	for _, p := range all {
		if sees(visibleAll, visible, p.ID) {
			projects = append(projects, p)
		}
	}
	byProject := map[uuid.UUID]store.ActiveProjectRepo{}
	links := map[uuid.UUID][]projectLinkJSON{}
	if linked, err := s.Store.ListLinkedProjectRepos(r.Context()); err == nil {
		sharedBy := map[uuid.UUID][]store.ActiveProjectRepo{} // repository -> the links to it
		for _, a := range linked {
			sharedBy[a.RepositoryID] = append(sharedBy[a.RepositoryID], a)
		}
		for _, a := range linked {
			if a.Primary {
				byProject[a.ProjectID] = a
			}
			// The query lists each project's repositories in their order.
			also := []projectRefJSON{}
			for _, o := range sharedBy[a.RepositoryID] {
				if o.ProjectID != a.ProjectID && sees(visibleAll, visible, o.ProjectID) {
					also = append(also, projectRefJSON{Name: o.ProjectName, KeyPrefix: o.ProjectKeyPrefix})
				}
			}
			links[a.ProjectID] = append(links[a.ProjectID], projectLinkJSON{ID: a.RepositoryID, FullName: a.FullName, BaseBranch: a.BaseBranch, Provider: a.Provider, Primary: a.Primary, Position: a.Position, AlsoIn: also})
		}
	}
	overviews, err := s.Store.ListProjectOverviews(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]projectJSON, len(projects))
	for i, p := range projects {
		o := overviews[p.ID]
		item := projectJSON{ID: p.ID, Name: p.Name, KeyPrefix: p.KeyPrefix, Repositories: links[p.ID],
			IssuesByStatus: o.IssuesByStatus, IssueCount: o.Total(), OpenIssues: o.Open(), MemberOverrides: o.MemberOverrides}
		if item.IssuesByStatus == nil {
			item.IssuesByStatus = map[domain.IssueStatus]int{}
		}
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

// projectNameJSON is the project as the rename answers.
type projectNameJSON struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	KeyPrefix string    `json:"key_prefix"`
}

// renameProject sets the display name; the key prefix never changes (D22):
// PATCH /api/projects/{project} {name}.
func (s *Server) renameProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	renamed, err := s.Store.RenameProject(r.Context(), p.ID, req.Name, by)
	switch {
	case errors.Is(err, store.ErrBadProjectName):
		http.Error(w, "the name is 1 to 100 characters", http.StatusBadRequest)
		return
	case errors.Is(err, store.ErrConflict):
		http.Error(w, "another project has this name", http.StatusConflict)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "no such project", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if renamed.Name != p.Name {
		s.Log.Info("project renamed", "project", p.KeyPrefix, "from", p.Name, "to", renamed.Name, "by", by)
	}
	writeJSON(w, projectNameJSON{ID: renamed.ID, Name: renamed.Name, KeyPrefix: renamed.KeyPrefix})
}

// projectDeletionJSON says what a delete of the project would do and what
// stops it.
type projectDeletionJSON struct {
	// Blockers name the work in progress that refuses the delete, empty when
	// the project can be deleted.
	Blockers []string `json:"blockers"`
	// Issues and Repositories are what the delete removes and unlinks.
	Issues       int `json:"issues"`
	Repositories int `json:"repositories"`
}

// projectDeletion checks a delete without making it:
// GET /api/projects/{project}/deletion.
func (s *Server) projectDeletion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	b, err := s.Store.ProjectDeleteBlockers(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	overviews, err := s.Store.ListProjectOverviews(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	repos, err := s.Store.ListProjectRepos(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := projectDeletionJSON{Blockers: b.Reasons(), Issues: overviews[p.ID].Total(), Repositories: len(repos)}
	if out.Blockers == nil {
		out.Blockers = []string{}
	}
	writeJSON(w, out)
}

// deleteProject deletes a project and its history while no work of it is in
// progress; its repositories stay registered, unlinked (D183):
// DELETE /api/projects/{project}.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	p, ok := s.projectFromPath(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	err := s.Store.DeleteProject(r.Context(), p.ID)
	var busy *store.ProjectBusyError
	switch {
	case errors.As(err, &busy):
		http.Error(w, "the project has work in progress: "+strings.Join(busy.Blockers.Reasons(), ", ")+"; let it finish or cancel it first", http.StatusConflict)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "no such project", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project deleted", "project", p.KeyPrefix, "name", p.Name, "by", by)
	w.WriteHeader(http.StatusNoContent)
}
