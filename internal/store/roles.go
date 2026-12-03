package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

var (
	// ErrPresetRole is returned when a preset role (admin, member, viewer) is
	// deleted or renamed (D188).
	ErrPresetRole = errors.New("store: a preset role cannot be deleted or renamed")
	// ErrRoleInUse is returned when a role still has members or invites.
	ErrRoleInUse = errors.New("store: the role is still in use")
	// ErrUnknownRole is returned when a membership or an invite names a role
	// that does not exist.
	ErrUnknownRole = errors.New("store: no such role")
)

// RoleUse is a role with how many memberships and pending invites use it.
type RoleUse struct {
	domain.ProjectRole
	Members int
	Invites int
}

func toRole(r db.Role) domain.ProjectRole {
	return domain.ProjectRole{Name: r.Name, Description: r.Description, Permissions: permSetFromDB(r.Permissions), Preset: r.Preset,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// permSetFromDB reads a stored permission array. It sorts, because
// PermissionSet.Has searches a sorted set and a row written by hand or by a
// later migration need not be.
func permSetFromDB(perms []string) domain.PermissionSet {
	set := make(domain.PermissionSet, len(perms))
	for i, p := range perms {
		set[i] = domain.Permission(p)
	}
	slices.Sort(set)
	return slices.Compact(set)
}

func permStrings(set domain.PermissionSet) []string {
	out := make([]string, len(set))
	for i, p := range set {
		out[i] = string(p)
	}
	return out
}

// ListRoles lists the roles, presets first, with how many members and pending
// invites use each.
func (s *Store) ListRoles(ctx context.Context) ([]RoleUse, error) {
	rows, err := s.q.ListRoles(ctx)
	if err != nil {
		return nil, mapErr("list roles", err)
	}
	out := make([]RoleUse, len(rows))
	for i, r := range rows {
		role := toRole(db.Role{Name: r.Name, Description: r.Description, Permissions: r.Permissions, Preset: r.Preset,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
		out[i] = RoleUse{ProjectRole: role, Members: int(r.Members), Invites: int(r.Invites)}
	}
	return out, nil
}

// GetRole returns a role by name.
func (s *Store) GetRole(ctx context.Context, name string) (domain.ProjectRole, error) {
	r, err := s.q.GetRole(ctx, name)
	if err != nil {
		return domain.ProjectRole{}, mapErr("get role", err)
	}
	return toRole(r), nil
}

// CreateRole adds a role; its permission set gets project.view. A name taken is
// ErrConflict.
func (s *Store) CreateRole(ctx context.Context, in domain.ProjectRole) (domain.ProjectRole, error) {
	if err := domain.ValidateRoleName(in.Name); err != nil {
		return domain.ProjectRole{}, fmt.Errorf("store: create role: %w", err)
	}
	set, err := domain.NewPermissionSet(in.Permissions...)
	if err != nil {
		return domain.ProjectRole{}, fmt.Errorf("store: create role: %w", err)
	}
	r, err := s.q.CreateRole(ctx, db.CreateRoleParams{Name: in.Name, Description: in.Description, Permissions: permStrings(set)})
	if err != nil {
		return domain.ProjectRole{}, mapErr("create role", err)
	}
	return toRole(r), nil
}

// UpdateRole replaces a role's name, description and permissions. Members and
// invites follow a rename. A preset keeps its name (ErrPresetRole).
func (s *Store) UpdateRole(ctx context.Context, name string, in domain.ProjectRole) (domain.ProjectRole, error) {
	if err := domain.ValidateRoleName(in.Name); err != nil {
		return domain.ProjectRole{}, fmt.Errorf("store: update role: %w", err)
	}
	set, err := domain.NewPermissionSet(in.Permissions...)
	if err != nil {
		return domain.ProjectRole{}, fmt.Errorf("store: update role: %w", err)
	}
	var out domain.ProjectRole
	err = s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetRole(ctx, name)
		if err != nil {
			return mapErr("get role", err)
		}
		if cur.Preset && in.Name != name {
			return ErrPresetRole
		}
		r, err := q.UpdateRole(ctx, db.UpdateRoleParams{Name: name, NewName: in.Name, Description: in.Description, Permissions: permStrings(set)})
		if err != nil {
			return mapErr("update role", err)
		}
		out = toRole(r)
		return nil
	})
	return out, err
}

// DeleteRole removes a role nothing uses; a preset or a role with members or
// pending invites is refused. Accepted and expired invites forget the role.
func (s *Store) DeleteRole(ctx context.Context, name string) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetRole(ctx, name)
		if err != nil {
			return mapErr("get role", err)
		}
		if cur.Preset {
			return ErrPresetRole
		}
		n, err := q.CountRoleUses(ctx, name)
		if err != nil {
			return mapErr("count role uses", err)
		}
		if n > 0 {
			return ErrRoleInUse
		}
		if err := q.DeleteSpentInviteRoles(ctx, name); err != nil {
			return mapErr("delete spent invite roles", err)
		}
		if _, err := q.DeleteRole(ctx, name); err != nil {
			return mapErr("delete role", err)
		}
		return nil
	})
}

// requireRole is ErrUnknownRole unless the role exists.
func requireRole(ctx context.Context, q *db.Queries, name string) error {
	if _, err := q.GetRole(ctx, name); err != nil {
		if errors.Is(mapErr("get role", err), ErrNotFound) {
			return fmt.Errorf("%w: %q", ErrUnknownRole, name)
		}
		return mapErr("get role", err)
	}
	return nil
}
