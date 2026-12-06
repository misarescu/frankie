package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// accessFixture is two projects, gc (the test run's) and zz, with a step, a
// question, a pending gate and an issue in each, and a release of each with
// a pending release gate.
type accessFixture struct {
	st                   *store.Store
	url                  string
	gcKey, zzKey         string
	gcProject, zzProject domain.Project
	gcStep, zzStep       domain.StepRun
	gcQuestion           domain.Question
	gcGate, zzGate       domain.StepRun // pending gates of the issues' runs
	gcRelGate, zzRelGate domain.StepRun // pending gates of the releases' runs
	gcRelease            domain.Release
}

func newAccessFixture(t *testing.T) accessFixture {
	t.Helper()
	st, srv, run, _ := testServerWith(t, &fakeSignaler{})
	ctx := t.Context()
	f := accessFixture{st: st, url: srv.URL}
	gcIssue, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	f.gcKey = gcIssue.Key
	if f.gcProject, err = st.GetProject(ctx, gcIssue.ProjectID); err != nil {
		t.Fatal(err)
	}
	f.gcStep = stepIn(t, st, run, "implement", domain.StepAgent, domain.ExecRunning)
	f.gcQuestion = askedQuestion(t, st, f.gcStep, "q1")
	f.gcGate = pendingGate(t, st, run)

	if f.zzProject, err = st.CreateProject(ctx, "misarescu/zz", "zz"); err != nil {
		t.Fatal(err)
	}
	zzIssue, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: f.zzProject.ID, Type: domain.IssueTask, Title: "zz work", Status: domain.IssueRunning, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	f.zzKey = zzIssue.Key
	zzRun, err := st.CreateRun(ctx, store.NewRun{IssueID: zzIssue.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue-zz-1"})
	if err != nil {
		t.Fatal(err)
	}
	f.zzStep = stepIn(t, st, zzRun, "implement", domain.StepAgent, domain.ExecRunning)
	f.zzGate = pendingGate(t, st, zzRun)

	release := func(p domain.Project, sha string) (domain.Release, domain.StepRun) {
		rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: "o/" + p.KeyPrefix, SHA: sha})
		if err != nil {
			t.Fatal(err)
		}
		rr, err := st.CreateRun(ctx, store.NewRun{ReleaseID: rel.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "release-agent", TemporalWorkflowID: "release/" + p.KeyPrefix})
		if err != nil {
			t.Fatal(err)
		}
		return rel, pendingGate(t, st, rr)
	}
	f.gcRelease, f.gcRelGate = release(f.gcProject, "aaaaaaa1")
	_, f.zzRelGate = release(f.zzProject, "bbbbbbb1")
	return f
}

// customRole creates a role with the permissions and returns its name.
func customRole(t *testing.T, st *store.Store, name string, perms ...domain.Permission) string {
	t.Helper()
	if _, err := st.CreateRole(t.Context(), domain.ProjectRole{Name: name, Permissions: perms}); err != nil {
		t.Fatal(err)
	}
	return name
}

// joinAs makes the person a member of the project with the role.
func joinAs(t *testing.T, st *store.Store, p domain.Project, u domain.User, role string) {
	t.Helper()
	if err := st.SetProjectMemberRole(t.Context(), p.ID, u.ID, role, "root"); err != nil {
		t.Fatal(err)
	}
}

