package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const editorBaseSHA = "1111111111111111111111111111111111111111"

// editorRepo is the git host of the editor's tests: acme/widgets with a few
// `.factory/` files; commits and change requests are recorded.
type editorRepo struct {
	mu      sync.Mutex
	files   map[string]string
	earlier map[string]string
	commits []domain.FileChange
	branch  string
	prs     []string
	// repos are the repositories the editor read from or wrote to.
	read, wrote []string
}

func (r *editorRepo) ResolveRef(_ context.Context, repo, _ string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.read = append(r.read, repo)
	return editorBaseSHA, nil
}

func (r *editorRepo) FileAt(_ context.Context, _, path, ref string) ([]byte, bool, error) {
	files := r.files
	if ref != editorBaseSHA {
		files = r.earlier // the commit the editor read
	}
	s, ok := files[path]
	return []byte(s), ok, nil
}

func (r *editorRepo) ListFiles(context.Context, string, string) ([]string, bool, error) {
	var paths []string
	for p := range r.files {
		paths = append(paths, p)
	}
	return paths, true, nil
}

func (r *editorRepo) CommitFiles(_ context.Context, repo, branch, _ string, files []domain.FileChange, _ string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wrote = append(r.wrote, "commit "+repo)
	r.branch, r.commits = branch, files
	return "2222222222222222222222222222222222222222", nil
}

func (r *editorRepo) OpenPullRequest(_ context.Context, repo, head, _, title, _ string) (domain.OpenedChangeRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wrote = append(r.wrote, "pr "+repo)
	r.prs = append(r.prs, head+" "+title)
	return domain.OpenedChangeRequest{Number: 12, URL: "https://github.com/acme/widgets/pull/12"}, nil
}

const editorRole = "name: coder\nversion: 7\nsystem_prompt_file: prompts/coder.md\ndefault_model: anthropic/claude-opus-5-5\n"

// editorServer serves the API with the editor over a fake git host and a
// project wdg whose repository is acme/widgets.
func editorServer(t *testing.T) (*store.Store, string, *editorRepo, domain.Project) {
	t.Helper()
	repo := &editorRepo{files: map[string]string{
		".factory/roles/coder.yaml":       editorRole,
		".factory/roles/prompts/coder.md": "Write Go.\n",
	}}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		s.Editor = &configedit.Editor{Repo: repo, Issues: s.Store, Models: func(context.Context) (configedit.Models, error) {
			return configedit.Models{Default: "anthropic/claude-sonnet-5-5",
				Providers: config.Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-opus-5-5"}}}}, nil
		}}
	})
	return st, srv.URL, repo, queueProject(t, st)
}

// D169: a viewer reads what runs resolve; the page offers the platform's
// harnesses, not a list of its own.
func TestGetWorkflows(t *testing.T) {
	st, url, _, _ := editorServer(t)
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)

	code, body := flagsDo(t, http.MethodGet, url+"/api/projects/wdg/workflows", viewer, "")
	if code != http.StatusOK {
		t.Fatalf("GET workflows = %d %s", code, body)
	}
	var got workflowsJSON
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Repository != "acme/widgets" || got.BaseBranch != "main" || got.BaseSHA != editorBaseSHA {
		t.Errorf("view = %s %s %s", got.Repository, got.BaseBranch, got.BaseSHA)
	}
	var names []string
	for _, w := range got.Workflows {
		names = append(names, w.Name)
	}
	if !slices.Contains(names, "default-build") || !slices.Contains(names, "bug-fix") {
		t.Errorf("workflows = %v", names)
	}
	var coder *configedit.Role
	for i := range got.Roles {
		if got.Roles[i].Name == "coder" {
			coder = &got.Roles[i]
		}
	}
	if coder == nil || coder.Source != "repo" || coder.Parsed == nil || coder.Parsed.DefaultModel != "anthropic/claude-opus-5-5" || coder.Prompt != "Write Go.\n" {
		t.Errorf("coder = %+v", coder)
	}
	var harnesses []string
	for _, h := range got.Harnesses {
		harnesses = append(harnesses, h.Name)
	}
	if want := config.HarnessNames(); !slices.Equal(harnesses, want) || got.DefaultHarness != config.DefaultHarness {
		t.Errorf("harnesses = %v (default %q), want the config table's %v", harnesses, got.DefaultHarness, want)
	}
	if !slices.Contains(got.RoleTools, "bash:readonly") || !slices.Contains(got.OutputContracts, "review-verdict") {
		t.Errorf("tools %v, contracts %v", got.RoleTools, got.OutputContracts)
	}

	if code, _ := flagsDo(t, http.MethodGet, url+"/api/projects/wdg/workflows", "", ""); code != http.StatusUnauthorized {
		t.Errorf("without a token = %d, want 401", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, url+"/api/projects/nope/workflows", viewer, ""); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}
}

