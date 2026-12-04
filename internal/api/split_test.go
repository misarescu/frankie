package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// splitProject is the project wdg with a second linked repository, acme/gadgets.
func splitProject(t *testing.T, st *store.Store, p domain.Project) {
	t.Helper()
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) == 0 {
		t.Fatalf("connections = %v, %v", conns, err)
	}
	r, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conns[0].ID, FullName: "acme/gadgets", BaseBranch: "main",
		ProjectName: "scratch-gdg", ProjectKeyPrefix: "gdg"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), `DELETE FROM project_repositories WHERE repository_id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkRepositoryToProject(t.Context(), p.ID, r.ID, "root"); err != nil {
		t.Fatal(err)
	}
}

var testSplit = domain.IssueBreakdown{Summary: "widgets then gadgets", Items: []domain.PlanItem{
	{ID: "g", Type: domain.IssueTask, Title: "Gadgets use it", Body: "Use it.", Repository: "acme/gadgets", Contract: "uses v2"},
	{ID: "w", Type: domain.IssueTask, Title: "Widgets add it", Body: "Add it.", Repository: "acme/widgets", Contract: "adds v2"},
}, Edges: []domain.PlanEdge{{From: "w", To: "g", Mode: domain.DependencyReleased}}}

// proposedSplit stands in for the planner on a story: a planning run that returned the split.
func proposedSplit(t *testing.T, st *store.Store, story domain.Issue, b domain.IssueBreakdown) {
	t.Helper()
	r, err := st.CreateRun(t.Context(), store.NewRun{IssueID: story.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "plan@1", TemporalWorkflowID: "plan-" + story.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPlan(t.Context(), story.ID, r.ID, domain.PlanSplit, b); err != nil {
		t.Fatal(err)
	}
}

// D198: a member asks for the split of a story; the planner starts with the
// project's repositories, the primary first, and nothing is written.
func TestStartSplit(t *testing.T) {
	st, url, host, planner, p := planServer(t)
	splitProject(t, st, p)
	story := syncedIssue(t, st, p, 1, domain.IssueStory)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+story.Key+"/split", memberTok, `{}`)
	if code != http.StatusAccepted {
		t.Fatalf("POST = %d %s", code, raw)
	}
	if len(planner.got) != 1 {
		t.Fatalf("planner started %d times", len(planner.got))
	}
	in := planner.got[0]
	if in.IssueKey != story.Key || in.Type != "story" || in.Repo != queueRepo || strings.Join(in.SplitRepos, ",") != "acme/widgets,acme/gadgets" || len(in.Children) != 0 {
		t.Errorf("planner input = %+v", in)
	}
	if len(host.got) != 0 {
		t.Errorf("splitting wrote to the host: %+v", host.got)
	}
}

// D198, D214: only an issue with no sub-issues that is not a bug, in a project
// of several repositories, is split, by a member, once at a time.
func TestStartSplitRefusals(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	story, bug := syncedIssue(t, st, p, 1, domain.IssueStory), syncedIssue(t, st, p, 2, domain.IssueBug)
	withChild := syncedIssue(t, st, p, 3, domain.IssueStory)
	child := syncedIssue(t, st, p, 4, domain.IssueTask)
	if _, err := st.SetIssueParent(t.Context(), child.ID, &withChild.ID); err != nil {
		t.Fatal(err)
	}
	local, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueStory, Title: "local", CreatedBy: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	post := func(tok, key string) (int, string) {
		code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+key+"/split", tok, `{}`)
		return code, string(raw)
	}

	// The project links one repository so far.
	if code, raw := post(memberTok, story.Key); code != http.StatusUnprocessableEntity || !strings.Contains(raw, "one repository") {
		t.Errorf("a project of one repository = %d %s, want 422", code, raw)
	}
	splitProject(t, st, p)
	for name, tt := range map[string]struct {
		tok, key, text string
		want           int
	}{
		"a viewer":                   {viewerTok, story.Key, "", http.StatusForbidden},
		"no token":                   {"", story.Key, "", http.StatusUnauthorized},
		"an unknown issue":           {memberTok, "wdg-999", "", http.StatusNotFound},
		"a bug":                      {memberTok, bug.Key, "a bug is not split", http.StatusUnprocessableEntity},
		"a story with an issue":      {memberTok, withChild.Key, "already has issues", http.StatusConflict},
		"a story with no host issue": {memberTok, local.Key, "not on its tracker", http.StatusConflict},
	} {
		if code, raw := post(tt.tok, tt.key); code != tt.want || !strings.Contains(raw, tt.text) {
			t.Errorf("%s: POST = %d %s, want %d with %q", name, code, raw, tt.want, tt.text)
		}
	}
	if len(planner.got) != 0 {
		t.Fatalf("a refused split started the planner %d times", len(planner.got))
	}

	// A proposal that waits blocks another; one that was sent back is split again with its feedback.
	proposedSplit(t, st, story, testSplit)
	if code, raw := post(memberTok, story.Key); code != http.StatusConflict || !strings.Contains(raw, "already waits") {
		t.Errorf("a split with a proposal waiting = %d %s, want 409", code, raw)
	}
	if _, err := st.RejectPlan(t.Context(), story.ID, "put gadgets first"); err != nil {
		t.Fatal(err)
	}
	if code, raw := post(memberTok, story.Key); code != http.StatusAccepted {
		t.Fatalf("a split sent back = %d %s, want 202", code, raw)
	}
	if in := planner.got[0]; in.PlanFeedback != "put gadgets first" || !strings.Contains(in.PlanPrevious, `"edges"`) || !strings.Contains(in.PlanPrevious, "acme/gadgets") {
		t.Errorf("planner input after a rejection = %+v", in)
	}
}

// D198: asking to start a story that names several of the project's
// repositories starts nothing; the planner is asked for its split instead.
func TestStartRequestSplitsAStoryAcrossRepositories(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	splitProject(t, st, p)
	across, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueStory, Title: "Across", CreatedBy: "x",
		Spec: "Add it in acme/widgets and use it in acme/gadgets.", SourceRef: "https://github.com/acme/widgets/issues/7", Status: domain.IssueReady})
	if err != nil {
		t.Fatal(err)
	}
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	start := func() (int, string) {
		code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/start", memberTok, `{"keys":["`+across.Key+`"]}`)
		return code, string(raw)
	}

	code, raw := start()
	if code != http.StatusConflict || !strings.Contains(raw, across.Key+" names acme/widgets and acme/gadgets") || !strings.Contains(raw, "The planner is proposing the split of "+across.Key) {
		t.Fatalf("start = %d %s, want 409 saying the split is proposed", code, raw)
	}
	if got, _ := st.GetIssue(t.Context(), across.ID); got.StartRequestedAt != nil {
		t.Error("the refused start was recorded")
	}
	if len(planner.got) != 1 || planner.got[0].IssueKey != across.Key || len(planner.got[0].SplitRepos) != 2 {
		t.Fatalf("planner started with %+v", planner.got)
	}

	// With its split waiting in the inbox, asking again says so and starts nothing more.
	proposedSplit(t, st, across, testSplit)
	if code, raw := start(); code != http.StatusConflict || !strings.Contains(raw, "waits in the approvals inbox") {
		t.Errorf("start with a split waiting = %d %s", code, raw)
	}
	if len(planner.got) != 1 {
		t.Errorf("the planner started %d times", len(planner.got))
	}
}

// D198: a person edits the split's sub-issues and edges, and approving writes
// them to the primary repository with their `Repo:` lines and contracts, and
// each edge with its mode.
func TestEditAndApproveASplit(t *testing.T) {
	st, url, host, _, p := planServer(t)
	splitProject(t, st, p)
	story := syncedIssue(t, st, p, 1, domain.IssueStory)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	proposedSplit(t, st, story, testSplit)

	code, raw := flagsDo(t, http.MethodGet, url+"/api/plans", memberTok, "")
	plans := decode[[]planInboxJSON](t, raw)
	if code != http.StatusOK || len(plans) != 1 || plans[0].Kind != "split" || len(plans[0].Edges) != 1 || plans[0].Edges[0].Mode != "released" ||
		strings.Join(plans[0].Repositories, ",") != "acme/widgets,acme/gadgets" || plans[0].Items[0].Repository != "acme/gadgets" {
		t.Fatalf("GET /api/plans = %d %+v", code, plans)
	}

	put := func(body string) (int, string) {
		code, raw := flagsDo(t, http.MethodPut, url+"/api/issues/"+story.Key+"/plan", memberTok, body)
		return code, string(raw)
	}
	for name, body := range map[string]string{
		"a repository not linked": `{"items":[{"id":"g","type":"task","title":"G","body":"","repository":"acme/other"},{"id":"w","type":"task","title":"W","body":"","repository":"acme/widgets"}],"edges":[]}`,
		"a mode that is neither":  `{"items":[{"id":"g","type":"task","title":"G","body":"","repository":"acme/gadgets"},{"id":"w","type":"task","title":"W","body":"","repository":"acme/widgets"}],"edges":[{"from":"w","to":"g","mode":"blocks"}]}`,
		"an edge to nothing":      `{"items":[{"id":"g","type":"task","title":"G","body":"","repository":"acme/gadgets"},{"id":"w","type":"task","title":"W","body":"","repository":"acme/widgets"}],"edges":[{"from":"w","to":"zz","mode":"together"}]}`,
		"a cycle":                 `{"items":[{"id":"g","type":"task","title":"G","body":"","repository":"acme/gadgets"},{"id":"w","type":"task","title":"W","body":"","repository":"acme/widgets"}],"edges":[{"from":"w","to":"g","mode":"together"},{"from":"g","to":"w","mode":"together"}]}`,
		"one sub-issue":           `{"items":[{"id":"g","type":"task","title":"G","body":"","repository":"acme/gadgets"}],"edges":[]}`,
	} {
		if code, raw := put(body); code != http.StatusBadRequest {
			t.Errorf("%s: PUT = %d %s, want 400", name, code, raw)
		}
	}
	edited := `{"items":[{"id":"g","type":"task","title":"Gadgets use it","body":"Use it well.","repository":"acme/gadgets","contract":"uses v2"},` +
		`{"id":"w","type":"task","title":"Widgets add it","body":"Add it.","repository":"acme/widgets","contract":"adds v2"}],"edges":[{"from":"w","to":"g","mode":"together"}]}`
	if code, raw := put(edited); code != http.StatusOK {
		t.Fatalf("PUT = %d %s", code, raw)
	} else if got := decode[planJSON](t, []byte(raw)); got.Kind != "split" || got.Edges[0].Mode != "together" || got.EditedBy != "member1" {
		t.Errorf("saved = %+v", got)
	}

	code, raw = flagsDo(t, http.MethodPost, url+"/api/issues/"+story.Key+"/plan/decision", memberTok, `{"decision":"approve"}`)
	if code != http.StatusOK {
		t.Fatalf("approve = %d %s", code, raw)
	}
	if len(host.got) != 2 || host.got[0].Title != "Widgets add it" || host.got[1].Title != "Gadgets use it" {
		t.Fatalf("written %+v, want widgets first, then gadgets", host.got)
	}
	for _, repo := range host.repos {
		if repo != queueRepo {
			t.Errorf("written to %s, want the primary repository's tracker %s", repo, queueRepo)
		}
	}
	if w, g := host.got[0], host.got[1]; w.ParentRef != story.SourceRef || g.ParentRef != story.SourceRef ||
		!strings.Contains(w.Body, "Repo: acme/widgets") || !strings.Contains(g.Body, "Repo: acme/gadgets") ||
		!strings.Contains(g.Body, "## Contract with the other parts\n\nuses v2") || len(g.BlockedBy) != 1 || len(w.BlockedBy) != 0 {
		t.Errorf("widgets %+v, gadgets %+v", w, g)
	}
	kids, _ := st.ListIssueChildren(t.Context(), story.ID)
	if len(kids) != 2 {
		t.Fatalf("story has %d sub-issues", len(kids))
	}
	for _, k := range kids {
		repo := map[string]string{"Widgets add it": "acme/widgets", "Gadgets use it": "acme/gadgets"}[k.Title]
		if k.Status != domain.IssueDraft || k.RepositoryID == nil || domain.ExtractRepo(k.Spec) != repo {
			t.Errorf("%s = %s, repository %v, text names %q", k.Key, k.Status, k.RepositoryID, domain.ExtractRepo(k.Spec))
		}
		if k.Title == "Gadgets use it" {
			deps, _ := st.ListIssueDependencyModes(t.Context(), k.ID)
			if len(deps) != 1 {
				t.Errorf("gadgets depends on %v", deps)
			}
			for _, m := range deps {
				if m != domain.DependencyTogether {
					t.Errorf("gadgets waits as %s, want together", m)
				}
			}
			// The issue page says how it waits.
			var detail issueDetailJSON
			if code := getJSON(t, url+"/api/issues/"+k.Key, &detail); code != http.StatusOK || len(detail.DependsOn) != 1 || detail.DependsOn[0].Mode != "together" {
				t.Errorf("issue page = %d, depends on %+v", code, detail.DependsOn)
			}
		}
	}
	if done, _ := st.GetIssue(t.Context(), story.ID); done.PlanProposal != nil {
		t.Errorf("an approved split left %+v", done.PlanProposal)
	}
}

// D198: a repository unlinked after the split was saved is not written to.
func TestApproveASplitWithAnUnlinkedRepository(t *testing.T) {
	st, url, host, _, p := planServer(t)
	splitProject(t, st, p)
	story := syncedIssue(t, st, p, 1, domain.IssueStory)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	proposedSplit(t, st, story, testSplit)
	repos, err := st.ListProjectRepos(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		if r.FullName == "acme/gadgets" {
			if _, err := st.UnlinkRepositoryFromProject(t.Context(), p.ID, r.RepositoryID, "root"); err != nil {
				t.Fatal(err)
			}
		}
	}
	code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+story.Key+"/plan/decision", memberTok, `{"decision":"approve"}`)
	if code != http.StatusConflict || !strings.Contains(string(raw), "no longer holds") || len(host.got) != 0 {
		t.Errorf("approve = %d %s, host got %d; want 409 and nothing written", code, raw, len(host.got))
	}
}

// D214: the split starts for a leaf of any type label, with the split input.
func TestStartSplitOfAnyType(t *testing.T) {
	st, url, _, planner, p := planServer(t)
	splitProject(t, st, p)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	for i, typ := range []domain.IssueType{domain.IssueTask, domain.IssueEpic, domain.IssueGeneric} {
		is := syncedIssue(t, st, p, i+1, typ)
		if code, raw := flagsDo(t, http.MethodPost, url+"/api/issues/"+is.Key+"/split", memberTok, `{}`); code != http.StatusAccepted {
			t.Fatalf("splitting a %s = %d %s, want 202", typ, code, raw)
		}
		if in := planner.got[i]; in.IssueKey != is.Key || len(in.SplitRepos) != 2 {
			t.Errorf("planner input for a %s = %+v", typ, in)
		}
	}
}
