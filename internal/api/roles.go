package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// permissionInfoJSON is one entry of the permission catalogue (D188).
type permissionInfoJSON struct {
	Key         domain.Permission `json:"key"`
	Label       string            `json:"label"`
	Description string            `json:"description"`
}

// roleJSON is a role with how many memberships and pending invites use it.
type roleJSON struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Permissions domain.PermissionSet `json:"permissions"`
	Preset      bool                 `json:"preset"`
	// Members counts the project memberships and pending invites that hold
	// the role: while it is above zero the role cannot be deleted.
	Members int `json:"members"`
}

func toRoleJSON(r domain.ProjectRole, uses int) roleJSON {
	return roleJSON{Name: r.Name, Description: r.Description, Permissions: r.Permissions, Preset: r.Preset, Members: uses}
}

// listRoles returns the permission catalogue and the roles built from it:
// GET /api/roles. Anyone signed in reads it, to name roles in forms.
func (s *Server) listRoles(w http.ResponseWriter, r *http.Request) {
	roles, err := s.Store.ListRoles(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := struct {
		Permissions []permissionInfoJSON `json:"permissions"`
		Roles       []roleJSON           `json:"roles"`
	}{Permissions: make([]permissionInfoJSON, len(domain.Permissions)), Roles: make([]roleJSON, len(roles))}
	for i, p := range domain.Permissions {
		out.Permissions[i] = permissionInfoJSON{Key: p.Key, Label: p.Label, Description: p.Description}
	}
	for i, ru := range roles {
		out.Roles[i] = toRoleJSON(ru.ProjectRole, ru.Members+ru.Invites)
	}
	writeJSON(w, out)
}

type roleRequest struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Permissions []domain.Permission `json:"permissions"`
}

// parseRole reads and checks a role body; it writes the 400 and reports false
// when the name or a permission is invalid.
func parseRole(w http.ResponseWriter, r *http.Request) (domain.ProjectRole, bool) {
	var req roleRequest
	if !decodeJSON(w, r, &req) {
		return domain.ProjectRole{}, false
	}
	name := strings.TrimSpace(req.Name)
	if err := domain.ValidateRoleName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return domain.ProjectRole{}, false
	}
	set, err := domain.NewPermissionSet(req.Permissions...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return domain.ProjectRole{}, false
	}
	return domain.ProjectRole{Name: name, Description: strings.TrimSpace(req.Description), Permissions: set}, true
}

// createRole adds a role: POST /api/roles. The change is recorded (D181).
func (s *Server) createRole(w http.ResponseWriter, r *http.Request) {
	in, ok := parseRole(w, r)
	if !ok {
		return
	}
	role, err := s.Store.CreateRole(r.Context(), in)
	switch {
	case errors.Is(err, store.ErrConflict):
		http.Error(w, "a role with that name exists", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "role.created", role.Name, map[string]any{"permissions": role.Permissions})
	writeJSONStatus(w, http.StatusCreated, toRoleJSON(role, 0))
}

// updateRole replaces a role's name, description and permissions:
// PUT /api/roles/{name}. A preset keeps its name. The change is recorded, and
// applies to the next request of everyone who holds the role.
func (s *Server) updateRole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	in, ok := parseRole(w, r)
	if !ok {
		return
	}
	before, err := s.Store.GetRole(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	role, err := s.Store.UpdateRole(r.Context(), name, in)
	switch {
	case errors.Is(err, store.ErrPresetRole):
		http.Error(w, "a preset role keeps its name", http.StatusBadRequest)
		return
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, store.ErrConflict):
		http.Error(w, "a role with that name exists", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "role.updated", role.Name, map[string]any{
		"was": before.Name, "permissions": role.Permissions, "was_permissions": before.Permissions})
	uses := 0
	if roles, err := s.Store.ListRoles(r.Context()); err == nil {
		for _, ru := range roles {
			if ru.Name == role.Name {
				uses = ru.Members + ru.Invites
			}
		}
	}
	writeJSON(w, toRoleJSON(role, uses))
}

// deleteRole removes a role nothing uses: DELETE /api/roles/{name}. A preset
// or a role with members or pending invites is a conflict.
func (s *Server) deleteRole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := s.Store.DeleteRole(r.Context(), name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, store.ErrPresetRole):
		http.Error(w, "a preset role cannot be deleted", http.StatusConflict)
		return
	case errors.Is(err, store.ErrRoleInUse):
		http.Error(w, "the role is still held by members or invites", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.recordChange(r, "role.deleted", name, nil)
	w.WriteHeader(http.StatusNoContent)
}