// M15.2, D188: each write takes the permission of what it changes, in the
// project it acts on; a role holding one permission passes its routes and is
// refused the others.
func TestPermissionsGateWrites_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	api := f.url + "/api"
	type action struct {
		name   string
		perm   domain.Permission
		method string
		url    string
		body   string
	}
	startBody := func(key string) string { return fmt.Sprintf(`{"keys":[%q]}`, key) }
	actions := func(key string, step, gate, relGate domain.StepRun, project string) []action {
		return []action{
			{"start", domain.PermRunIssues, "POST", api + "/issues/start", startBody(key)},
			{"retry", domain.PermRunIssues, "POST", api + "/issues/" + key + "/retry", `{}`},
			{"cancel", domain.PermRunIssues, "POST", api + "/issues/" + key + "/cancel", `{"reason":"x"}`},
			{"complete", domain.PermRunIssues, "POST", api + "/issues/" + key + "/complete", `{}`},
			{"stop", domain.PermRunIssues, "POST", api + "/issues/stop", startBody(key)},
			{"archive drafts", domain.PermRunIssues, "POST", api + "/issues/archive", startBody(key)},
			{"merge duplicates", domain.PermRunIssues, "POST", api + "/issues/merge-duplicates", startBody(key)},
			{"mark drafts ready", domain.PermEditSpecs, "POST", api + "/issues/ready", startBody(key)},
			{"revert", domain.PermDecideChanges, "POST", api + "/issues/" + key + "/revert", `{"reason":"x"}`},
			{"write an issue", domain.PermWriteIssues, "POST", api + "/projects/" + project + "/issues", `{"title":"t","type":"task"}`},
			{"plan an idea", domain.PermWriteIssues, "POST", api + "/projects/" + project + "/ideas", `{"text":"x"}`},
			{"edit spec", domain.PermEditSpecs, "PUT", api + "/issues/" + key + "/spec", `{"spec":"text"}`},
			{"decide spec", domain.PermEditSpecs, "POST", api + "/issues/" + key + "/spec", `{"decision":"approve"}`},
			{"decide a change gate", domain.PermDecideChanges, "POST", api + "/gates/" + gate.ID.String() + "/decision", `{"decision":"approve"}`},
			{"decide a release gate", domain.PermDecideReleases, "POST", api + "/gates/" + relGate.ID.String() + "/decision", `{"decision":"approve"}`},
			{"resume a rollout", domain.PermDecideReleases, "POST", api + "/projects/" + project + "/flags/new-ui/rollout", `{}`},
			{"start a verify run", domain.PermRunVerify, "POST", api + "/projects/" + project + "/verify/runs", `{"target":"staging"}`},
			{"steer", domain.PermInteractAgents, "POST", api + "/steps/" + step.ID.String() + "/steer", `{"text":"go"}`},
			{"abort", domain.PermInteractAgents, "POST", api + "/steps/" + step.ID.String() + "/abort", `{"reason":"x"}`},
			{"validate workflows", domain.PermEditWorkflows, "POST", api + "/projects/" + project + "/workflows/validate", `{}`},
			{"edit settings", domain.PermProjectSettings, "PUT", api + "/projects/" + project + "/settings", `{"flagCleanupDays":7}`},
			{"manage members", domain.PermManageMembers, "PUT", api + "/projects/" + project + "/members/" + uuid.NewString(), `{"role":"viewer"}`},
		}
	}
	answer := action{"answer", domain.PermInteractAgents, "POST", api + "/questions/" + f.gcQuestion.ID.String() + "/answer", `{"text":"8080"}`}

	// One custom role per permission, held in gc only.
	for i, perm := range domain.Permissions {
		if perm.Key == domain.PermViewProject {
			continue
		}
		role := customRole(t, f.st, fmt.Sprintf("only-%d", i), perm.Key)
		u, tok := createUserWithToken(t, f.st, fmt.Sprintf("holder%d", i), "a long password 1", "")
		joinAs(t, f.st, f.gcProject, u, role)
		t.Run(string(perm.Key), func(t *testing.T) {
			gc := append(actions(f.gcKey, f.gcStep, f.gcGate, f.gcRelGate, "gc"), answer)
			for _, a := range gc {
				code, _ := flagsDo(t, a.method, a.url, tok, a.body)
				if a.perm == perm.Key && code == http.StatusForbidden {
					t.Errorf("%s in gc: 403 with %s", a.name, perm.Key)
				}
				if a.perm != perm.Key && code != http.StatusForbidden {
					t.Errorf("%s in gc = %d without %s, want 403", a.name, code, a.perm)
				}
			}
			// The same routes in zz, where the person has no role at all.
			for _, a := range actions(f.zzKey, f.zzStep, f.zzGate, f.zzRelGate, "zz") {
				if code, _ := flagsDo(t, a.method, a.url, tok, a.body); code != http.StatusForbidden {
					t.Errorf("%s in zz = %d, want 403", a.name, code)
				}
			}
		})
	}
}

