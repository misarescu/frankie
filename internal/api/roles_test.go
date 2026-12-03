package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

type rolesBody struct {
	Permissions []permissionInfoJSON `json:"permissions"`
	Roles       []roleJSON           `json:"roles"`
}

func readRoles(t *testing.T, url, tok string) rolesBody {
	t.Helper()
	code, body := flagsDo(t, http.MethodGet, url+"/api/roles", tok, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/roles = %d: %s", code, body)
	}
	var out rolesBody
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// M15.2, D188: anyone signed in reads the catalogue and the roles; the
// presets are there with the permissions the domain declares.
func TestListRoles_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	_, tok := createUserWithToken(t, f.st, "reader", "a long password 1", domain.PresetViewer)
	got := readRoles(t, f.url, tok)
	if len(got.Permissions) != len(domain.Permissions) || got.Permissions[0].Key != domain.PermViewProject || got.Permissions[0].Label == "" {
		t.Errorf("permissions = %+v", got.Permissions)
	}
	names := []string{}
	for _, r := range got.Roles {
		names = append(names, r.Name)
		if !r.Preset || !r.Permissions.Has(domain.PermViewProject) {
			t.Errorf("role %+v is not a preset holding project.view", r)
		}
	}
	if !slices.Equal(names, []string{"admin", "member", "viewer"}) {
		t.Errorf("roles = %v", names)
	}
	if code, _ := flagsDo(t, http.MethodGet, f.url+"/api/roles", "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET /api/roles without a token = %d, want 401", code)
	}
}

// M15.2, D188: an administrator creates, edits and deletes roles; each change
// is recorded; the refusals are 400 (bad input, renaming a preset), 409 (name
// taken, preset or role in use) and 404.
func TestRoleCRUD_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	roles := f.url + "/api/roles"

	code, body := flagsDo(t, http.MethodPost, roles, testToken, `{"name":"releaser-less","description":"no releases","permissions":["issues.run","issues.run"]}`)
	if code != http.StatusCreated {
		t.Fatalf("POST role = %d: %s", code, body)
	}
	var created roleJSON
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Name != "releaser-less" || created.Preset || !slices.Equal(created.Permissions, domain.PermissionSet{domain.PermRunIssues, domain.PermViewProject}) {
		t.Errorf("created = %+v, want issues.run with project.view added", created)
	}
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"duplicate", "POST", "", `{"name":"releaser-less","permissions":[]}`, http.StatusConflict},
		{"bad name", "POST", "", `{"name":"Not Valid","permissions":[]}`, http.StatusBadRequest},
		{"unknown permission", "POST", "", `{"name":"odd","permissions":["fly"]}`, http.StatusBadRequest},
		{"rename a preset", "PUT", "/viewer", `{"name":"watcher","permissions":[]}`, http.StatusBadRequest},
		{"edit a missing role", "PUT", "/ghost", `{"name":"ghost","permissions":[]}`, http.StatusNotFound},
		{"delete a preset", "DELETE", "/member", ``, http.StatusConflict},
		{"delete a missing role", "DELETE", "/ghost", ``, http.StatusNotFound},
	} {
		if code, b := flagsDo(t, tc.method, roles+tc.path, testToken, tc.body); code != tc.want {
			t.Errorf("%s = %d (%s), want %d", tc.name, code, b, tc.want)
		}
	}

	// A preset's permissions are editable.
	if code, b := flagsDo(t, http.MethodPut, roles+"/viewer", testToken, `{"name":"viewer","description":"read","permissions":["specs.edit"]}`); code != http.StatusOK {
		t.Errorf("edit the viewer preset = %d: %s", code, b)
	}

	// A role in use by a member, or by an invite, is not deleted.
	u, _ := createUserWithToken(t, f.st, "holder", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, "releaser-less")
	if code, _ := flagsDo(t, http.MethodDelete, roles+"/releaser-less", testToken, ""); code != http.StatusConflict {
		t.Errorf("delete a role a member holds = %d, want 409", code)
	}
	if n := roleMembers(t, f.url, "releaser-less"); n != 1 {
		t.Errorf("members of releaser-less = %d, want 1", n)
	}
	if code, _ := flagsDo(t, http.MethodDelete, fmt.Sprintf("%s/api/projects/gc/members/%s", f.url, u.ID), testToken, ""); code != http.StatusNoContent {
		t.Fatalf("remove the member = %d", code)
	}
	if code, b := flagsDo(t, http.MethodPost, f.url+"/api/invites", testToken, `{"projects":[{"project":"gc","role":"releaser-less"}]}`); code != http.StatusCreated {
		t.Fatalf("invite = %d: %s", code, b)
	}
	if n := roleMembers(t, f.url, "releaser-less"); n != 1 {
		t.Errorf("members of releaser-less counting a pending invite = %d, want 1", n)
	}
	if code, _ := flagsDo(t, http.MethodDelete, roles+"/releaser-less", testToken, ""); code != http.StatusConflict {
		t.Errorf("delete a role an invite holds = %d, want 409", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, roles, testToken, `{"name":"spare","permissions":[]}`); code != http.StatusCreated {
		t.Fatal("create spare")
	}
	if code, _ := flagsDo(t, http.MethodDelete, roles+"/spare", testToken, ""); code != http.StatusNoContent {
		t.Errorf("delete an unused role = %d, want 204", code)
	}

	// Each change is in the administrators' change record.
	_, b := flagsDo(t, http.MethodGet, f.url+"/api/settings/changes", testToken, "")
	var changes []settingsChangeJSON
	if err := json.Unmarshal(b, &changes); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, c := range changes {
		kinds[c.Kind]++
		if c.Actor != testActorName {
			t.Errorf("change %s by %q, want %q", c.Kind, c.Actor, testActorName)
		}
	}
	if kinds["role.created"] != 2 || kinds["role.updated"] != 1 || kinds["role.deleted"] != 1 {
		t.Errorf("recorded changes = %v, want 2 created, 1 updated, 1 deleted", kinds)
	}
}

func roleMembers(t *testing.T, url, name string) int {
	t.Helper()
	for _, r := range readRoles(t, url, testToken).Roles {
		if r.Name == name {
			return r.Members
		}
	}
	t.Fatalf("no role %s", name)
	return 0
}

// M15.2, D187: the last active administrator cannot be demoted or disabled,
// and an administrator cannot drop their own access.
func TestLastAdministratorStays_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	_, users := flagsDo(t, http.MethodGet, f.url+"/api/users", testToken, "")
	var list []userJSON
	if err := json.Unmarshal(users, &list); err != nil {
		t.Fatal(err)
	}
	self := list[0].ID
	if code, _ := flagsDo(t, http.MethodPatch, f.url+"/api/users/"+self.String(), testToken, `{"admin":false}`); code != http.StatusConflict {
		t.Errorf("demote yourself, the last administrator = %d, want 409", code)
	}
	second, _ := createUserWithToken(t, f.st, "second", "a long password 1", domain.PresetAdmin)
	if code, _ := flagsDo(t, http.MethodPatch, f.url+"/api/users/"+self.String(), testToken, `{"admin":false}`); code != http.StatusConflict {
		t.Errorf("an administrator dropping their own access = %d, want 409", code)
	}
	if code, _ := flagsDo(t, http.MethodPatch, f.url+"/api/users/"+second.ID.String(), testToken, `{"admin":false}`); code != http.StatusOK {
		t.Errorf("demote another administrator = %d, want 200", code)
	}
	// The remaining administrator is again the last one.
	if _, err := f.st.SetUserAdmin(t.Context(), self, false); err == nil {
		t.Error("the store demoted the last administrator")
	}
}
