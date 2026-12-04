package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeHost is the git host of the project's primary repository.
type fakeHost struct {
	trackertest.Base
	mu    sync.Mutex
	repos []string
	got   []domain.NewExternalIssue
	next  int
	err   error
}

// Get reads an issue of the host, which is in its scope.
func (f *fakeHost) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{Ref: ref, Scope: f.ScopeName, Open: true}, nil
}

func (f *fakeHost) CreateIssue(_ context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	repo := f.ScopeName
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return domain.ExternalIssue{}, f.err
	}
	f.repos, f.got = append(f.repos, repo), append(f.got, in)
	f.next++
	return domain.ExternalIssue{Ref: fmt.Sprintf("https://github.com/%s/issues/%d", repo, 40+f.next), Scope: repo, Number: 40 + f.next,
		Title: in.Title, Body: in.Body, Labels: in.WithTypeLabel(), Open: true}, nil
}

// writeServer serves the API with a fake host behind the issue writer, and a
// project (wdg) whose primary repository is acme/widgets.
func writeServer(t *testing.T) (st *store.Store, url string, host *fakeHost, p domain.Project) {
	t.Helper()
	host = &fakeHost{Base: trackertest.Base{ScopeName: queueRepo}}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		s.IssueWriter = &issuewrite.Writer{Trackers: trackertest.Resolver{Tracker: host}, Store: s.Store, Label: "factory"}
	})
	return st, srv.URL, host, queueProject(t, st)
}

func syncedIssue(t *testing.T, st *store.Store, p domain.Project, n int, typ domain.IssueType) domain.Issue {
	t.Helper()
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: typ, Title: "existing", CreatedBy: "github:mi",
		SourceRef: fmt.Sprintf("https://github.com/%s/issues/%d", queueRepo, n)})
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// D174: a member writes an issue with a parent and blockers; it goes to the
// primary repository with the intake label and is in the store at once.
func TestCreateIssue(t *testing.T) {
	st, url, host, p := writeServer(t)
	epic, blocker := syncedIssue(t, st, p, 1, domain.IssueEpic), syncedIssue(t, st, p, 2, domain.IssueTask)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	body := fmt.Sprintf(`{"type":"story","title":" Search ","body":"Find books.","parent_key":%q,"blocked_by_keys":[%q],"labels":["frontend"," "]}`, epic.Key, blocker.Key)
	code, raw := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", memberTok, body)
	if code != http.StatusCreated {
		t.Fatalf("POST = %d %s", code, raw)
	}
	var got issueDetailJSON
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Key == "" || got.Type != "story" || got.Title != "Search" || got.Status != "draft" || got.CreatedBy != "member1" || got.Spec != "Find books." ||
		got.SourceRef != "https://github.com/acme/widgets/issues/41" {
		t.Errorf("reply = %+v", got)
	}
	if len(host.repos) != 1 || host.repos[0] != queueRepo {
		t.Errorf("written to %v, want the primary repository %s", host.repos, queueRepo)
	}
	in := host.got[0]
	if in.ParentRef != epic.SourceRef || len(in.BlockedBy) != 1 || in.BlockedBy[0] != blocker.SourceRef || in.Type != domain.IssueStory ||
		len(in.Labels) != 2 || in.Labels[0] != "frontend" || in.Labels[1] != "factory" {
		t.Errorf("host got %+v", in)
	}
	stored, err := st.GetIssueByKey(t.Context(), got.Key)
	if err != nil || stored.ParentID == nil || *stored.ParentID != epic.ID || stored.Status != domain.IssueDraft {
		t.Errorf("stored = %+v, %v", stored, err)
	}
	if deps, err := st.ListIssueDependencies(t.Context(), stored.ID); err != nil || len(deps) != 1 || deps[0].ID != blocker.ID {
		t.Errorf("deps = %v, %v", deps, err)
	}
}

