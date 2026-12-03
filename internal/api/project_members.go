package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// projectMemberJSON is one member of a project and the role they hold there
// (D187).
type projectMemberJSON struct {
	UserID      uuid.UUID `json:"user_id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
}

// personJSON is a person who could be added to a project.
type personJSON struct {
	UserID      uuid.UUID `json:"user_id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
}

// listProjectMembers lists the project's members with the role each holds:
// GET /api/projects/{project}/members. Anyone who sees the project may read it;
// it holds names and roles only. A person who manages the project's members
// also gets everyone who could be added (D187).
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
	out := struct {
		Members []projectMemberJSON `json:"members"`
		People  []personJSON        `json:"people"`
	}{Members: make([]projectMemberJSON, len(members)), People: []personJSON{}}
	member := map[uuid.UUID]bool{}
	for i, m := range members {
		member[m.UserID] = true
		out.Members[i] = projectMemberJSON{UserID: m.UserID, Username: m.Username, DisplayName: m.DisplayName, Role: m.Role}
	}
	actor, _ := actorFromContext(ctx)
	manage := false
	if actor != nil {
		if manage, err = s.can(ctx, actor, p.ID, domain.PermManageMembers); err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
	}
	if manage {
		users, err := s.Store.ListUsers(ctx)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		for _, u := range users {
			if u.Active() {
				out.People = append(out.People, personJSON{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName})
			}
		}
	}
	writeJSON(w, out)
}

type projectMemberRequest struct {
	Role string `json:"role"`
}

// putProjectMember makes a person a member of the project with a role, or
// changes their role: PUT /api/projects/{project}/members/{user_id}. It grants
// nothing in other projects.
func (s *Server) putProjectMember(w http.ResponseWriter, r *http.Request) {
	var req projectMemberRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role == "" {
		http.Error(w, "role is required", http.StatusBadRequest)
		return
	}
	p, userID, ok := s.memberTarget(w, r)
	if !ok {
		return
	}
	grant, err := s.Store.GetRole(r.Context(), req.Role)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such role "+req.Role, http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !s.mayChangeMember(w, r, p, userID, grant.Permissions) {
		return
	}
	by := actorName(r)
	err = s.Store.SetProjectMemberRole(r.Context(), p.ID, userID, req.Role, by)
	switch {
	case errors.Is(err, store.ErrUnknownRole):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "no such user", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project role set", "project", p.Name, "user", userID, "role", req.Role, "by", by)
	w.WriteHeader(http.StatusNoContent)
}

// deleteProjectMember takes a person out of the project, which they then no
// longer see: DELETE /api/projects/{project}/members/{user_id}.
func (s *Server) deleteProjectMember(w http.ResponseWriter, r *http.Request) {
	p, userID, ok := s.memberTarget(w, r)
	if !ok || !s.mayChangeMember(w, r, p, userID, nil) {
		return
	}
	by := actorName(r)
	_, err := s.Store.RemoveProjectMember(r.Context(), p.ID, userID, by)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project member removed", "project", p.Name, "user", userID, "by", by)
	w.WriteHeader(http.StatusNoContent)
}

// mayChangeMember refuses, with a 403 it writes, a member manager who would
// give a permission they do not hold themselves, or change or remove a person
// who holds one: managing members never raises anyone above the manager
// (D188). An administrator may do anything.
func (s *Server) mayChangeMember(w http.ResponseWriter, r *http.Request, p domain.Project, userID uuid.UUID, grant domain.PermissionSet) bool {
	ctx := r.Context()
	actor, _ := actorFromContext(ctx)
	if actor == nil || actor.User.Admin || actor.PreviewService {
		return true
	}
	have, err := s.accessOf(ctx, actor)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return false
	}
	own := have[p.ID].Permissions
	target, _, err := s.Store.UserProjectAccess(ctx, userID, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return false
	}
	for _, perm := range slices.Concat(grant, target.Permissions) {
		if !own.Has(perm) {
			http.Error(w, fmt.Sprintf("you do not have %q in %s, so you cannot give it or change who has it", domain.PermissionLabel(perm), p.KeyPrefix), http.StatusForbidden)
			return false
		}
	}
	return true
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
