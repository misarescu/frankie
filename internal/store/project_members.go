package store

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// SettingMemberRolePrefix starts the setting name of a role change in a
// project's change record; the person's username follows (D173).
const SettingMemberRolePrefix = "member_role:"

// ProjectMember is a person who belongs to a project, with the role they hold
// there (D187).
type ProjectMember struct {
	UserID      uuid.UUID
	Username    string
	DisplayName string
	Role        string
}

// Membership is one project a person belongs to and their role there.
type Membership struct {
	ProjectID uuid.UUID
	Role      string
}

// ListProjectMembers lists the project's members who are not disabled.
func (s *Store) ListProjectMembers(ctx context.Context, projectID uuid.UUID) ([]ProjectMember, error) {
	rows, err := s.q.ListProjectMembers(ctx, projectID)
	if err != nil {
		return nil, mapErr("list project members", err)
	}
	out := make([]ProjectMember, len(rows))
	for i, r := range rows {
		out[i] = ProjectMember{UserID: r.UserID, Username: r.Username, DisplayName: r.DisplayName, Role: r.Role}
	}
	return out, nil
}

func accessFromRow(projectID uuid.UUID, prefix, role string, perms []string) domain.ProjectAccess {
	set := make(domain.PermissionSet, len(perms))
	for i, p := range perms {
		set[i] = domain.Permission(p)
	}
	return domain.ProjectAccess{ProjectID: projectID, Prefix: prefix, Role: role, Permissions: set}
}

// UserAccess lists the projects the person belongs to with what their role
// there permits. It reads Postgres every time, so a role edit applies at once.
func (s *Store) UserAccess(ctx context.Context, userID uuid.UUID) ([]domain.ProjectAccess, error) {
	rows, err := s.q.ListUserAccess(ctx, userID)
	if err != nil {
		return nil, mapErr("list user access", err)
	}
	out := make([]domain.ProjectAccess, len(rows))
	for i, r := range rows {
		out[i] = accessFromRow(r.ProjectID, r.KeyPrefix, r.Role, r.Permissions)
	}
	return out, nil
}

// UserProjectAccess is the person's access to one project; the bool is false
// when they are no member.
func (s *Store) UserProjectAccess(ctx context.Context, userID, projectID uuid.UUID) (domain.ProjectAccess, bool, error) {
	r, err := s.q.GetUserProjectAccess(ctx, db.GetUserProjectAccessParams{UserID: userID, ProjectID: projectID})
	err = mapErr("get user project access", err)
	if errors.Is(err, ErrNotFound) {
		return domain.ProjectAccess{}, false, nil
	}
	if err != nil {
		return domain.ProjectAccess{}, false, err
	}
	return accessFromRow(r.ProjectID, r.KeyPrefix, r.Role, r.Permissions), true, nil
}

// AllMemberships maps each person to the role they hold in each project, by
// key prefix.
func (s *Store) AllMemberships(ctx context.Context) (map[uuid.UUID]map[string]string, error) {
	rows, err := s.q.ListAllMemberships(ctx)
	if err != nil {
		return nil, mapErr("list memberships", err)
	}
	out := map[uuid.UUID]map[string]string{}
	for _, r := range rows {
		if out[r.UserID] == nil {
			out[r.UserID] = map[string]string{}
		}
		out[r.UserID][r.KeyPrefix] = r.Role
	}
	return out, nil
}

// SetProjectMemberRole makes the person a member of the project with the role,
// or changes their role, and records who did it in the project's change
// record. Setting the role they already have records nothing. A role that does
// not exist is ErrUnknownRole.
func (s *Store) SetProjectMemberRole(ctx context.Context, projectID, userID uuid.UUID, role, by string) error {
	if strings.TrimSpace(by) == "" {
		return errors.New("store: set project member role: empty actor")
	}
	return s.inTx(ctx, func(q *db.Queries) error {
		if err := requireRole(ctx, q, role); err != nil {
			return err
		}
		user, err := q.GetUser(ctx, userID)
		if err != nil {
			return mapErr("get user", err)
		}
		old, found, err := memberRole(ctx, q, projectID, userID)
		if err != nil {
			return err
		}
		if found && old == role {
			return nil
		}
		if err := q.UpsertProjectMember(ctx, db.UpsertProjectMemberParams{ProjectID: projectID, UserID: userID, Role: role, CreatedBy: by}); err != nil {
			return mapErr("set project member role", err)
		}
		return recordMemberChange(ctx, q, projectID, user.Username, old, role, by)
	})
}

// RemoveProjectMember takes the person out of the project, which they then no
// longer see. It reports whether they were a member.
func (s *Store) RemoveProjectMember(ctx context.Context, projectID, userID uuid.UUID, by string) (bool, error) {
	if strings.TrimSpace(by) == "" {
		return false, errors.New("store: remove project member: empty actor")
	}
	removed := false
	err := s.inTx(ctx, func(q *db.Queries) error {
		user, err := q.GetUser(ctx, userID)
		if err != nil {
			return mapErr("get user", err)
		}
		old, found, err := memberRole(ctx, q, projectID, userID)
		if err != nil || !found {
			return err
		}
		if _, err := q.DeleteProjectMember(ctx, db.DeleteProjectMemberParams{ProjectID: projectID, UserID: userID}); err != nil {
			return mapErr("delete project member", err)
		}
		removed = true
		return recordMemberChange(ctx, q, projectID, user.Username, old, "", by)
	})
	return removed, err
}

func memberRole(ctx context.Context, q *db.Queries, projectID, userID uuid.UUID) (string, bool, error) {
	role, err := q.GetProjectMemberRole(ctx, db.GetProjectMemberRoleParams{ProjectID: projectID, UserID: userID})
	err = mapErr("get project member role", err)
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	return role, err == nil, err
}

// recordMemberChange writes the change; an empty role reads "none" (not a member).
func recordMemberChange(ctx context.Context, q *db.Queries, projectID uuid.UUID, username, oldRole, newRole, by string) error {
	from, to := oldRole, newRole
	if from == "" {
		from = "none"
	}
	if to == "" {
		to = "none"
	}
	_, err := q.CreateProjectSettingChange(ctx, db.CreateProjectSettingChangeParams{ID: domain.NewID(), ProjectID: projectID,
		Setting: SettingMemberRolePrefix + username, OldValue: from, NewValue: to, ChangedBy: by})
	return mapErr("record role change", err)
}