func TestWorkflowsNeedARepository(t *testing.T) {
	st, url, _, _ := editorServer(t)
	if code, _ := flagsDo(t, http.MethodGet, url+"/api/projects/gc/workflows", testToken, ""); code != http.StatusConflict {
		t.Errorf("a project without a repository = %d, want 409", code)
	}
	_ = st
	st2, srv, _, _ := testServer(t) // no editor configured
	queueProject(t, st2)
	if code, _ := flagsDo(t, http.MethodGet, srv.URL+"/api/projects/wdg/workflows", testToken, ""); code != http.StatusServiceUnavailable {
		t.Errorf("without an editor = %d, want 503", code)
	}
}

func changeBody(t *testing.T, files ...configedit.File) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"files": files, "base_sha": editorBaseSHA, "message": "faster, cheaper"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func roleFile(model string) configedit.File {
	return configedit.File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(editorRole, "anthropic/claude-opus-5-5", model, 1)}
}

// D169: validation answers 200 either way; only a member may ask, since it is
// the editor's own call.
func TestValidateWorkflows(t *testing.T) {
	st, url, _, _ := editorServer(t)
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	endpoint := url + "/api/projects/wdg/workflows/validate"

	var ok configedit.Result
	code, body := flagsDo(t, http.MethodPost, endpoint, member, changeBody(t, roleFile("anthropic/claude-sonnet-5-5")))
	if err := json.Unmarshal(body, &ok); err != nil || code != http.StatusOK || !ok.OK || len(ok.Changes) != 1 || ok.Changes[0].Action != "modify" {
		t.Fatalf("a good change = %d %s", code, body)
	}
	var bad configedit.Result
	code, body = flagsDo(t, http.MethodPost, endpoint, member, changeBody(t, roleFile("anthropic/claude-haiku-5-5")))
	if err := json.Unmarshal(body, &bad); err != nil || code != http.StatusOK || bad.OK || len(bad.Problems) == 0 ||
		!strings.Contains(bad.Problems[0].Message, "claude-haiku-5-5") || bad.Problems[0].Path != ".factory/roles/coder.yaml" {
		t.Fatalf("a bad change = %d %s", code, body)
	}
	if code, _ := flagsDo(t, http.MethodPost, endpoint, viewer, changeBody(t, roleFile("anthropic/claude-sonnet-5-5"))); code != http.StatusForbidden {
		t.Errorf("viewer validate = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, endpoint, member, `{"files": [], "surprise": 1}`); code != http.StatusBadRequest {
		t.Errorf("unknown field = %d, want 400", code)
	}
}

// D169, D146: a member's save writes the branch, opens the change request and
// starts the issue that carries it; the person is in its Activity.
func TestSaveWorkflows(t *testing.T) {
	st, url, repo, project := editorServer(t)
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	endpoint := url + "/api/projects/wdg/workflows/save"

	if code, _ := flagsDo(t, http.MethodPost, endpoint, viewer, changeBody(t, roleFile("anthropic/claude-sonnet-5-5"))); code != http.StatusForbidden {
		t.Fatalf("viewer save = %d, want 403", code)
	}
	if len(repo.commits) != 0 || len(repo.prs) != 0 {
		t.Fatal("a viewer's save wrote to the repository")
	}

	code, body := flagsDo(t, http.MethodPost, endpoint, member, changeBody(t, roleFile("anthropic/claude-sonnet-5-5")))
	if code != http.StatusCreated {
		t.Fatalf("member save = %d %s", code, body)
	}
	var saved configedit.Saved
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ChangeRequestURL != "https://github.com/acme/widgets/pull/12" || saved.ChangeRequest != 12 || !strings.HasPrefix(saved.IssueKey, "wdg-") ||
		saved.Branch != "agent/"+saved.IssueKey+"/change-role-coder" {
		t.Errorf("saved = %+v", saved)
	}
	if len(repo.commits) != 1 || repo.commits[0].Path != ".factory/roles/coder.yaml" || repo.branch != saved.Branch ||
		len(repo.prs) != 1 || !strings.HasPrefix(repo.prs[0], saved.Branch+" "+saved.IssueKey+": Change role coder") {
		t.Errorf("commits %+v on %s, change requests %v", repo.commits, repo.branch, repo.prs)
	}

	is, err := st.GetIssueByKey(t.Context(), saved.IssueKey)
	if err != nil {
		t.Fatal(err)
	}
	if is.ProjectID != project.ID || is.Status != domain.IssueReady || is.CreatedBy != "member1" || is.StartRequestedBy != "member1" || is.StartRequestedAt == nil ||
		!slices.Equal(is.Labels, []string{domain.LabelConfigChange, domain.LabelNoFlag}) || is.SourceRef != "" {
		t.Errorf("issue = %+v", is)
	}
	// The scheduler starts it on its next pass, with no spec approval or
	// refinement in between, however the project is set up.
	issues, deps, err := st.SchedulingState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan := domain.PlanSchedule(issues, deps, 2)
	if !slices.ContainsFunc(plan.Start, func(s domain.SchedIssue) bool { return s.ID == is.ID }) || len(plan.Refine) != 0 {
		t.Errorf("plan = start %+v, refine %+v; want the config change started", plan.Start, plan.Refine)
	}
}

func TestSaveWorkflowsRefusals(t *testing.T) {
	st, url, repo, _ := editorServer(t)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	endpoint := url + "/api/projects/wdg/workflows/save"

	t.Run("an invalid change is 422 with its problems and writes nothing", func(t *testing.T) {
		code, body := flagsDo(t, http.MethodPost, endpoint, member, changeBody(t, roleFile("anthropic/claude-haiku-5-5")))
		var reply struct {
			Error    string               `json:"error"`
			Problems []configedit.Problem `json:"problems"`
		}
		if err := json.Unmarshal(body, &reply); err != nil || code != http.StatusUnprocessableEntity || len(reply.Problems) == 0 || reply.Problems[0].Path != ".factory/roles/coder.yaml" {
			t.Fatalf("save = %d %s", code, body)
		}
		if len(repo.commits) != 0 || len(repo.prs) != 0 {
			t.Error("an invalid change was written")
		}
		issues, err := st.ListIssuesByStatus(t.Context(), mustProject(t, st, "wdg").ID, domain.IssueReady)
		if err != nil || len(issues) != 0 {
			t.Errorf("issues = %+v, %v", issues, err)
		}
	})
	t.Run("a change that changes nothing is 422", func(t *testing.T) {
		if code, _ := flagsDo(t, http.MethodPost, endpoint, member, changeBody(t, configedit.File{Path: ".factory/roles/coder.yaml", Content: editorRole})); code != http.StatusUnprocessableEntity {
			t.Errorf("save = %d, want 422", code)
		}
	})
	t.Run("a file changed since the editor read it is 409", func(t *testing.T) {
		repo.earlier = map[string]string{".factory/roles/coder.yaml": strings.Replace(editorRole, "version: 7", "version: 6", 1)}
		b, _ := json.Marshal(map[string]any{"files": []configedit.File{roleFile("anthropic/claude-sonnet-5-5")}, "base_sha": "0000000000000000000000000000000000000000"})
		if code, body := flagsDo(t, http.MethodPost, endpoint, member, string(b)); code != http.StatusConflict || !strings.Contains(string(body), "reload") {
			t.Errorf("save = %d %s, want 409", code, body)
		}
		if len(repo.commits) != 0 {
			t.Error("a stale change was written")
		}
	})
	t.Run("content type", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader("x"))
		req.Header.Set("Authorization", "Bearer "+member)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Errorf("save without JSON = %d", resp.StatusCode)
		}
	})
}

