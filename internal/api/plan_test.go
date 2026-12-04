package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// fakePlanner records what the planner would be started with.
type fakePlanner struct {
	mu  sync.Mutex
	got []activities.IssueRunInput
	err error
}

func (f *fakePlanner) StartPlan(_ context.Context, in activities.IssueRunInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, in)
	return nil
}

var testBreakdown = domain.IssueBreakdown{Summary: "search in two steps", Items: []domain.PlanItem{
	{ID: "s1", Type: domain.IssueStory, Title: "Search", Body: "Find books."},
	{ID: "t1", Type: domain.IssueTask, Title: "Index titles", Body: "Index.", Parent: "s1"},
	{ID: "t2", Type: domain.IssueTask, Title: "Search box", Body: "The box.", Parent: "s1", BlockedBy: []string{"t1"}},
}}

// planServer serves the API with a fake host and a fake planner behind it, and
// a project (wdg) whose primary repository is acme/widgets.
func planServer(t *testing.T) (st *store.Store, url string, host *fakeHost, planner *fakePlanner, p domain.Project) {
	t.Helper()
	host, planner = &fakeHost{Base: trackertest.Base{ScopeName: queueRepo}}, &fakePlanner{}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		w := &issuewrite.Writer{Trackers: trackertest.Resolver{Tracker: host}, Store: s.Store, Label: "factory"}
		s.IssueWriter, s.PlanWriter, s.Planner = w, w, planner
	})
	return st, srv.URL, host, planner, queueProject(t, st)
}

// proposedPlan stands in for the planner on an epic: a planning run that returned the breakdown.
func proposedPlan(t *testing.T, st *store.Store, epic domain.Issue, b domain.IssueBreakdown) {
	t.Helper()
	r, err := st.CreateRun(t.Context(), store.NewRun{IssueID: epic.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "plan@1", TemporalWorkflowID: "plan-" + epic.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPlan(t.Context(), epic.ID, r.ID, domain.PlanBreakdown, b); err != nil {
		t.Fatal(err)
	}
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return v
}

// D178: a member asks for a plan of an epic; the planner starts with the epic's
// existing issues, and nothing is written.
func TestStartPlan(t *testing.T) {
	st, url, host, planner, p := planServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	child := syncedIssue(t, st, p, 2, domain.IssueTask)
	if _, err := st.SetIssueParent(t.Context(), child.ID, &epic.ID); err != nil {
		t.Fatal(err)
	}
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan", memberTok, `{}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST = %d %s", code, raw)
	}
	if len(planner.got) != 1 {
		t.Fatalf("planner started %d times", len(planner.got))
	}
	in := planner.got[0]
	if in.IssueKey != epic.Key || in.Type != "epic" || in.Repo != queueRepo || in.BaseBranch != "main" || in.PlanFeedback != "" ||
		len(in.Children) != 1 || in.Children[0].Key != child.Key || in.Children[0].Title != child.Title {
		t.Errorf("planner input = %+v", in)
	}
	if len(host.got) != 0 {
		t.Errorf("planning wrote to the host: %+v", host.got)
	}
}

