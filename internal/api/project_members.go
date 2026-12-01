package api

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// projectMemberJSON is one person in a project's members list: their
// deployment role, and the role they hold in this project when it differs by
// an override (D173).
type projectMemberJSON struct {
	UserID         uuid.UUID    `json:"user_id"`
	Username       string       `json:"username"`
	DisplayName    string       `json:"display_name"`
	DeploymentRole domain.Role  `json:"deployment_role"`
	Role           *domain.Role `json:"role"`
	EffectiveRole  domain.Role  `json:"effective_role"`
}

// listProjectMembers lists the people who can sign in with the role each
// holds in the project: GET /api/projects/{project}/members. Viewers may read
// it; the list holds names and roles only.
func (s *Server) listProjectMembers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	members, err := s.Store.ListProjectMembers(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	overrides := make(map[uuid.UUID]domain.Role, len(members))
	for _, m := range members {
		overrides[m.UserID] = m.Role
	}
	users, err := s.Store.ListUsers(ctx)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := []projectMemberJSON{}
	for _, u := range users {
		override, has := overrides[u.ID]
		if u.DisabledAt != nil && !has {
			continue
		}
		m := projectMemberJSON{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, DeploymentRole: u.Role, EffectiveRole: u.Role}
		if has {
			m.Role, m.EffectiveRole = &override, override
		}
		out = append(out, m)
	}
	writeJSON(w, out)
}

type projectMemberRequest struct {
	Role domain.Role `json:"role"`
}

// putProjectMember sets a person's role in the project, over their
// deployment role: PUT /api/projects/{project}/members/{user_id}. A
// deployment admin or the project's admin may. It grants nothing deployment-wide.
func (s *Server) putProjectMember(w http.ResponseWriter, r *http.Request) {
	var req projectMemberRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !domain.ValidRole(req.Role) {
		http.Error(w, "role must be admin, member or viewer", http.StatusBadRequest)
		return
	}
	p, userID, ok := s.memberTarget(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	err := s.Store.SetProjectMemberRole(r.Context(), p.ID, userID, req.Role, by)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project role set", "project", p.Name, "user", userID, "role", req.Role, "by", by)
	w.WriteHeader(http.StatusNoContent)
}

// deleteProjectMember clears a person's override, so their deployment role
// applies in the project again: DELETE /api/projects/{project}/members/{user_id}.
func (s *Server) deleteProjectMember(w http.ResponseWriter, r *http.Request) {
	p, userID, ok := s.memberTarget(w, r)
	if !ok {
		return
	}
	by := actorName(r)
	_, err := s.Store.ClearProjectMemberRole(r.Context(), p.ID, userID, by)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project role cleared", "project", p.Name, "user", userID, "by", by)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) memberTarget(w http.ResponseWriter, r *http.Request) (domain.Project, uuid.UUID, bool) {
	userID, err := uuid.Parse(r.PathValue("user_id"))
	if err != nil {
		http.Error(w, "invalid user id", http.StatusBadRequest)
		return domain.Project{}, uuid.Nil, false
	}
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return domain.Project{}, uuid.Nil, false
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return domain.Project{}, uuid.Nil, false
	}
	return p, userID, true
}