func mustProject(t *testing.T, st *store.Store, prefix string) domain.Project {
	t.Helper()
	ps, err := st.ListProjects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.KeyPrefix == prefix {
			return p
		}
	}
	t.Fatalf("no project %s", prefix)
	return domain.Project{}
}

// M15.1, D189: the editor reads and changes the repository named by
// `?repository=`, which must be linked to the project; with none it is the
// primary. A change to a member opens its change request in the member, and
// its issue names the member (`Repo:`) and starts, so its run gates there.
func TestWorkflowsRepositoryParameter(t *testing.T) {
	st, url, repo, project := editorServer(t)
	_, member := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	repos, err := st.ListProjectRepos(t.Context(), project.ID)
	if err != nil || len(repos) != 1 {
		t.Fatalf("repos = %+v, %v", repos, err)
	}
	mobile := freeRepo(t, st, repos[0].ConnectionID, "acme/widgets-mobile", "wdm")
	if _, err := st.LinkRepositoryToProject(t.Context(), project.ID, mobile, "setup"); err != nil {
		t.Fatal(err)
	}
	registerRepo(t, st, repos[0].ConnectionID, "acme/stranger", "str")

	get := func(query string) (int, workflowsJSON) {
		code, body := flagsDo(t, http.MethodGet, url+"/api/projects/wdg/workflows"+query, member, "")
		var got workflowsJSON
		if code == http.StatusOK {
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
		}
		return code, got
	}
	if code, got := get(""); code != http.StatusOK || got.Repository != "acme/widgets" || !got.Primary {
		t.Errorf("default = %d %q primary %v, want the primary", code, got.Repository, got.Primary)
	}
	if code, got := get("?repository=acme/widgets-mobile"); code != http.StatusOK || got.Repository != "acme/widgets-mobile" || got.Primary {
		t.Errorf("member = %d %q primary %v", code, got.Repository, got.Primary)
	}
	if !slices.Contains(repo.read, "acme/widgets-mobile") {
		t.Errorf("read %v, want the member's repository read", repo.read)
	}
	for _, q := range []string{"?repository=acme/stranger", "?repository=acme/nope"} {
		if code, _ := get(q); code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", q, code)
		}
	}
	endpoint := url + "/api/projects/wdg/workflows/save"
	if code, _ := flagsDo(t, http.MethodPost, endpoint+"?repository=acme/stranger", member, changeBody(t, roleFile("anthropic/claude-sonnet-5-5"))); code != http.StatusBadRequest {
		t.Errorf("save to an unlinked repository = %d, want 400", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/workflows/validate?repository=acme/stranger", member, changeBody(t, roleFile("anthropic/claude-sonnet-5-5"))); code != http.StatusBadRequest {
		t.Errorf("validate against an unlinked repository = %d, want 400", code)
	}
	if len(repo.wrote) != 0 {
		t.Fatalf("a refused save wrote %v", repo.wrote)
	}

	code, body := flagsDo(t, http.MethodPost, endpoint+"?repository=acme/widgets-mobile", member, changeBody(t, roleFile("anthropic/claude-sonnet-5-5")))
	if code != http.StatusCreated {
		t.Fatalf("member save = %d %s", code, body)
	}
	var saved configedit.Saved
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Repository != "acme/widgets-mobile" || !slices.Equal(repo.wrote, []string{"commit acme/widgets-mobile", "pr acme/widgets-mobile"}) {
		t.Errorf("saved %+v, wrote %v; want the change request in acme/widgets-mobile", saved, repo.wrote)
	}
	is, err := st.GetIssueByKey(t.Context(), saved.IssueKey)
	if err != nil {
		t.Fatal(err)
	}
	if is.Status != domain.IssueReady || is.StartRequestedAt == nil || domain.ExtractRepo(is.Spec) != "acme/widgets-mobile" ||
		is.RepositoryID == nil || *is.RepositoryID != mobile {
		t.Errorf("issue = %s start %v repository %v spec %q; want a started issue that names the member", is.Status, is.StartRequestedAt, is.RepositoryID, is.Spec)
	}
}