// D178, D214: any issue that is not a bug and exists on the git host is planned,
// by a member, once at a time.
func TestStartPlanRefusals(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	epic, bug := syncedIssue(t, st, p, 1, domain.IssueEpic), syncedIssue(t, st, p, 2, domain.IssueBug)
	local, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueEpic, Title: "local", CreatedBy: "x"})
	if err != nil {
		t.Fatal(err)
	}
	canceled := syncedIssue(t, st, p, 3, domain.IssueEpic)
	if _, err := st.TransitionIssue(t.Context(), canceled.ID, domain.IssueDraft, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	viewer, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	post := func(tok, key string) int {
		code, _ := flagsDo(t, http.MethodPost, url+"/api/issues/"+key+"/plan", tok, `{}`)
		return code
	}

	for name, tt := range map[string]struct {
		tok, key string
		want     int
	}{
		"a viewer":               {viewerTok, epic.Key, http.StatusForbidden},
		"no token":               {"", epic.Key, http.StatusUnauthorized},
		"an unknown issue":       {memberTok, "wdg-999", http.StatusNotFound},
		"a bug":                  {memberTok, bug.Key, http.StatusUnprocessableEntity},
		"an epic with no source": {memberTok, local.Key, http.StatusConflict},
		"a canceled epic":        {memberTok, canceled.Key, http.StatusConflict},
	} {
		if code := post(tt.tok, tt.key); code != tt.want {
			t.Errorf("%s: POST = %d, want %d", name, code, tt.want)
		}
	}

	// A member demoted to viewer in this project is refused there (D173).
	if err := st.SetProjectMemberRole(t.Context(), p.ID, viewer.ID, domain.PresetMember, "root"); err != nil {
		t.Fatal(err)
	}
	if code := post(viewerTok, epic.Key); code != http.StatusAccepted {
		t.Errorf("a viewer made a member of the project: POST = %d, want 202", code)
	}
	if code := post(viewerTok, epic.Key); code != http.StatusAccepted {
		t.Errorf("planning again with nothing running: POST = %d, want 202", code)
	}

	// A planning run in flight, or a proposal waiting, blocks another.
	st2, url2, _, planner2, p2 := planServer(t)
	e2 := syncedIssue(t, st2, p2, 1, domain.IssueEpic)
	_, tok2 := createUserWithToken(t, st2, "member2", "member password 2", domain.PresetMember)
	r, err := st2.CreateRun(t.Context(), store.NewRun{IssueID: e2.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "plan@1", TemporalWorkflowID: "plan-" + e2.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if code, raw := flagsDo(t, http.MethodPost, url2+"/api/issues/"+e2.Key+"/plan", tok2, `{}`); code != http.StatusConflict || !strings.Contains(string(raw), "already working") {
		t.Errorf("planning while the planner runs = %d %s, want 409", code, raw)
	}
	if err := st2.RecordPlan(t.Context(), e2.ID, r.ID, domain.PlanBreakdown, testBreakdown); err != nil {
		t.Fatal(err)
	}
	if code, raw := flagsDo(t, http.MethodPost, url2+"/api/issues/"+e2.Key+"/plan", tok2, `{}`); code != http.StatusConflict || !strings.Contains(string(raw), "already waits") {
		t.Errorf("planning with a proposal waiting = %d %s, want 409", code, raw)
	}
	if len(planner2.got) != 0 || len(planner.got) != 2 {
		t.Errorf("planner started %d and %d times", len(planner.got), len(planner2.got))
	}

	// A planner that cannot start is a bad gateway, not a started plan.
	planner.err = errors.New("temporal is down")
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan", memberTok, `{}`); code != http.StatusBadGateway {
		t.Errorf("a planner that cannot start = %d, want 502", code)
	}
}

// D174, D178: a git host that keeps no parent or blockers cannot hold a plan,
// so nothing is planned or written for it.
func TestPlanOnAHostWithoutRelations(t *testing.T) {
	st, url, host, planner, _ := planServer(t)
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitLab", Provider: domain.GitProviderGitLab,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "glpat-...abcd"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: "acme/gadgets", BaseBranch: "main",
		ProjectKeyPrefix: "gdg"}); err != nil {
		t.Fatal(err)
	}
	projects, _ := st.ListProjects(t.Context())
	var gdg domain.Project
	for _, p := range projects {
		if p.KeyPrefix == "gdg" {
			gdg = p
		}
	}
	epic, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: gdg.ID, Type: domain.IssueEpic, Title: "Epic", CreatedBy: "x", SourceRef: "https://gitlab.com/acme/gadgets/-/issues/1"})
	if err != nil {
		t.Fatal(err)
	}
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	for name, tt := range map[string]struct{ path, body string }{
		"planning an epic": {"/api/issues/" + epic.Key + "/plan", `{}`},
		"an idea":          {"/api/projects/gdg/ideas", `{"idea":"Search"}`},
	} {
		code, raw := flagsDo(t, http.MethodPost, url+tt.path, memberTok, tt.body)
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "cannot keep a parent or blockers") {
			t.Errorf("%s on GitLab = %d %s, want 422 saying why", name, code, raw)
		}
	}
	if len(host.got) != 0 || len(planner.got) != 0 {
		t.Errorf("a refused plan reached the host (%d) or the planner (%d)", len(host.got), len(planner.got))
	}
}