// M15.2, D187: a person in gc only is refused on every zz route and sees
// nothing of zz in any list; an administrator sees both.
func TestMemberSeesOnlyTheirProjects_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	dan, danTok := createUserWithToken(t, f.st, "dan", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, dan, domain.PresetMember)
	api := f.url + "/api"

	for _, path := range []string{
		"/projects/zz/settings", "/projects/zz/flags", "/projects/zz/workflows", "/projects/zz/merge-queue",
		"/projects/zz/members", "/projects/zz/repositories", "/issues?project=misarescu/zz", "/issues/" + f.zzKey,
		"/releases?project=misarescu/zz",
	} {
		if code, _ := flagsDo(t, http.MethodGet, api+path, danTok, ""); code != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", path, code)
		}
	}
	for _, a := range []struct{ method, path, body string }{
		{"POST", "/gates/" + f.zzGate.ID.String() + "/decision", `{"decision":"approve"}`},
		{"POST", "/steps/" + f.zzStep.ID.String() + "/steer", `{"text":"x"}`},
		{"POST", "/issues/start", fmt.Sprintf(`{"keys":[%q]}`, f.zzKey)},
		{"POST", "/projects/zz/issues", `{"title":"t","type":"task"}`},
	} {
		if code, _ := flagsDo(t, a.method, api+a.path, danTok, a.body); code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", a.method, a.path, code)
		}
	}
	if code, _ := flagsDo(t, http.MethodGet, api+"/issues/"+f.gcKey, danTok, ""); code != http.StatusOK {
		t.Errorf("GET gc issue = %d, want 200", code)
	}

	list := func(tok, path string) []map[string]any {
		t.Helper()
		code, body := flagsDo(t, http.MethodGet, api+path, tok, "")
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, code, body)
		}
		var out []map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, body)
		}
		return out
	}
	count := func(rows []map[string]any, field, want string) int {
		n := 0
		for _, r := range rows {
			if s, _ := r[field].(string); s == want {
				n++
			}
		}
		return n
	}

	projects := list(danTok, "/projects")
	if len(projects) != 1 || projects[0]["key_prefix"] != "gc" {
		t.Errorf("dan's projects = %v, want gc only", projects)
	}
	if got := len(list(testToken, "/projects")); got != 2 {
		t.Errorf("the administrator sees %d projects, want 2", got)
	}

	approvals := list(danTok, "/approvals")
	if len(approvals) != 2 || count(approvals, "project", "zz") != 0 {
		t.Errorf("dan's approvals = %v, want gc's change gate and release gate", approvals)
	}
	adminApprovals := list(testToken, "/approvals")
	if len(adminApprovals) != 4 || count(adminApprovals, "project", "zz") != 2 || count(adminApprovals, "project", "gc") != 2 {
		t.Errorf("the administrator's approvals = %v, want 2 in each project", adminApprovals)
	}

	runs := list(danTok, "/runs")
	adminRuns := list(testToken, "/runs")
	if len(runs) != 2 || len(adminRuns) != 4 {
		t.Errorf("runs: dan %d, administrator %d; want 2 and 4", len(runs), len(adminRuns))
	}
	for _, r := range runs {
		if k, _ := r["IssueKey"].(string); k == f.zzKey {
			t.Errorf("dan sees the zz run %v", r)
		}
	}
	if q := list(danTok, "/questions"); len(q) != 1 || q[0]["project"] != "gc" {
		t.Errorf("dan's questions = %v, want gc's", q)
	}
	for _, path := range []string{"/specs", "/plans", "/triage"} {
		if rows := list(danTok, path); len(rows) != 0 {
			t.Errorf("GET %s = %v, want none", path, rows)
		}
	}
}