// D174: a viewer cannot write, an unknown project is 404, and bad input is 400
// before anything reaches the host.
func TestCreateIssueRefusals(t *testing.T) {
	st, url, host, p := writeServer(t)
	task := syncedIssue(t, st, p, 1, domain.IssueTask)
	other, err := st.CreateProject(t.Context(), "other/proj", "oth")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: other.ID, Type: domain.IssueEpic, Title: "x", CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)

	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", viewerTok, `{"type":"task","title":"t"}`); code != http.StatusForbidden {
		t.Errorf("viewer POST = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", "", `{"type":"task","title":"t"}`); code != http.StatusUnauthorized {
		t.Errorf("POST without a token = %d, want 401", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/nope/issues", memberTok, `{"type":"task","title":"t"}`); code != http.StatusNotFound {
		t.Errorf("POST to an unknown project = %d, want 404", code)
	}
	tests := map[string]string{
		"unknown parent key":     `{"type":"task","title":"t","parent_key":"wdg-999"}`,
		"parent of another proj": fmt.Sprintf(`{"type":"task","title":"t","parent_key":%q}`, foreign.Key),
		"unknown blocker key":    `{"type":"task","title":"t","blocked_by_keys":["wdg-999"]}`,
		"task under a task":      fmt.Sprintf(`{"type":"task","title":"t","parent_key":%q}`, task.Key),
		"unknown type":           `{"type":"chore","title":"t"}`,
		"no title":               `{"type":"task","title":"  "}`,
		"label with a comma":     `{"type":"task","title":"t","labels":["a,b"]}`,
		"epic with a parent":     fmt.Sprintf(`{"type":"epic","title":"t","parent_key":%q}`, task.Key),
	}
	for name, body := range tests {
		if code, msg := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", memberTok, body); code != http.StatusBadRequest {
			t.Errorf("%s: POST = %d %s, want 400", name, code, msg)
		}
	}
	if len(host.got) != 0 {
		t.Errorf("the host was written: %+v", host.got)
	}
}

// D174: a host that cannot keep a parent is a 422, a failing host a 502, and a
// project without a repository a 409.
func TestCreateIssueHostErrors(t *testing.T) {
	st, url, host, p := writeServer(t)
	epic := syncedIssue(t, st, p, 1, domain.IssueEpic)
	if _, err := st.CreateProject(t.Context(), "no/repo", "nor"); err != nil {
		t.Fatal(err)
	}
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	post := func(project, body string) int {
		code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/"+project+"/issues", memberTok, body)
		return code
	}
	task := fmt.Sprintf(`{"type":"task","title":"t","parent_key":%q}`, epic.Key)

	host.err = fmt.Errorf("gitlab: %w", domain.ErrIssueRelationUnsupported)
	if code := post("wdg", task); code != http.StatusUnprocessableEntity {
		t.Errorf("unsupported relation = %d, want 422", code)
	}
	host.err = errors.New("boom")
	if code := post("wdg", task); code != http.StatusBadGateway {
		t.Errorf("host failure = %d, want 502", code)
	}
	host.err = nil
	if code := post("nor", `{"type":"task","title":"t"}`); code != http.StatusConflict {
		t.Errorf("project without a repository = %d, want 409", code)
	}
}

// M15.1, D189: an issue is written for a repository the project links, with
// the line that names it, and the issue and the list say which repository it
// is made in; one for a repository the project does not link is refused.
func TestCreateIssueForARepository(t *testing.T) {
	st, url, host, p := writeServer(t)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) == 0 {
		t.Fatalf("connections: %v", err)
	}
	mobile := freeRepo(t, st, conns[0].ID, "acme/mobile", "mob")
	freeRepo(t, st, conns[0].ID, "acme/free", "fre")
	if _, err := st.LinkRepositoryToProject(t.Context(), p.ID, mobile, "setup"); err != nil {
		t.Fatal(err)
	}
	post := func(repo string) (int, []byte) {
		return flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", memberTok,
			fmt.Sprintf(`{"type":"task","title":"Screen","body":"Build it.","repository":%q}`, repo))
	}

	code, raw := post("Acme/Mobile")
	if code != http.StatusCreated {
		t.Fatalf("POST = %d %s", code, raw)
	}
	var got issueDetailJSON
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if want := "Build it.\n\nRepo: acme/mobile\n"; host.got[0].Body != want || got.Spec != want || got.Repository != "acme/mobile" {
		t.Errorf("host body %q, spec %q, repository %q; want the line and acme/mobile", host.got[0].Body, got.Spec, got.Repository)
	}
	if host.repos[0] != queueRepo {
		t.Errorf("written to %s, want the project's primary %s (the issues live there)", host.repos[0], queueRepo)
	}
	code, raw = flagsDo(t, http.MethodGet, url+"/api/issues?project="+p.Name, memberTok, "")
	var list []issueSummaryJSON
	if code != http.StatusOK || json.Unmarshal(raw, &list) != nil || len(list) != 1 || list[0].Repository != "acme/mobile" {
		t.Errorf("list = %d %s, want the repository on the issue", code, raw)
	}

	_, adminTok := createUserWithToken(t, st, "admin1", "admin password 1", domain.PresetAdmin)
	if code, raw := flagsDo(t, http.MethodDelete, url+"/api/projects/wdg/repositories/"+mobile.String(), adminTok, ""); code != http.StatusConflict {
		t.Errorf("unlinking a repository an open issue names = %d %s, want 409", code, raw)
	}
	if code, raw := flagsDo(t, http.MethodDelete, url+"/api/repositories/"+mobile.String(), adminTok, ""); code != http.StatusConflict {
		t.Errorf("deleting a repository an issue names = %d %s, want 409", code, raw)
	}
	if code, raw := post("acme/free"); code != http.StatusBadRequest {
		t.Errorf("a repository the project does not link = %d %s, want 400", code, raw)
	}
	if code, _ := post(""); code != http.StatusCreated || len(host.got) != 2 || host.got[1].Body != "Build it." {
		t.Errorf("no repository = %d, host got %d, body %q; want a plain issue", code, len(host.got), host.got[len(host.got)-1].Body)
	}
}