// D178: the inbox lists plans waiting for a person, with the epic and the
// project's flags setting; a rejected one is not waiting.
func TestListPlans(t *testing.T) {
	st, url, _, _, p := planServer(t)
	epic, other := syncedIssue(t, st, p, 1, domain.IssueEpic), syncedIssue(t, st, p, 2, domain.IssueEpic)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	proposedPlan(t, st, epic, testBreakdown)
	proposedPlan(t, st, other, testBreakdown)
	if _, err := st.RejectPlan(t.Context(), other.ID, "again"); err != nil {
		t.Fatal(err)
	}

	code, raw := flagsDo(t, http.MethodGet, url+"/api/plans", viewerTok, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/plans = %d %s", code, raw)
	}
	plans := decode[[]planInboxJSON](t, raw)
	if len(plans) != 1 || plans[0].Key != epic.Key || plans[0].State != "proposed" || len(plans[0].Items) != 3 || plans[0].Project != p.Name ||
		plans[0].Summary != "search in two steps" || plans[0].RunID == "" || plans[0].Written == nil {
		t.Fatalf("plans = %+v", plans)
	}

	var detail issueDetailJSON
	if code := getJSON(t, url+"/api/issues/"+epic.Key, &detail); code != http.StatusOK || detail.Plan == nil || detail.Plan.State != "proposed" || detail.Planning {
		t.Errorf("issue page = %d, plan %+v, planning %v", code, detail.Plan, detail.Planning)
	}
}

// D178: a person edits titles, bodies, items and blockers before deciding.
func TestEditPlan(t *testing.T) {
	st, url, _, _, p := planServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	put := func(tok, body string) (int, []byte) {
		return flagsDo(t, http.MethodPut, url+"/api/issues/"+epic.Key+"/plan", tok, body)
	}
	edited := `{"items":[{"id":"s1","type":"story","title":"Find books","body":"Edited."},{"id":"t2","type":"task","title":"Search box","body":"The box.","parent":"s1"}]}`
	if code, _ := put(memberTok, edited); code != http.StatusConflict {
		t.Errorf("editing with no plan = %d, want 409", code)
	}
	proposedPlan(t, st, epic, testBreakdown)

	code, raw := put(memberTok, edited)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d %s", code, raw)
	}
	got := decode[planJSON](t, raw)
	if len(got.Items) != 2 || got.Items[0].Title != "Find books" || got.EditedBy != "member1" || got.Summary != "search in two steps" {
		t.Errorf("saved = %+v", got)
	}
	for name, tt := range map[string]struct {
		tok, body string
		want      int
	}{
		"a viewer":          {viewerTok, edited, http.StatusForbidden},
		"no items":          {memberTok, `{"items":[]}`, http.StatusBadRequest},
		"an unknown parent": {memberTok, `{"items":[{"id":"t2","type":"task","title":"T","body":"","parent":"zz"}]}`, http.StatusBadRequest},
		"a blocker cycle":   {memberTok, `{"items":[{"id":"a","type":"task","title":"A","body":"","blocked_by":["b"]},{"id":"b","type":"task","title":"B","body":"","blocked_by":["a"]}]}`, http.StatusBadRequest},
		"an unknown field":  {memberTok, `{"items":[],"extra":1}`, http.StatusBadRequest},
	} {
		if code, raw := put(tt.tok, tt.body); code != tt.want {
			t.Errorf("%s: PUT = %d %s, want %d", name, code, raw, tt.want)
		}
	}
}

