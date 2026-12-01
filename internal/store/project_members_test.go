package store

import (
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func memberTestUser(t *testing.T, s *Store, name string) domain.User {
	t.Helper()
	u, err := s.CreateUser(t.Context(), NewUser{Username: name, Role: domain.RoleMember})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// D173: an override is set, changed and cleared per project, is recorded with
// who did it, and a repeated set records nothing.
func TestProjectMemberRole(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, other := mustProject(t, s), mustProject(t, s)
	u := memberTestUser(t, s, "ana")

	if _, found, err := s.ProjectMemberRole(ctx, p.ID, u.ID); err != nil || found {
		t.Fatalf("before any override: found %v, err %v", found, err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, domain.RoleViewer, "root"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, domain.RoleViewer, "root"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, domain.RoleAdmin, "boss"); err != nil {
		t.Fatal(err)
	}
	if role, found, err := s.ProjectMemberRole(ctx, p.ID, u.ID); err != nil || !found || role != domain.RoleAdmin {
		t.Fatalf("after setting admin: %q, %v, %v", role, found, err)
	}
	if _, found, _ := s.ProjectMemberRole(ctx, other.ID, u.ID); found {
		t.Error("an override in one project applies in another")
	}
	roles, err := s.UserProjectRoles(ctx, u.ID)
	if err != nil || len(roles) != 1 || roles[p.KeyPrefix] != domain.RoleAdmin {
		t.Fatalf("UserProjectRoles = %v, %v", roles, err)
	}
	members, err := s.ListProjectMembers(ctx, p.ID)
	if err != nil || len(members) != 1 || members[0].UserID != u.ID {
		t.Fatalf("ListProjectMembers = %v, %v", members, err)
	}

	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes = %v, %v; want two (the repeat records nothing)", changes, err)
	}
	if c := changes[0]; c.Setting != SettingMemberRolePrefix+"ana" || c.OldValue != "viewer" || c.NewValue != "admin" || c.ChangedBy != "boss" {
		t.Errorf("latest change = %+v", c)
	}

	cleared, err := s.ClearProjectMemberRole(ctx, p.ID, u.ID, "boss")
	if err != nil || !cleared {
		t.Fatalf("clear = %v, %v", cleared, err)
	}
	if cleared, err = s.ClearProjectMemberRole(ctx, p.ID, u.ID, "boss"); err != nil || cleared {
		t.Fatalf("second clear = %v, %v; want false", cleared, err)
	}
	if _, found, _ := s.ProjectMemberRole(ctx, p.ID, u.ID); found {
		t.Error("the override is still there after clearing")
	}
	if changes, _ = s.ListProjectSettingChanges(ctx, p.ID); len(changes) != 3 || changes[0].NewValue != "none" {
		t.Errorf("changes after clear = %+v", changes)
	}
}

// D173: bad input is refused, and an unknown user is not found.
func TestSetProjectMemberRoleRefuses(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	u := memberTestUser(t, s, "bob")
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, "root", "x"); err == nil {
		t.Error("an invalid role was accepted")
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, domain.RoleMember, " "); err == nil {
		t.Error("an empty actor was accepted")
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, domain.NewID(), domain.RoleMember, "x"); err == nil {
		t.Error("an unknown user was accepted")
	}
}
