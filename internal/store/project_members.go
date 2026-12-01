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

// ProjectMember is a person's role override in one project (D173).
type ProjectMember struct {
	ProjectID uuid.UUID
	UserID    uuid.UUID
	Role      domain.Role
}

// ProjectMemberRole returns the person's override in the project. The bool is
// false when they have none and their deployment role applies.
func (s *Store) ProjectMemberRole(ctx context.Context, projectID, userID uuid.UUID) (domain.Role, bool, error) {
	role, err := s.q.GetProjectMemberRole(ctx, db.GetProjectMemberRoleParams{ProjectID: projectID, UserID: userID})
	err = mapErr("get project member role", err)
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return domain.Role(role), true, nil
}

// ListProjectMembers lists the project's role overrides.
func (s *Store) ListProjectMembers(ctx context.Context, projectID uuid.UUID) ([]ProjectMember, error) {
	rows, err := s.q.ListProjectMembers(ctx, projectID)
	if err != nil {
		return nil, mapErr("list project members", err)
	}
	out := make([]ProjectMember, len(rows))
	for i, r := range rows {
		out[i] = ProjectMember{ProjectID: r.ProjectID, UserID: r.UserID, Role: domain.Role(r.Role)}
	}
	return out, nil
}

// UserProjectRoles maps each project key prefix to the person's override there.
func (s *Store) UserProjectRoles(ctx context.Context, userID uuid.UUID) (map[string]domain.Role, error) {
	rows, err := s.q.ListUserProjectRoles(ctx, userID)
	if err != nil {
		return nil, mapErr("list user project roles", err)
	}
	out := make(map[string]domain.Role, len(rows))
	for _, r := range rows {
		out[r.KeyPrefix] = domain.Role(r.Role)
	}
	return out, nil
}

// SetProjectMemberRole sets the person's role in the project and records who
// did it in the project's change record. Setting the role they already have
// records nothing.
func (s *Store) SetProjectMemberRole(ctx context.Context, projectID, userID uuid.UUID, role domain.Role, by string) error {
	if !domain.ValidRole(role) {
		return errors.New("store: set project member role: invalid role")
	}
	if strings.TrimSpace(by) == "" {
		return errors.New("store: set project member role: empty actor")
	}
	return s.inTx(ctx, func(q *db.Queries) error {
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
		if err := q.UpsertProjectMember(ctx, db.UpsertProjectMemberParams{ProjectID: projectID, UserID: userID, Role: string(role), CreatedBy: by}); err != nil {
			return mapErr("set project member role", err)
		}
		return recordMemberChange(ctx, q, projectID, user.Username, old, string(role), by)
	})
}

// ClearProjectMemberRole removes the person's override, so their deployment
// role applies in the project again. It reports whether there was one.
func (s *Store) ClearProjectMemberRole(ctx context.Context, projectID, userID uuid.UUID, by string) (bool, error) {
	if strings.TrimSpace(by) == "" {
		return false, errors.New("store: clear project member role: empty actor")
	}
	cleared := false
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
		cleared = true
		return recordMemberChange(ctx, q, projectID, user.Username, old, "", by)
	})
	return cleared, err
}

func memberRole(ctx context.Context, q *db.Queries, projectID, userID uuid.UUID) (domain.Role, bool, error) {
	role, err := q.GetProjectMemberRole(ctx, db.GetProjectMemberRoleParams{ProjectID: projectID, UserID: userID})
	err = mapErr("get project member role", err)
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	return domain.Role(role), err == nil, err
}

// recordMemberChange writes the change; an empty role reads "none" (no override).
func recordMemberChange(ctx context.Context, q *db.Queries, projectID uuid.UUID, username string, oldRole domain.Role, newRole string, by string) error {
	from, to := string(oldRole), newRole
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