// M15.2, D188: a custom role without gates.releases is refused on a release
// run's gate yet can start issues; editing the role's permissions changes the
// result on the next request.
func TestCustomRoleWithoutReleaseGates_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	role := customRole(t, f.st, "releaser-less", domain.PermRunIssues, domain.PermDecideChanges)
	u, tok := createUserWithToken(t, f.st, "rl", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, role)
	api := f.url + "/api"
	decide := func(gate domain.StepRun) int {
		code, _ := flagsDo(t, http.MethodPost, api+"/gates/"+gate.ID.String()+"/decision", tok, `{"decision":"approve"}`)
		return code
	}
	start := func() int {
		code, _ := flagsDo(t, http.MethodPost, api+"/issues/start", tok, fmt.Sprintf(`{"keys":[%q]}`, f.gcKey))
		return code
	}

	if code := decide(f.gcRelGate); code != http.StatusForbidden {
		t.Errorf("release gate without gates.releases = %d, want 403", code)
	}
	if code := decide(f.gcGate); code == http.StatusForbidden {
		t.Errorf("change-request gate with gates.changes: 403, want it allowed")
	}
	if code := start(); code == http.StatusForbidden {
		t.Errorf("start with issues.run: 403, want it allowed")
	}

	edit := func(perms ...domain.Permission) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": role, "description": "", "permissions": perms})
		if code, b := flagsDo(t, http.MethodPut, api+"/roles/"+role, testToken, string(body)); code != http.StatusOK {
			t.Fatalf("PUT role = %d: %s", code, b)
		}
	}
	edit(domain.PermRunIssues, domain.PermDecideChanges, domain.PermDecideReleases)
	if code := decide(f.gcRelGate); code == http.StatusForbidden {
		t.Errorf("release gate after granting gates.releases: still 403")
	}
	edit(domain.PermDecideChanges)
	if code := decide(f.gcRelGate); code != http.StatusForbidden {
		t.Errorf("release gate after revoking gates.releases = %d, want 403", code)
	}
	if code := start(); code != http.StatusForbidden {
		t.Errorf("start after revoking issues.run = %d, want 403", code)
	}
}

// M15.2, D187: starting issues of two projects needs issues.run in both.
func TestStartIssuesAcrossProjects_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "split", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, domain.PresetMember)
	joinAs(t, f.st, f.zzProject, u, domain.PresetViewer)
	both := fmt.Sprintf(`{"keys":[%q,%q]}`, f.gcKey, f.zzKey)
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, both); code != http.StatusForbidden {
		t.Errorf("start across gc and zz with viewer in zz = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, fmt.Sprintf(`{"keys":[%q]}`, f.gcKey)); code == http.StatusForbidden {
		t.Error("start in gc alone: 403, want it allowed")
	}
	joinAs(t, f.st, f.zzProject, u, domain.PresetMember)
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, both); code == http.StatusForbidden {
		t.Error("start across both as member in both: 403, want it allowed")
	}
}

// M15.2, D187: the deployment administrator's routes refuse a project admin.
func TestAdministratorRoutesRefuseMembers_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "pa", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, u, domain.PresetAdmin)
	for _, url := range []string{"/users", "/invites", "/connections", "/repositories", "/settings/changes"} {
		if code, _ := flagsDo(t, http.MethodGet, f.url+"/api"+url, tok, ""); code != http.StatusForbidden {
			t.Errorf("GET %s as project admin = %d, want 403", url, code)
		}
	}
	for _, r := range []struct{ method, path, body string }{
		{"POST", "/providers", `{}`},
		{"POST", "/roles", `{"name":"x","permissions":[]}`},
		{"PUT", "/roles/member", `{"name":"member","permissions":[]}`},
		{"DELETE", "/roles/viewer", ``},
		{"PATCH", "/projects/gc", `{"name":"x"}`},
		{"POST", "/projects/gc/repositories", `{}`},
	} {
		if code, _ := flagsDo(t, r.method, f.url+"/api"+r.path, tok, r.body); code != http.StatusForbidden {
			t.Errorf("%s %s as project admin = %d, want 403", r.method, r.path, code)
		}
	}
	// Reading the role catalogue and the project's repositories is allowed.
	if code, _ := flagsDo(t, http.MethodGet, f.url+"/api/roles", tok, ""); code != http.StatusOK {
		t.Errorf("GET /api/roles = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, f.url+"/api/projects/gc/repositories", tok, ""); code != http.StatusOK {
		t.Errorf("GET gc repositories = %d, want 200", code)
	}
}