// D178: approving writes the issues to the primary repository, parents and
// blockers first, as drafts that nothing starts (D62), and the proposal is gone.
func TestApprovePlan(t *testing.T) {
	st, url, host, _, p := planServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	decide := func(tok, body string) (int, []byte) {
		return flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan/decision", tok, body)
	}
	if code, _ := decide(memberTok, `{"decision":"approve"}`); code != http.StatusConflict {
		t.Errorf("approving with no plan = %d, want 409", code)
	}
	proposedPlan(t, st, epic, testBreakdown)
	if code, _ := decide(viewerTok, `{"decision":"approve"}`); code != http.StatusForbidden {
		t.Errorf("a viewer approving = %d, want 403", code)
	}
	if code, _ := decide(memberTok, `{"decision":"maybe"}`); code != http.StatusBadRequest {
		t.Errorf("a decision that is neither = %d, want 400", code)
	}

	code, raw := decide(memberTok, `{"decision":"approve"}`)
	if code != http.StatusOK {
		t.Fatalf("approve = %d %s", code, raw)
	}
	reply := decode[planDecisionReply](t, raw)
	if len(reply.Written) != 3 {
		t.Errorf("reply = %+v", reply)
	}
	var titles []string
	for _, in := range host.got {
		titles = append(titles, in.Title)
	}
	if want := "Search|Index titles|Search box"; strings.Join(titles, "|") != want {
		t.Fatalf("written in order %v, want %s", titles, want)
	}
	for _, repo := range host.repos {
		if repo != queueRepo {
			t.Errorf("written to %s, want the primary repository %s", repo, queueRepo)
		}
	}
	if story, t1, t2 := host.got[0], host.got[1], host.got[2]; story.ParentRef != epic.SourceRef || t1.ParentRef != "https://github.com/acme/widgets/issues/41" ||
		len(t2.BlockedBy) != 1 || t2.BlockedBy[0] != "https://github.com/acme/widgets/issues/42" {
		t.Errorf("relations: %+v %+v %+v", story, t1, t2)
	}
	children, _ := st.ListIssueChildren(t.Context(), epic.ID)
	if len(children) != 1 || children[0].Status != domain.IssueDraft || children[0].CreatedBy != "member1" || children[0].StartRequestedAt != nil {
		t.Errorf("epic children = %+v: want the story as a draft nothing started", children)
	}
	after, _ := st.GetIssue(t.Context(), epic.ID)
	if after.PlanProposal != nil {
		t.Errorf("an approved plan stays: %+v", after.PlanProposal)
	}
	if code, _ := decide(memberTok, `{"decision":"approve"}`); code != http.StatusConflict {
		t.Errorf("approving twice = %d, want 409", code)
	}
}

// D178: an approval the host stops continues on the next, writing nothing twice.
func TestApprovePlanContinuesAfterAStop(t *testing.T) {
	st, url, host, _, p := planServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	proposedPlan(t, st, epic, testBreakdown)
	decide := func() (int, []byte) {
		return flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan/decision", memberTok, `{"decision":"approve"}`)
	}

	host.mu.Lock()
	host.err = errors.New("the host is down")
	host.mu.Unlock()
	code, raw := decide()
	if code != http.StatusBadGateway || !strings.Contains(string(raw), "approve again to continue") {
		t.Fatalf("approve against a host that is down = %d %s", code, raw)
	}
	stopped, _ := st.GetIssue(t.Context(), epic.ID)
	if stopped.PlanProposal == nil || stopped.PlanProposal.State != domain.PlanProposed || !strings.Contains(stopped.PlanProposal.WriteError, "the host is down") {
		t.Fatalf("stopped plan = %+v", stopped.PlanProposal)
	}

	host.mu.Lock()
	host.err = nil
	host.mu.Unlock()
	if code, raw := decide(); code != http.StatusOK {
		t.Fatalf("approve again = %d %s", code, raw)
	}
	if len(host.got) != 3 {
		t.Errorf("the host got %d issues, want 3", len(host.got))
	}
}

// D178: sending a plan back needs feedback, keeps the items for the planner,
// and runs the planner again with both.
func TestRejectPlan(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	proposedPlan(t, st, epic, testBreakdown)
	decide := func(body string) (int, []byte) {
		return flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan/decision", memberTok, body)
	}
	if code, _ := decide(`{"decision":"reject"}`); code != http.StatusBadRequest {
		t.Errorf("rejecting without feedback = %d, want 400", code)
	}
	code, raw := decide(`{"decision":"reject","feedback":"Split the search box from the results."}`)
	if code != http.StatusOK || !decode[planDecisionReply](t, raw).Restarted {
		t.Fatalf("reject = %d %s", code, raw)
	}
	if len(planner.got) != 1 || !strings.Contains(planner.got[0].PlanFeedback, "Split the search box") || !strings.Contains(planner.got[0].PlanFeedback, "member1") ||
		!strings.Contains(planner.got[0].PlanPrevious, "Index titles") {
		t.Fatalf("planner input = %+v", planner.got)
	}
	after, _ := st.GetIssue(t.Context(), epic.ID)
	if after.PlanProposal == nil || after.PlanProposal.State != domain.PlanRejected {
		t.Errorf("plan = %+v, want rejected until the planner replaces it", after.PlanProposal)
	}
	var plans []planInboxJSON
	if getJSON(t, url+"/api/plans", &plans); len(plans) != 0 {
		t.Errorf("a rejected plan is in the inbox: %+v", plans)
	}
	if code, _ := decide(`{"decision":"reject","feedback":"again"}`); code != http.StatusConflict {
		t.Errorf("rejecting twice = %d, want 409", code)
	}

	// Planning again after a failed restart carries the same feedback.
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/issues/"+epic.Key+"/plan", memberTok, `{}`); code != http.StatusAccepted {
		t.Fatalf("plan again = %d", code)
	}
	if len(planner.got) != 2 || planner.got[1].PlanFeedback != planner.got[0].PlanFeedback {
		t.Errorf("second planner input = %+v", planner.got)
	}
}

