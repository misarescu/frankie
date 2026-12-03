package store

import (
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func memberTestUser(t *testing.T, s *Store, name string) domain.User {
	t.Helper()
	u, err := s.CreateUser(t.Context(), NewUser{Username: name})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// M15.2, D187: a person is a member of a project or sees nothing of it; the
// role is set, changed and removed per project, recorded with who did it, and a
// repeated set records nothing.
func TestProjectMembership_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, other := mustProject(t, s), mustProject(t, s)
	u := memberTestUser(t, s, "ana")

	if _, found, err := s.UserProjectAccess(ctx, u.ID, p.ID); err != nil || found {
		t.Fatalf("before joining: found %v, err %v", found, err)
	}
	for _, step := range []struct{ role, by string }{{domain.PresetViewer, "root"}, {domain.PresetViewer, "root"}, {domain.PresetAdmin, "boss"}} {
		if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, step.role, step.by); err != nil {
			t.Fatal(err)
		}
	}
	acc, found, err := s.UserProjectAccess(ctx, u.ID, p.ID)
	if err != nil || !found || acc.Role != domain.PresetAdmin || !acc.Permissions.Has(domain.PermManageMembers) || acc.Prefix != p.KeyPrefix {
		t.Fatalf("after setting admin: %+v, %v, %v", acc, found, err)
	}
	if _, found, _ := s.UserProjectAccess(ctx, u.ID, other.ID); found {
		t.Error("membership of one project applies in another")
	}
	all, err := s.UserAccess(ctx, u.ID)
	if err != nil || len(all) != 1 || all[0].ProjectID != p.ID {
		t.Fatalf("UserAccess = %v, %v", all, err)
	}
	if m, err := s.AllMemberships(ctx); err != nil || m[u.ID][p.KeyPrefix] != domain.PresetAdmin {
		t.Fatalf("AllMemberships = %v, %v", m, err)
	}
	members, err := s.ListProjectMembers(ctx, p.ID)
	if err != nil || len(members) != 1 || members[0].UserID != u.ID || members[0].Username != "ana" || members[0].Role != domain.PresetAdmin {
		t.Fatalf("ListProjectMembers = %v, %v", members, err)
	}

	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes = %v, %v; want two (the repeat records nothing)", changes, err)
	}
	if c := changes[0]; c.Setting != SettingMemberRolePrefix+"ana" || c.OldValue != "viewer" || c.NewValue != "admin" || c.ChangedBy != "boss" {
		t.Errorf("latest change = %+v", c)
	}

	removed, err := s.RemoveProjectMember(ctx, p.ID, u.ID, "boss")
	if err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	if removed, err = s.RemoveProjectMember(ctx, p.ID, u.ID, "boss"); err != nil || removed {
		t.Fatalf("second remove = %v, %v; want false", removed, err)
	}
	if _, found, _ := s.UserProjectAccess(ctx, u.ID, p.ID); found {
		t.Error("still a member after removal")
	}
	if changes, _ = s.ListProjectSettingChanges(ctx, p.ID); len(changes) != 3 || changes[0].NewValue != "none" {
		t.Errorf("changes after removal = %+v", changes)
	}
}

// M15.2, D188: bad input is refused, and an unknown user is not found.
func TestSetProjectMemberRoleRefuses_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	u := memberTestUser(t, s, "bob")
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, "root", "x"); !errors.Is(err, ErrUnknownRole) {
		t.Errorf("an unknown role = %v, want ErrUnknownRole", err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, domain.PresetMember, " "); err == nil {
		t.Error("an empty actor was accepted")
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, domain.NewID(), domain.PresetMember, "x"); err == nil {
		t.Error("an unknown user was accepted")
	}
}

// M15.2, D188: editing a role's permissions is what the next read of a
// person's access returns, with no cache between.
func TestUserAccessFollowsRoleEdit_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	u := memberTestUser(t, s, "cy")
	if _, err := s.CreateRole(ctx, domain.ProjectRole{Name: "helper", Permissions: domain.PermissionSet{domain.PermRunIssues}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, "helper", "root"); err != nil {
		t.Fatal(err)
	}
	acc, _, _ := s.UserProjectAccess(ctx, u.ID, p.ID)
	if !acc.Permissions.Has(domain.PermRunIssues) || acc.Permissions.Has(domain.PermDecideReleases) {
		t.Fatalf("before the edit: %v", acc.Permissions)
	}
	if _, err := s.UpdateRole(ctx, "helper", domain.ProjectRole{Name: "helper", Permissions: domain.PermissionSet{domain.PermDecideReleases}}); err != nil {
		t.Fatal(err)
	}
	acc, _, _ = s.UserProjectAccess(ctx, u.ID, p.ID)
	if acc.Permissions.Has(domain.PermRunIssues) || !acc.Permissions.Has(domain.PermDecideReleases) {
		t.Fatalf("after the edit: %v", acc.Permissions)
	}
}
