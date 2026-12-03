package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// M15.2, D188: the migration seeds the three presets with the permission sets
// the domain declares.
func TestPresetRolesSeeded_M15_2(t *testing.T) {
	s := newTestStore(t)
	roles, err := s.ListRoles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 3 {
		t.Fatalf("roles = %d, want the three presets", len(roles))
	}
	for _, want := range domain.PresetRoles {
		got, err := s.GetRole(t.Context(), want.Name)
		if err != nil || !got.Preset || !slices.Equal(got.Permissions, want.Permissions) {
			t.Errorf("seeded %s = %+v, %v; want permissions %v", want.Name, got, err, want.Permissions)
		}
	}
}

// M15.2, D188: roles are created, edited and deleted; project.view is always
// in; a name taken is a conflict; a preset is renamed or deleted never; a role
// in use is not deleted.
func TestRoleLifecycle_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	r, err := s.CreateRole(ctx, domain.ProjectRole{Name: "releaser-less", Description: "no releases", Permissions: domain.PermissionSet{domain.PermRunIssues, domain.PermRunIssues}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Permissions, domain.PermissionSet{domain.PermRunIssues, domain.PermViewProject}) {
		t.Errorf("permissions = %v, want issues.run plus project.view", r.Permissions)
	}
	if _, err := s.CreateRole(ctx, domain.ProjectRole{Name: "releaser-less"}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name = %v, want ErrConflict", err)
	}
	if _, err := s.CreateRole(ctx, domain.ProjectRole{Name: "Bad Name"}); err == nil {
		t.Error("an invalid name was accepted")
	}
	if _, err := s.CreateRole(ctx, domain.ProjectRole{Name: "odd", Permissions: domain.PermissionSet{"fly"}}); err == nil {
		t.Error("an unknown permission was accepted")
	}

	// A rename reaches the members that hold the role.
	p := mustProject(t, s)
	u := memberTestUser(t, s, "dee")
	if err := s.SetProjectMemberRole(ctx, p.ID, u.ID, "releaser-less", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRole(ctx, "releaser-less", domain.ProjectRole{Name: "no-release", Permissions: r.Permissions}); err != nil {
		t.Fatal(err)
	}
	if acc, _, _ := s.UserProjectAccess(ctx, u.ID, p.ID); acc.Role != "no-release" {
		t.Errorf("role after rename = %q", acc.Role)
	}
	if err := s.DeleteRole(ctx, "no-release"); !errors.Is(err, ErrRoleInUse) {
		t.Errorf("delete a role in use = %v, want ErrRoleInUse", err)
	}
	roles, _ := s.ListRoles(ctx)
	for _, ru := range roles {
		if ru.Name == "no-release" && ru.Members != 1 {
			t.Errorf("members of no-release = %d, want 1", ru.Members)
		}
	}
	if _, err := s.RemoveProjectMember(ctx, p.ID, u.ID, "root"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRole(ctx, "no-release"); err != nil {
		t.Errorf("delete an unused role: %v", err)
	}
	if _, err := s.GetRole(ctx, "no-release"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted role is still there: %v", err)
	}

	// Presets: editable, never renamed or deleted.
	if err := s.DeleteRole(ctx, domain.PresetViewer); !errors.Is(err, ErrPresetRole) {
		t.Errorf("delete a preset = %v, want ErrPresetRole", err)
	}
	if _, err := s.UpdateRole(ctx, domain.PresetViewer, domain.ProjectRole{Name: "watcher"}); !errors.Is(err, ErrPresetRole) {
		t.Errorf("rename a preset = %v, want ErrPresetRole", err)
	}
	edited, err := s.UpdateRole(ctx, domain.PresetViewer, domain.ProjectRole{Name: domain.PresetViewer, Permissions: domain.PermissionSet{domain.PermEditSpecs}})
	if err != nil || !edited.Permissions.Has(domain.PermEditSpecs) || !edited.Preset {
		t.Errorf("edit a preset = %+v, %v", edited, err)
	}
	if err := s.DeleteRole(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete a missing role = %v, want ErrNotFound", err)
	}
}

// M15.2, D205: only pending invites hold a role. Once an invite is accepted,
// and its membership removed, the role is no longer in use and can be deleted.
func TestRoleOfAcceptedInviteIsDeletable_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	if _, err := s.CreateRole(ctx, domain.ProjectRole{Name: "short-lived"}); err != nil {
		t.Fatal(err)
	}
	p := mustProject(t, s)
	hash := []byte("accepted-invite-hash")
	if _, err := s.CreateInvite(ctx, NewInvite{TokenHash: hash, Projects: []Membership{{ProjectID: p.ID, Role: "short-lived"}},
		ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	u, err := s.AcceptInvite(ctx, hash, NewUser{Username: "erin", PasswordHash: "h"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveProjectMember(ctx, p.ID, u.ID, "root"); err != nil {
		t.Fatal(err)
	}
	roles, err := s.ListRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, ru := range roles {
		if ru.Name == "short-lived" && ru.Members+ru.Invites != 0 {
			t.Errorf("short-lived in use by %d members and %d invites, want none", ru.Members, ru.Invites)
		}
	}
	if err := s.DeleteRole(ctx, "short-lived"); err != nil {
		t.Errorf("delete a role only an accepted invite named: %v", err)
	}
}

// M15.2, D205: a role stored with its permissions out of order (written by
// hand or by a later migration) still grants every one of them.
func TestRoleReadInAnyOrder_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	if _, err := s.pool.Exec(ctx, `INSERT INTO roles (name, permissions) VALUES ('unsorted', ARRAY['specs.edit', 'project.view', 'issues.run', 'issues.run'])`); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRole(ctx, "unsorted")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []domain.Permission{domain.PermViewProject, domain.PermRunIssues, domain.PermEditSpecs} {
		if !r.Permissions.Has(p) {
			t.Errorf("unsorted role lacks %s: %v", p, r.Permissions)
		}
	}
	if len(r.Permissions) != 3 {
		t.Errorf("permissions = %v, want three distinct", r.Permissions)
	}
}
