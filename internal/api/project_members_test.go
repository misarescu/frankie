package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// D173: a deployment viewer with a project admin override changes that
// project's settings and members, but nothing deployment-wide.
func TestProjectAdminOverrideStopsAtTheProject(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "pa", "a long password 1", domain.RoleViewer)
	other, _ := createUserWithToken(t, f.st, "other", "a long password 1", domain.RoleViewer)
	if err := f.st.SetProjectMemberRole(t.Context(), f.gcProject.ID, u.ID, domain.RoleAdmin, "root"); err != nil {
		t.Fatal(err)
	}
	gcSettings, zzSettings := f.url+"/api/projects/gc/settings", f.url+"/api/projects/zz/settings"
	if code, _ := flagsDo(t, http.MethodPut, gcSettings, tok, `{"flagCleanupDays":9}`); code != http.StatusOK {
		t.Errorf("PUT gc settings as project admin = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, zzSettings, tok, `{"flagCleanupDays":9}`); code != http.StatusForbidden {
		t.Errorf("PUT zz settings = %d, want 403", code)
	}
	for _, url := range []string{f.url + "/api/users", f.url + "/api/invites", f.url + "/api/connections", f.url + "/api/repositories"} {
		if code, _ := flagsDo(t, http.MethodGet, url, tok, ""); code != http.StatusForbidden {
			t.Errorf("GET %s as project admin = %d, want 403", url, code)
		}
	}
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/providers", tok, `{}`); code != http.StatusForbidden {
		t.Errorf("POST /api/providers as project admin = %d, want 403", code)
	}

	member := fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, other.ID)
	if code, _ := flagsDo(t, http.MethodPut, member, tok, `{"role":"member"}`); code != http.StatusNoContent {
		t.Fatalf("PUT member as project admin = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/zz/members/%s", f.url, other.ID), tok, `{"role":"member"}`); code != http.StatusForbidden {
		t.Errorf("PUT member in zz = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member, tok, `{"role":"root"}`); code != http.StatusBadRequest {
		t.Errorf("PUT member with a bad role = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, member, tok, ""); code != http.StatusNoContent {
		t.Errorf("DELETE member = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, "00000000-0000-0000-0000-000000000000"), tok, `{"role":"member"}`); code != http.StatusNotFound {
		t.Errorf("PUT member for no such user = %d, want 404", code)
	}
}

// D173: a deployment admin manages members whatever their own override.
func TestDeploymentAdminManagesMembers(t *testing.T) {
	f := newAccessFixture(t)
	admin, tok := createUserWithToken(t, f.st, "boss", "a long password 1", domain.RoleAdmin)
	other, otherTok := createUserWithToken(t, f.st, "worker", "a long password 1", domain.RoleMember)
	if err := f.st.SetProjectMemberRole(t.Context(), f.gcProject.ID, admin.ID, domain.RoleViewer, "root"); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, other.ID), tok, `{"role":"viewer"}`); code != http.StatusNoContent {
		t.Fatalf("PUT member as deployment admin overridden to viewer = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, f.url+"/api/projects/gc/settings", otherTok, `{"flagCleanupDays":3}`); code != http.StatusForbidden {
		t.Errorf("PUT settings after demotion = %d, want 403", code)
	}
	// a plain member cannot manage members
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/zz/members/%s", f.url, other.ID), otherTok, `{"role":"admin"}`); code != http.StatusForbidden {
		t.Errorf("PUT member as member = %d, want 403", code)
	}
}

// D173: the members list shows each person's deployment role and override,
// and /api/auth/me carries the caller's overrides by project key prefix.
func TestProjectMembersListAndMe(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "lister", "a long password 1", domain.RoleViewer)
	if err := f.st.SetProjectMemberRole(t.Context(), f.gcProject.ID, u.ID, domain.RoleMember, "root"); err != nil {
		t.Fatal(err)
	}

	code, body := flagsDo(t, http.MethodGet, f.url+"/api/projects/gc/members", tok, "")
	if code != http.StatusOK {
		t.Fatalf("GET members as viewer = %d", code)
	}
	var list []projectMemberJSON
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range list {
		if m.Username != "lister" {
			continue
		}
		found = true
		if m.DeploymentRole != domain.RoleViewer || m.Role == nil || *m.Role != domain.RoleMember || m.EffectiveRole != domain.RoleMember {
			t.Errorf("lister = %+v, want viewer deployment, member override", m)
		}
	}
	if !found {
		t.Fatal("lister is not in the list")
	}
	if code, _ := flagsDo(t, http.MethodGet, f.url+"/api/projects/nope/members", tok, ""); code != http.StatusNotFound {
		t.Errorf("GET members of no project = %d, want 404", code)
	}

	code, body = flagsDo(t, http.MethodGet, f.url+"/api/auth/me", tok, "")
	if code != http.StatusOK {
		t.Fatalf("GET me = %d", code)
	}
	var me struct {
		ProjectRoles map[string]domain.Role `json:"project_roles"`
	}
	if err := json.Unmarshal(body, &me); err != nil {
		t.Fatal(err)
	}
	if len(me.ProjectRoles) != 1 || me.ProjectRoles["gc"] != domain.RoleMember {
		t.Errorf("project_roles = %v, want {gc: member}", me.ProjectRoles)
	}
}
