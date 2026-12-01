package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// accessFixture is two projects, gc (the test run's) and zz, with a step, a
// question and an issue in each.
type accessFixture struct {
	st                   *store.Store
	url                  string
	gcKey, zzKey         string
	gcProject, zzProject domain.Project
	gcStep, zzStep       domain.StepRun
	gcQuestion           domain.Question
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
	return f
}

// D173: a route that acts on a project takes the caller's role in that
// project, which is their override there or else their deployment role.
func TestProjectRoleOverridesGateWrites(t *testing.T) {
	f := newAccessFixture(t)

	// An action names a route in gc and the same route in zz.
	type action struct {
		name         string
		method       string
		gc, zz, body string
	}
	api := f.url + "/api"
	actions := []action{
		{"start", "POST", api + "/issues/start", api + "/issues/start", ""},
		{"retry", "POST", api + "/issues/" + f.gcKey + "/retry", api + "/issues/" + f.zzKey + "/retry", `{}`},
		{"cancel", "POST", api + "/issues/" + f.gcKey + "/cancel", api + "/issues/" + f.zzKey + "/cancel", `{"reason":"x"}`},
		{"decide gate", "POST", api + "/gates/" + f.gcStep.ID.String() + "/decision", api + "/gates/" + f.zzStep.ID.String() + "/decision", `{"decision":"approve"}`},
		{"steer", "POST", api + "/steps/" + f.gcStep.ID.String() + "/steer", api + "/steps/" + f.zzStep.ID.String() + "/steer", `{"text":"go"}`},
		{"abort", "POST", api + "/steps/" + f.gcStep.ID.String() + "/abort", api + "/steps/" + f.zzStep.ID.String() + "/abort", `{"reason":"x"}`},
		{"answer", "POST", api + "/questions/" + f.gcQuestion.ID.String() + "/answer", "", `{"text":"8080"}`},
		{"settings", "PUT", api + "/projects/gc/settings", api + "/projects/zz/settings", `{"flagCleanupDays":7}`},
		{"edit spec", "PUT", api + "/issues/" + f.gcKey + "/spec", api + "/issues/" + f.zzKey + "/spec", `{"spec":"text"}`},
	}
	startBody := func(key string) string { return fmt.Sprintf(`{"keys":[%q]}`, key) }

	cases := []struct {
		name       string
		deployment domain.Role
		gc, zz     domain.Role // overrides, "" for none
		gcOK, zzOK bool
	}{
		{"member without override", domain.RoleMember, "", "", true, true},
		{"member demoted to viewer in gc", domain.RoleMember, domain.RoleViewer, "", false, true},
		{"admin demoted to viewer in gc", domain.RoleAdmin, domain.RoleViewer, "", false, true},
		{"viewer promoted to member in gc", domain.RoleViewer, domain.RoleMember, "", true, false},
		{"viewer promoted to admin in gc", domain.RoleViewer, domain.RoleAdmin, "", true, false},
		{"viewer without override", domain.RoleViewer, "", "", false, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, tok := createUserWithToken(t, f.st, fmt.Sprintf("person%d", i), "a long password 1", tc.deployment)
			for project, role := range map[uuid.UUID]domain.Role{f.gcProject.ID: tc.gc, f.zzProject.ID: tc.zz} {
				if role != "" {
					if err := f.st.SetProjectMemberRole(t.Context(), project, u.ID, role, "root"); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, a := range actions {
				body := a.body
				gc, zz := a.gc, a.zz
				for _, side := range []struct {
					where string
					url   string
					ok    bool
					key   string
				}{{"gc", gc, tc.gcOK, f.gcKey}, {"zz", zz, tc.zzOK, f.zzKey}} {
					if side.url == "" {
						continue
					}
					b := body
					if a.name == "start" {
						b = startBody(side.key)
					}
					code, _ := flagsDo(t, a.method, side.url, tok, b)
					if side.ok && code == http.StatusForbidden {
						t.Errorf("%s in %s: 403, want it allowed", a.name, side.where)
					}
					if !side.ok && code != http.StatusForbidden {
						t.Errorf("%s in %s = %d, want 403", a.name, side.where, code)
					}
				}
			}
		})
	}
}

// D173: starting issues of two projects needs the role in both.
func TestStartIssuesAcrossProjects(t *testing.T) {
	f := newAccessFixture(t)
	u, tok := createUserWithToken(t, f.st, "split", "a long password 1", domain.RoleMember)
	if err := f.st.SetProjectMemberRole(t.Context(), f.zzProject.ID, u.ID, domain.RoleViewer, "root"); err != nil {
		t.Fatal(err)
	}
	both := fmt.Sprintf(`{"keys":[%q,%q]}`, f.gcKey, f.zzKey)
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, both); code != http.StatusForbidden {
		t.Errorf("start across gc and zz with viewer in zz = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, fmt.Sprintf(`{"keys":[%q]}`, f.gcKey)); code == http.StatusForbidden {
		t.Error("start in gc alone: 403, want it allowed")
	}
	if _, err := f.st.ClearProjectMemberRole(t.Context(), f.zzProject.ID, u.ID, "root"); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPost, f.url+"/api/issues/start", tok, both); code == http.StatusForbidden {
		t.Error("start across both after the override is cleared: 403, want it allowed")
	}
}