// D178: a rough idea becomes an epic on the git host, then planned.
func TestPlanIdea(t *testing.T) {
	st, url, host, planner, _ := planServer(t)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	post := func(tok, body string) (int, []byte) {
		return flagsDo(t, http.MethodPost, url+"/api/projects/wdg/ideas", tok, body)
	}
	for name, tt := range map[string]struct {
		tok, body string
		want      int
	}{
		"a viewer":   {viewerTok, `{"idea":"x"}`, http.StatusForbidden},
		"no idea":    {memberTok, `{"idea":"  "}`, http.StatusBadRequest},
		"too long":   {memberTok, `{"idea":"` + strings.Repeat("x", maxIdea+1) + `"}`, http.StatusBadRequest},
		"no project": {memberTok, ``, http.StatusBadRequest},
	} {
		if code, _ := post(tt.tok, tt.body); code != tt.want {
			t.Errorf("%s: POST = %d, want %d", name, code, tt.want)
		}
	}
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/nope/ideas", memberTok, `{"idea":"x"}`); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}
	if len(host.got) != 0 || len(planner.got) != 0 {
		t.Fatalf("a refused idea reached the host (%d) or the planner (%d)", len(host.got), len(planner.got))
	}

	idea := "# Readers can search their shelves\n\nA search box on the shelf page, by title and author, with filters."
	quoted, _ := json.Marshal(idea)
	code, raw := post(memberTok, `{"idea":`+string(quoted)+`}`)
	if code != http.StatusCreated {
		t.Fatalf("POST = %d %s", code, raw)
	}
	got := decode[issueDetailJSON](t, raw)
	if got.Type != "epic" || got.Title != "Readers can search their shelves" || got.Status != "draft" || got.CreatedBy != "member1" || got.Spec != idea {
		t.Errorf("epic = %+v", got)
	}
	if len(host.got) != 1 || host.got[0].Type != domain.IssueEpic || host.got[0].Body != idea || host.got[0].ParentRef != "" {
		t.Errorf("host got %+v", host.got)
	}
	if len(planner.got) != 1 || planner.got[0].IssueKey != got.Key || planner.got[0].Spec != idea {
		t.Errorf("planner input = %+v", planner.got)
	}

	// A planner that cannot start leaves the epic written and says so.
	planner.err = errors.New("temporal is down")
	code, raw = post(memberTok, `{"idea":"Another idea"}`)
	if reply := decode[newIssueReply](t, raw); code != http.StatusCreated || !strings.Contains(reply.Warning, "press Plan") {
		t.Errorf("planner down: %d %s", code, raw)
	}
}

func TestIdeaTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Add search":                         "Add search",
		"## A heading\nthen text":            "A heading",
		"  spaced  ":                         "spaced",
		strings.Repeat("word ", 40):          strings.Repeat("word ", 19) + "word…",
		strings.Repeat("x", maxIdeaTitle+10): strings.Repeat("x", maxIdeaTitle) + "…",
	} {
		if got := ideaTitle(in); got != want {
			t.Errorf("ideaTitle(%.30q) = %q, want %q", in, got, want)
		}
	}
}

// D214: planning does not depend on the type label: a task, a story and a
// generic issue are planned like an epic, with the breakdown planner.
func TestStartPlanOfAnyType(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	for i, typ := range []domain.IssueType{domain.IssueTask, domain.IssueStory, domain.IssueGeneric} {
		is := syncedIssue(t, st, p, i+1, typ)
		if code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+is.Key+"/plan", memberTok, `{}`); code != http.StatusAccepted {
			t.Fatalf("planning a %s = %d %s, want 202", typ, code, raw)
		}
		if in := planner.got[i]; in.IssueKey != is.Key || len(in.SplitRepos) != 0 || in.Type != string(typ) {
			t.Errorf("planner input for a %s = %+v", typ, in)
		}
	}
}
