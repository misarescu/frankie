package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// M15.2, D188: a project admin who is no deployment administrator manages
// that project's members and settings, and nothing in another project.
func TestMembersManagementStopsAtTheProject_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "pa", "a long password 1", "")
	other, _ := createUserWithToken(t, f.st, "other", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, domain.PresetAdmin)

	gcSettings, zzSettings := f.url+"/api/projects/gc/settings", f.url+"/api/projects/zz/settings"
	if code, _ := flagsDo(t, http.MethodPut, gcSettings, tok, `{"flagCleanupDays":9}`); code != http.StatusOK {
		t.Errorf("PUT gc settings as project admin = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, zzSettings, tok, `{"flagCleanupDays":9}`); code != http.StatusForbidden {
		t.Errorf("PUT zz settings = %d, want 403", code)
	}

	member := fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, other.ID)
	if code, _ := flagsDo(t, http.MethodPut, member, tok, `{"role":"member"}`); code != http.StatusNoContent {
		t.Fatalf("PUT member as project admin = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/zz/members/%s", f.url, other.ID), tok, `{"role":"member"}`); code != http.StatusForbidden {
		t.Errorf("PUT member in zz = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member, tok, `{"role":"root"}`); code != http.StatusBadRequest {
		t.Errorf("PUT member with a role that does not exist = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member, tok, `{}`); code != http.StatusBadRequest {
		t.Errorf("PUT member without a role = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, "00000000-0000-0000-0000-000000000000"), tok, `{"role":"member"}`); code != http.StatusNotFound {
		t.Errorf("PUT member for no such user = %d, want 404", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, member, tok, ""); code != http.StatusNoContent {
		t.Errorf("DELETE member = %d, want 204", code)
	}
}

// M15.2, D187: adding a person makes the project visible to them; removing
// them hides it again at once.
func TestAddAndRemoveMemberChangesVisibility_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	p, pTok := createUserWithToken(t, f.st, "newcomer", "a long password 1", "")
	issue := f.url + "/api/issues/" + f.gcKey
	if code, _ := flagsDo(t, http.MethodGet, issue, pTok, ""); code != http.StatusForbidden {
		t.Fatalf("GET issue before joining = %d, want 403", code)
	}
	member := fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, p.ID)
	if code, _ := flagsDo(t, http.MethodPut, member, testToken, `{"role":"viewer"}`); code != http.StatusNoContent {
		t.Fatalf("PUT member as administrator = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, issue, pTok, ""); code != http.StatusOK {
		t.Errorf("GET issue after joining = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, member, testToken, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE member = %d, want 204", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, issue, pTok, ""); code != http.StatusForbidden {
		t.Errorf("GET issue after removal = %d, want 403", code)
	}
}

// M15.2, D187: a plain member cannot manage members.
func TestMemberCannotManageMembers_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	_, tok := createUserWithToken(t, f.st, "worker", "a long password 1", domain.PresetMember)
	other, _ := createUserWithToken(t, f.st, "someone", "a long password 1", "")
	if code, _ := flagsDo(t, http.MethodPut, fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, other.ID), tok, `{"role":"admin"}`); code != http.StatusForbidden {
		t.Errorf("PUT member as member = %d, want 403", code)
	}
}

// M15.2, D187: the members list shows each member's role and, for whoever
// manages members, the people who could be added; /api/auth/me carries the
// caller's admin flag and their access by project key prefix.
func TestProjectMembersListAndMe_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	viewer, viewerTok := createUserWithToken(t, f.st, "lister", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, viewer, domain.PresetViewer)
	createUserWithToken(t, f.st, "bystander", "a long password 1", "")

	read := func(tok string) (members []projectMemberJSON, people []personJSON) {
		t.Helper()
		code, body := flagsDo(t, http.MethodGet, f.url+"/api/projects/gc/members", tok, "")
		if code != http.StatusOK {
			t.Fatalf("GET members = %d: %s", code, body)
		}
		var out struct {
			Members []projectMemberJSON `json:"members"`
			People  []personJSON        `json:"people"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Members, out.People
	}
	members, people := read(viewerTok)
	if len(members) != 1 || members[0].Username != "lister" || members[0].Role != domain.PresetViewer {
		t.Errorf("members = %+v, want lister as viewer", members)
	}
	if len(people) != 0 {
		t.Errorf("a viewer was shown the people to add: %+v", people)
	}
	if _, people = read(testToken); len(people) != 3 { // the test admin, lister, bystander
		t.Errorf("people for the administrator = %+v, want 3", people)
	}
	if code, _ := flagsDo(t, http.MethodGet, f.url+"/api/projects/nope/members", viewerTok, ""); code != http.StatusNotFound {
		t.Errorf("GET members of no project = %d, want 404", code)
	}

	code, body := flagsDo(t, http.MethodGet, f.url+"/api/auth/me", viewerTok, "")
	if code != http.StatusOK {
		t.Fatalf("GET me = %d", code)
	}
	var me struct {
		User     struct{ Admin bool }         `json:"user"`
		Admin    bool                         `json:"admin"`
		Projects map[string]projectAccessJSON `json:"projects"`
		Roles    map[string]string            `json:"project_roles"`
	}
	if err := json.Unmarshal(body, &me); err != nil {
		t.Fatal(err)
	}
	gc := me.Projects["gc"]
	if me.Admin || me.User.Admin || len(me.Projects) != 1 || gc.Role != domain.PresetViewer || !gc.Permissions.Has(domain.PermViewProject) || gc.Permissions.Has(domain.PermRunIssues) {
		t.Errorf("me = %+v, want a viewer in gc only", me)
	}
	if me.Roles["gc"] != domain.PresetViewer {
		t.Errorf("project_roles = %v", me.Roles)
	}

	// An administrator has every permission in every project, a role only where a member.
	_, body = flagsDo(t, http.MethodGet, f.url+"/api/auth/me", testToken, "")
	var adminMe struct {
		Admin    bool                         `json:"admin"`
		Projects map[string]projectAccessJSON `json:"projects"`
	}
	if err := json.Unmarshal(body, &adminMe); err != nil {
		t.Fatal(err)
	}
	if !adminMe.Admin || len(adminMe.Projects) != 2 || len(adminMe.Projects["zz"].Permissions) != len(domain.Permissions) || adminMe.Projects["zz"].Role != "" {
		t.Errorf("administrator me = %+v", adminMe)
	}
}

// M15.2, D188: managing members grants no more than the manager holds: a role
// with members.manage alone cannot make its holder, or anyone, a project admin,
// nor change or remove a member who holds more than the manager does.
func TestMemberManagerCannotGrantMoreThanTheyHold_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	mm := customRole(t, f.st, "membership", domain.PermManageMembers)
	u, tok := createUserWithToken(t, f.st, "mm", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, mm)
	boss, _ := createUserWithToken(t, f.st, "boss", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, boss, domain.PresetAdmin)
	other, _ := createUserWithToken(t, f.st, "other", "a long password 1", "")
	member := func(id fmt.Stringer) string { return fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, id) }

	if code, _ := flagsDo(t, http.MethodPut, member(u.ID), tok, `{"role":"admin"}`); code != http.StatusForbidden {
		t.Errorf("make self project admin = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member(other.ID), tok, `{"role":"member"}`); code != http.StatusForbidden {
		t.Errorf("grant member (more than held) = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member(boss.ID), tok, `{"role":"viewer"}`); code != http.StatusForbidden {
		t.Errorf("demote the project admin = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodDelete, member(boss.ID), tok, ``); code != http.StatusForbidden {
		t.Errorf("remove the project admin = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, member(other.ID), tok, `{"role":"viewer"}`); code != http.StatusNoContent {
		t.Errorf("add a viewer = %d, want 204", code)
	}
	if acc, _, _ := f.st.UserProjectAccess(t.Context(), u.ID, f.gcProject.ID); acc.Role != mm {
		t.Errorf("manager's role = %q, want %q", acc.Role, mm)
	}
}