// M15.2, D187: the start route reads the keys the way the handler does, so a
// body the handler accepts cannot name an issue the guard did not check (JSON
// with trailing bytes, which json.Unmarshal refuses and the handler's decoder
// reads).
func TestStartIssuesTrailingBodyIsChecked_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	dan, tok := createUserWithToken(t, f.st, "dan", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, dan, domain.PresetMember)
	for _, body := range []string{
		fmt.Sprintf(`{"keys":[%q]} trailing`, f.zzKey),
		fmt.Sprintf(`{"keys":[%q]}`, f.zzKey) + strings.Repeat(" ", maxInterventionBody),
	} {
		code, b := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, body)
		if code != http.StatusForbidden && code != http.StatusBadRequest {
			t.Errorf("start zz with a padded body = %d (%.80s), want 403 or 400", code, b)
		}
	}
	is, err := f.st.GetIssueByKey(t.Context(), f.zzKey)
	if err != nil {
		t.Fatal(err)
	}
	if is.StartRequestedAt != nil {
		t.Errorf("%s was asked to start by a person who is no member of zz", f.zzKey)
	}
}

// M15.2, D187: a run that exists but belongs to no project (a preview check of
// a repository no project links any more) is the administrator's: a member of
// another project cannot read it or act on it.
func TestRunOfNoProjectIsAdministrators_M15_2(t *testing.T) {
	f := newAccessFixture(t)
	ctx := t.Context()
	dan, tok := createUserWithToken(t, f.st, "dan", "a long password 1", "")
	joinAs(t, f.st, f.gcProject, dan, domain.PresetMember)
	pc, err := f.st.UpsertPreviewCheck(ctx, store.NewPreviewCheck{Repo: "o/unlinked", Number: 3, ChangeRequestURL: "https://github.com/o/unlinked/pull/3",
		Title: "t", Branch: "b", BaseBranch: "main", HeadSHA: "ccccccc1", TemporalWorkflowID: "preview-check/o/unlinked/3"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.CreateRun(ctx, store.NewRun{PreviewCheckID: pc.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1",
		TemporalWorkflowID: "preview-check/o/unlinked/3"})
	if err != nil {
		t.Fatal(err)
	}
	step := stepIn(t, f.st, run, "implement", domain.StepAgent, domain.ExecRunning)
	question := askedQuestion(t, f.st, step, "q-orphan")
	gate := pendingGate(t, f.st, run)
	api := f.url + "/api"
	for _, a := range []struct{ method, path, body string }{
		{"GET", "/runs/" + run.ID.String(), ""},
		{"GET", "/runs/" + run.ID.String() + "/events", ""},
		{"GET", "/runs/" + run.ID.String() + "/steps", ""},
		{"POST", "/gates/" + gate.ID.String() + "/decision", `{"decision":"approve"}`},
		{"POST", "/steps/" + step.ID.String() + "/steer", `{"text":"x"}`},
		{"POST", "/steps/" + step.ID.String() + "/abort", `{"reason":"x"}`},
		{"POST", "/questions/" + question.ID.String() + "/answer", `{"text":"x"}`},
	} {
		if code, _ := flagsDo(t, a.method, api+a.path, tok, a.body); code != http.StatusForbidden {
			t.Errorf("%s %s as a gc member = %d, want 403", a.method, a.path, code)
		}
	}
	if code, b := flagsDo(t, http.MethodGet, api+"/runs/"+run.ID.String(), testToken, ""); code != http.StatusOK {
		t.Errorf("GET the run as administrator = %d: %s", code, b)
	}
}