// D195: a body whose `Repo:` line disagrees with the repository field is
// refused, not written to the host; one that agrees is taken.
func TestCreateIssueRepositoryDisagreesWithTheBody(t *testing.T) {
	st, url, host, p := writeServer(t)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) == 0 {
		t.Fatalf("connections: %v", err)
	}
	mobile := freeRepo(t, st, conns[0].ID, "acme/mobile", "mob")
	web := freeRepo(t, st, conns[0].ID, "acme/web", "web")
	for _, id := range []uuid.UUID{mobile, web} {
		if _, err := st.LinkRepositoryToProject(t.Context(), p.ID, id, "setup"); err != nil {
			t.Fatal(err)
		}
	}
	post := func(body, repo string) int {
		code, _ := flagsDo(t, http.MethodPost, url+"/api/projects/wdg/issues", memberTok,
			fmt.Sprintf(`{"type":"task","title":"Screen","body":%q,"repository":%q}`, body, repo))
		return code
	}
	if code := post("Build it.\nRepo: acme/web", "acme/mobile"); code != http.StatusBadRequest || len(host.got) != 0 {
		t.Errorf("a body naming acme/web for acme/mobile = %d, host got %d; want 400 and nothing written", code, len(host.got))
	}
	if code := post("Build it.\nRepo: `Acme/Mobile`", "acme/mobile"); code != http.StatusCreated {
		t.Errorf("a body naming the same repository = %d, want 201", code)
	}
}

// D195: the list and the page show an issue's repository the same way, also
// once the repository is unlinked from the project after the issue ended.
func TestIssueRepositoryShowsTheSameInTheListAndOnThePage(t *testing.T) {
	st, url, _, p := writeServer(t)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	_, adminTok := createUserWithToken(t, st, "admin1", "admin password 1", domain.PresetAdmin)
	conns, err := st.ListGitConnections(t.Context())
	if err != nil || len(conns) == 0 {
		t.Fatalf("connections: %v", err)
	}
	mobile := freeRepo(t, st, conns[0].ID, "acme/mobile", "mob")
	if _, err := st.LinkRepositoryToProject(t.Context(), p.ID, mobile, "setup"); err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", Spec: "Repo: acme/mobile"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CancelIssue(t.Context(), is.ID, "ana", "not needed"); err != nil {
		t.Fatal(err)
	}
	if code, raw := flagsDo(t, http.MethodDelete, url+"/api/projects/wdg/repositories/"+mobile.String(), adminTok, ""); code >= 300 {
		t.Fatalf("unlink = %d %s", code, raw)
	}
	code, raw := flagsDo(t, http.MethodGet, url+"/api/issues?project="+p.Name, memberTok, "")
	var list []issueSummaryJSON
	if code != http.StatusOK || json.Unmarshal(raw, &list) != nil || len(list) != 1 {
		t.Fatalf("list = %d %s", code, raw)
	}
	code, raw = flagsDo(t, http.MethodGet, url+"/api/issues/"+is.Key, memberTok, "")
	var detail issueDetailJSON
	if code != http.StatusOK || json.Unmarshal(raw, &detail) != nil {
		t.Fatalf("issue = %d %s", code, raw)
	}
	if list[0].Repository != "acme/mobile" || detail.Repository != list[0].Repository {
		t.Errorf("list says %q, page says %q; want both acme/mobile", list[0].Repository, detail.Repository)
	}
}
