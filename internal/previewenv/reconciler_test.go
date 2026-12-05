package previewenv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

const (
	webRepo = "acme/web"
	apiRepo = "acme/api"
)

// sha makes a full commit hash that differs from the others in its first
// characters.
func sha(n int) string { return fmt.Sprintf("%d%039d", n, 0) }

const singleConfig = `
stages:
  - name: preview
    driver: flux-preview
    url: http://previews.example/pr-{changeRequest}
    preview:
      ttl: 24h
      maxPreviews: 1
`

const multiConfig = `
e2e: {command: mise run e2e}
checks:
  preview:seed: {run: [./seed.sh], phases: []}
stages:
  - name: preview
    driver: flux-preview
    url: http://web.example/pr-{changeRequest}
    verify: {suite: e2e}
    preview:
      ttl: 24h
      maxPreviews: 3
      seed: preview:seed
      repos:
        - repo: acme/web
          name: app
          url: http://web.example/pr-{changeRequest}
        - repo: acme/api
        - repo: acme/mobile
          preview: false
`

const offConfig = `
previewChecks: off
stages:
  - name: preview
    driver: flux-preview
    url: http://previews.example/pr-{changeRequest}
`

// fakeProvider is the reconciler's Source, Statuser and the files it reads.
type fakeProvider struct {
	mu     sync.Mutex
	config string
	open   map[string][]domain.OpenChangeRequest
	// state is each change request's provider status, open when absent.
	state map[string]domain.ChangeRequestStatus
	// ci is the checks of each commit; none means green.
	ci       map[string][]domain.Check
	base     map[string]string
	listed   int
	statuses []string
	listErr  error
}

func (p *fakeProvider) ResolveRef(context.Context, string, string) (string, error) {
	return sha(9), nil
}

func (p *fakeProvider) FileAt(_ context.Context, _, path, _ string) ([]byte, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if path != config.ProjectConfigPath {
		return nil, false, nil
	}
	return []byte(p.config), p.config != "", nil
}

func (p *fakeProvider) ListOpenChangeRequests(_ context.Context, repo string) ([]domain.OpenChangeRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.listed++
	return p.open[repo], p.listErr
}

func (p *fakeProvider) ChangeRequestStatus(_ context.Context, repo string, n int) (domain.ChangeRequestStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.state[fmt.Sprintf("%s#%d", repo, n)]; ok {
		return s, nil
	}
	return domain.ChangeRequestOpen, nil
}

func (p *fakeProvider) CommitStatus(_ context.Context, _, commit string) (domain.CommitStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	checks, ok := p.ci[commit]
	if !ok {
		checks = []domain.Check{{Name: "ci", State: domain.CheckSuccess}}
	}
	return domain.CommitStatus{SHA: commit, State: domain.CombineChecks(checks), Checks: checks}, nil
}

func (p *fakeProvider) BranchHead(_ context.Context, repo, _ string) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.base[repo]
	return h, ok, nil
}

func (p *fakeProvider) SetCommitStatus(_ context.Context, repo, commit, ctxName string, state domain.CheckState, desc, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statuses = append(p.statuses, fmt.Sprintf("%s %s %s %s %s", repo, commit[:1], ctxName, state, desc))
	return nil
}

func (p *fakeProvider) setOpen(repo string, crs ...domain.OpenChangeRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open[repo] = crs
}

// fakeStarter records what the reconciler started and canceled.
type fakeStarter struct {
	mu       sync.Mutex
	started  []startedWorkflow
	canceled []string
	// running holds the IDs of workflows that stay open after a cancel (M20.1).
	running map[string]bool
	err     error
}

type startedWorkflow struct {
	ID string
	In activities.PreviewEnvironmentInput
}

func (s *fakeStarter) StartPreviewEnvironment(_ context.Context, id string, in activities.PreviewEnvironmentInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.started = append(s.started, startedWorkflow{ID: id, In: in})
	return nil
}

func (s *fakeStarter) CancelPreviewEnvironment(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.canceled = append(s.canceled, id)
	return s.running[id], nil
}

func (s *fakeStarter) take() []startedWorkflow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.started
	s.started = nil
	return out
}

type fixture struct {
	t       *testing.T
	r       *Reconciler
	prov    *fakeProvider
	starter *fakeStarter
	st      *store.Store
	project domain.Project
	repos   []store.ActiveProjectRepo
	now     time.Time
	logs    *bytes.Buffer
	// runs says which run opened each open change request.
	runs map[string]map[int]uuid.UUID
}

func newFixture(t *testing.T, cfg string, repos ...string) *fixture {
	t.Helper()
	reg, err := drivers.NewRegistry(&driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Rollback: true, Health: true, Preview: true}})
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.New(t)
	project, err := st.CreateProject(t.Context(), "acme", "ac")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) == 0 {
		repos = []string{webRepo}
	}
	f := &fixture{t: t, st: st, project: project, starter: &fakeStarter{}, logs: &bytes.Buffer{}, now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
		prov: &fakeProvider{config: cfg, open: map[string][]domain.OpenChangeRequest{}, state: map[string]domain.ChangeRequestStatus{},
			ci: map[string][]domain.Check{}, base: map[string]string{apiRepo: sha(80), webRepo: sha(81)}},
		runs: map[string]map[int]uuid.UUID{}}
	for i, name := range repos {
		f.repos = append(f.repos, store.ActiveProjectRepo{ProjectID: project.ID, ProjectName: project.Name, ProjectKeyPrefix: "ac", RepositoryID: uuid.New(),
			FullName: name, BaseBranch: "main", Primary: i == 0, Position: i, Provider: domain.GitProviderGitHub})
	}
	f.r = &Reconciler{Store: st, Source: f.prov, Files: f.prov, Drivers: reg, Starter: f.starter, Statuses: f.prov, Domain: "xmischu.org",
		Interval: time.Hour, Now: func() time.Time { return f.now }, Log: slog.New(slog.NewTextHandler(f.logs, nil)),
		ListRepos: func(context.Context) ([]store.ActiveProjectRepo, error) { return f.repos, nil },
		OpenRuns:  func(_ context.Context, repo string) (map[int]uuid.UUID, error) { return f.runs[repo], nil }}
	return f
}

func cr(repo string, number, head int) domain.OpenChangeRequest {
	return domain.OpenChangeRequest{Number: number, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), Title: "change",
		Branch: fmt.Sprintf("feature/%d", number), BaseBranch: "main", HeadSHA: sha(head)}
}

func (f *fixture) tick() {
	f.t.Helper()
	if err := f.r.Tick(f.t.Context()); err != nil {
		f.t.Fatalf("Tick: %v\n%s", err, f.logs)
	}
}

func (f *fixture) previews() []domain.Preview {
	f.t.Helper()
	out, err := f.st.ListPreviews(f.t.Context(), f.project.ID, true)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) preview(key string) domain.Preview {
	f.t.Helper()
	p, err := f.st.GetPreviewByKey(f.t.Context(), key)
	if err != nil {
		f.t.Fatalf("preview %s: %v\n%s", key, err, f.logs)
	}
	return p
}

// deployed does what the workflow does when a deployment succeeded.
func (f *fixture) deployed(key string) domain.Preview {
	f.t.Helper()
	p := f.preview(key)
	out, err := f.st.TransitionPreview(f.t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewReady, store.PreviewUpdate{Deployed: p.Desired, DriverState: json.RawMessage(`{"commit":"c"}`)})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func head(p domain.Preview, repo string) domain.PreviewHead {
	for _, h := range p.Desired {
		if h.Repo == repo {
			return h
		}
	}
	return domain.PreviewHead{}
}

// M20.1 (D262): a change request that opens gets a preview, queued and then
// admitted, whose deployment starts with the stage read from the base branch;
// its public host is under the previews domain.
func TestReconcilerCreatesAndDeploysPreview(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()

	p := f.preview("ac-7")
	if p.Status != domain.PreviewDeploying || len(p.Desired) != 1 || p.Desired[0] != (domain.PreviewHead{Repo: webRepo, Number: 7, SHA: sha(1), Role: domain.PreviewRoleEntry, Branch: "feature/7"}) {
		t.Fatalf("preview = %+v", p)
	}
	if len(p.Entries) != 1 || p.Entries[0] != (domain.PreviewEntry{Name: "app", Repo: webRepo, Host: "ac-7.xmischu.org", Upstream: "http://previews.example/pr-7"}) {
		t.Errorf("entries = %+v", p.Entries)
	}
	if !p.ExpiresAt.After(p.LastPushAt) || p.ExpiresAt.Sub(p.LastPushAt) != 24*time.Hour {
		t.Errorf("expires %s, pushed %s", p.ExpiresAt, p.LastPushAt)
	}
	started := f.starter.take()
	if len(started) != 1 || started[0].ID != "preview-env/"+p.ID.String() || started[0].In.Op != activities.PreviewOpDeploy ||
		started[0].In.Stage.Driver != "flux-preview" || started[0].In.Primary != webRepo || started[0].In.BaseBranch != "main" {
		t.Errorf("started = %+v", started)
	}

	// Looking again changes nothing, and the deployment is asked for again only
	// because it has not finished (a running workflow is left as it is).
	f.tick()
	if again := f.preview("ac-7"); !again.ExpiresAt.Equal(p.ExpiresAt) || again.Status != domain.PreviewDeploying {
		t.Errorf("after a second look: %+v", again)
	}
}

// A change request whose CI has not passed is not previewed; once it passes it
// is. A new head whose CI is pending keeps the previous head's preview.
func TestReconcilerWaitsForGreenCI(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.prov.ci[sha(1)] = []domain.Check{{Name: "ci", State: domain.CheckPending}}
	f.tick()
	if got := f.previews(); len(got) != 0 {
		t.Fatalf("a head with pending CI got a preview: %+v", got)
	}

	// Frankie's own statuses are no CI: frankie/preview pending does not hold it.
	f.prov.ci[sha(1)] = []domain.Check{{Name: "ci", State: domain.CheckSuccess}, {Name: "frankie/preview", State: domain.CheckPending}}
	f.tick()
	p := f.deployed("ac-7")
	if head(p, webRepo).SHA != sha(1) {
		t.Fatalf("desired = %+v", p.Desired)
	}

	// A new head: the preview keeps the old one while its CI runs, and takes the
	// new one once it is green.
	f.prov.setOpen(webRepo, cr(webRepo, 7, 2))
	f.prov.ci[sha(2)] = []domain.Check{{Name: "ci", State: domain.CheckPending}}
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewReady || head(got, webRepo).SHA != sha(1) {
		t.Fatalf("while CI runs: %s at %s", got.Status, head(got, webRepo).SHA)
	}
	f.starter.take()
	f.prov.ci[sha(2)] = []domain.Check{{Name: "ci", State: domain.CheckSuccess}}
	f.now = f.now.Add(time.Hour)
	f.tick()
	got := f.preview("ac-7")
	started := f.starter.take()
	if got.Status != domain.PreviewDeploying || head(got, webRepo).SHA != sha(2) || len(got.Deployed) != 1 || got.Deployed[0].SHA != sha(1) ||
		len(started) != 1 || started[0].In.Op != activities.PreviewOpDeploy {
		t.Errorf("after the new head: %s desired %s deployed %+v, started %+v", got.Status, head(got, webRepo).SHA, got.Deployed, started)
	}
	if !got.LastPushAt.After(p.LastPushAt) || !got.ExpiresAt.After(p.ExpiresAt) {
		t.Errorf("a push did not keep it alive: pushed %s, expires %s", got.LastPushAt, got.ExpiresAt)
	}
}

// A draft and a change request from a fork are not previewed.
func TestReconcilerSkipsDraftsForksAndOtherBases(t *testing.T) {
	f := newFixture(t, singleConfig)
	draft, fork, other := cr(webRepo, 1, 1), cr(webRepo, 2, 2), cr(webRepo, 3, 3)
	draft.Draft, fork.Fork, other.BaseBranch = true, true, "release"
	f.prov.setOpen(webRepo, draft, fork, other)
	f.tick()
	if got := f.previews(); len(got) != 0 {
		t.Errorf("previews = %+v", got)
	}
}

// A change request that merged or closed takes its preview down, with the
// reason the provider gives; the deployment in flight is canceled first.
func TestReconcilerRemovesPreviewOnMergeAndClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status domain.ChangeRequestStatus
		reason domain.PreviewRemoveReason
	}{{"merged", domain.ChangeRequestMerged, domain.PreviewRemovedMerged}, {"closed", domain.ChangeRequestClosed, domain.PreviewRemovedClosed}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, singleConfig)
			f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
			f.tick()
			p := f.deployed("ac-7")
			f.starter.take()

			f.prov.setOpen(webRepo)
			f.prov.state[webRepo+"#7"] = tc.status
			f.tick()
			got := f.preview("ac-7")
			started := f.starter.take()
			if got.Status != domain.PreviewRemoving || got.RemoveReason != tc.reason {
				t.Fatalf("preview = %s (%s)", got.Status, got.RemoveReason)
			}
			if len(started) != 1 || started[0].ID != "preview-env/"+p.ID.String()+"/remove" || started[0].In.Op != activities.PreviewOpRemove ||
				len(f.starter.canceled) == 0 || f.starter.canceled[len(f.starter.canceled)-1] != "preview-env/"+p.ID.String() {
				t.Errorf("started %+v, canceled %v", started, f.starter.canceled)
			}

			// Once the workflow marked it removed, it is not made again while the
			// change request stays gone.
			if _, err := f.st.TransitionPreview(t.Context(), p.ID, domain.PreviewRemoving, domain.PreviewRemoved, store.PreviewUpdate{}); err != nil {
				t.Fatal(err)
			}
			f.tick()
			if f.starter.take() != nil {
				t.Error("a removed preview was started again")
			}
		})
	}
}

// A change request still open that is not in the list (a provider hiccup) keeps
// its preview; one the list cannot be read for is not concluded from either.
func TestReconcilerKeepsPreviewWhenListingFails(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.deployed("ac-7")

	f.prov.listErr = fmt.Errorf("rate limited")
	if err := f.r.Tick(t.Context()); err == nil {
		t.Error("a listing that failed was not reported")
	}
	f.prov.listErr = nil
	f.prov.setOpen(webRepo) // still open on the provider
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewReady {
		t.Errorf("preview = %s", got.Status)
	}
}

// The ttl counts from the last push: an idle preview is removed, and is not made
// again from the same head, but a new head makes it again.
func TestReconcilerRemovesIdlePreviewAtTTL(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	p := f.deployed("ac-7")
	f.starter.take()

	f.now = p.ExpiresAt.Add(time.Minute)
	f.tick()
	got := f.preview("ac-7")
	if got.Status != domain.PreviewRemoving || got.RemoveReason != domain.PreviewRemovedTTL {
		t.Fatalf("preview = %s (%s)", got.Status, got.RemoveReason)
	}
	if _, err := f.st.TransitionPreview(t.Context(), p.ID, domain.PreviewRemoving, domain.PreviewRemoved, store.PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	live, err := f.st.ListPreviews(t.Context(), f.project.ID, false)
	if err != nil || len(live) != 0 {
		t.Fatalf("the idle change request got its preview back: %+v, %v", live, err)
	}

	f.prov.setOpen(webRepo, cr(webRepo, 7, 2))
	f.tick()
	if again := f.preview("ac-7"); again.ID == p.ID || again.Status != domain.PreviewDeploying || head(again, webRepo).SHA != sha(2) {
		t.Errorf("a new head: %+v", again)
	}
}

// Extending a preview keeps it past its ttl.
func TestReconcilerKeepsExtendedPreview(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	p := f.deployed("ac-7")
	if _, err := f.st.ExtendPreview(t.Context(), p.ID, p.ExpiresAt.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.now = p.ExpiresAt.Add(time.Hour)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewReady {
		t.Errorf("preview = %s", got.Status)
	}
}

// Beyond maxPreviews a preview waits, and the one that waited longest takes the
// place that frees.
func TestReconcilerQueuesBeyondMaxPreviews(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.deployed("ac-7")
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1), cr(webRepo, 9, 3))
	f.tick()
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1), cr(webRepo, 9, 3), cr(webRepo, 8, 2))
	f.tick()
	f.starter.take()

	for _, k := range []string{"ac-9", "ac-8"} {
		if got := f.preview(k); got.Status != domain.PreviewQueued || got.QueuedAt == nil {
			t.Fatalf("%s = %s", k, got.Status)
		}
	}

	// 7 merges; 9 queued first and is admitted, 8 keeps waiting.
	f.prov.setOpen(webRepo, cr(webRepo, 9, 3), cr(webRepo, 8, 2))
	f.prov.state[webRepo+"#7"] = domain.ChangeRequestMerged
	f.tick()
	seven := f.preview("ac-7")
	if seven.Status != domain.PreviewRemoving {
		t.Fatalf("ac-7 = %s", seven.Status)
	}
	if got := f.preview("ac-9"); got.Status != domain.PreviewQueued {
		t.Fatalf("ac-9 took a place that 7 still holds: %s", got.Status)
	}
	if _, err := f.st.TransitionPreview(t.Context(), seven.ID, domain.PreviewRemoving, domain.PreviewRemoved, store.PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if got := f.preview("ac-9"); got.Status != domain.PreviewDeploying {
		t.Errorf("ac-9 = %s", got.Status)
	}
	if got := f.preview("ac-8"); got.Status != domain.PreviewQueued {
		t.Errorf("ac-8 = %s", got.Status)
	}
}

// A queued preview whose change request went away is removed at once, without a
// workflow.
func TestReconcilerRemovesQueuedPreviewAtOnce(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1), cr(webRepo, 8, 2))
	f.tick()
	f.starter.take()
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.prov.state[webRepo+"#8"] = domain.ChangeRequestClosed
	f.tick()
	if got := f.preview("ac-8"); got.Status != domain.PreviewRemoved || got.RemoveReason != domain.PreviewRemovedClosed {
		t.Errorf("ac-8 = %s (%s)", got.Status, got.RemoveReason)
	}
	for _, s := range f.starter.take() {
		if strings.Contains(s.ID, f.preview("ac-8").ID.String()) {
			t.Errorf("a workflow was started for a preview that never ran: %+v", s)
		}
	}
}

// A project that turns environments off, or whose configuration is invalid.
func TestReconcilerFollowsProjectConfig(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.deployed("ac-7")
	f.starter.take()

	// An invalid configuration changes nothing and is said once.
	f.prov.config = "stages: [{name: preview, driver: nope}]"
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1), cr(webRepo, 8, 2))
	f.tick()
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewReady {
		t.Errorf("preview = %s", got.Status)
	}
	if n := len(f.previews()); n != 1 {
		t.Errorf("%d previews: a project with an invalid configuration got a new one", n)
	}
	if n := strings.Count(f.logs.String(), "configuration is invalid"); n != 1 {
		t.Errorf("the invalid configuration was logged %d times", n)
	}

	// previewChecks: off takes every preview down.
	f.prov.config = offConfig
	f.tick()
	got := f.preview("ac-7")
	started := f.starter.take()
	if got.Status != domain.PreviewRemoving || got.RemoveReason != domain.PreviewRemovedConfig || len(started) != 1 || started[0].In.Op != activities.PreviewOpRemove ||
		started[0].In.Stage.Driver != "flux-preview" {
		t.Errorf("preview = %s (%s), started %+v", got.Status, got.RemoveReason, started)
	}
}

// With several repositories: a change in the web repository deploys the api at
// its base head, and that base head stays while the change does not move; the
// mobile repository is never deployed and its change requests are "not
// previewed". Entry points get their hosts and upstreams from the anchor.
func TestReconcilerDeploysUntouchedRepositoriesAtBase(t *testing.T) {
	f := newFixture(t, multiConfig, webRepo, apiRepo, "acme/mobile")
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.prov.setOpen("acme/mobile", cr("acme/mobile", 2, 5))
	f.tick()
	p := f.preview("ac-7")
	web, api := head(p, webRepo), head(p, apiRepo)
	if web.SHA != sha(1) || web.Base || api.SHA != sha(80) || !api.Base || api.Role != domain.PreviewRoleDeployed || api.Branch != "main" || len(p.Desired) != 2 {
		t.Fatalf("desired = %+v", p.Desired)
	}
	if len(p.Entries) != 1 || p.Entries[0].Host != "ac-7.xmischu.org" || p.Entries[0].Upstream != "http://web.example/pr-7" {
		t.Errorf("entries = %+v", p.Entries)
	}
	if len(f.prov.statuses) != 1 || !strings.Contains(f.prov.statuses[0], "acme/mobile") || !strings.Contains(f.prov.statuses[0], "success Not previewed") {
		t.Errorf("statuses = %v", f.prov.statuses)
	}
	f.tick()
	if len(f.prov.statuses) != 1 {
		t.Errorf("the not-previewed status was set again: %v", f.prov.statuses)
	}

	// The api's base moves: the preview does not follow it.
	f.prov.base[apiRepo] = sha(82)
	f.tick()
	if got := head(f.preview("ac-7"), apiRepo); got.SHA != sha(80) {
		t.Errorf("api moved to %s without a new head of the change", got.SHA)
	}
	// A new head of the change takes the current base along.
	f.prov.setOpen(webRepo, cr(webRepo, 7, 2))
	f.tick()
	if got := f.preview("ac-7"); head(got, apiRepo).SHA != sha(82) || head(got, webRepo).SHA != sha(2) {
		t.Errorf("desired = %+v", got.Desired)
	}
}

// The change requests of one run form one preview, in the primary repository's
// change request's name, with every member's head.
func TestReconcilerGroupsChangeRequestsOfARun(t *testing.T) {
	f := newFixture(t, multiConfig, webRepo, apiRepo, "acme/mobile")
	is, err := f.st.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "both", Status: domain.IssueRunning, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.CreateRun(t.Context(), store.NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "wf-" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	f.runs[apiRepo] = map[int]uuid.UUID{4: run.ID}
	f.runs[webRepo] = map[int]uuid.UUID{9: run.ID}
	f.prov.setOpen(apiRepo, cr(apiRepo, 4, 4))
	f.prov.setOpen(webRepo, cr(webRepo, 9, 1), cr(webRepo, 10, 7))
	f.tick()

	if n := len(f.previews()); n != 2 {
		t.Fatalf("%d previews, want the run's and the other change request's", n)
	}
	p := f.preview("ac-9")
	if p.RunID == nil || *p.RunID != run.ID || len(p.Desired) != 2 || head(p, webRepo).Number != 9 || head(p, apiRepo).Number != 4 || head(p, apiRepo).Base {
		t.Fatalf("preview = %+v", p)
	}
	if p.Entries[0].Upstream != "http://web.example/pr-9" {
		t.Errorf("entries = %+v", p.Entries)
	}

	// The api's change request merging first does not end the preview, nor
	// rename it: its anchor is the web change request.
	f.prov.setOpen(apiRepo)
	f.prov.state[apiRepo+"#4"] = domain.ChangeRequestMerged
	f.tick()
	if got := f.preview("ac-9"); got.Status == domain.PreviewRemoving || got.Status == domain.PreviewRemoved || got.ID != p.ID {
		t.Errorf("preview = %+v", got)
	}
}

// A repository the listing of which the provider does not support (Bitbucket)
// is skipped, not an error.
func TestReconcilerSkipsProvidersWithoutPreviewChecks(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.repos[0].Provider = domain.GitProviderBitbucket
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	if got := f.previews(); len(got) != 0 || f.prov.listed != 0 {
		t.Errorf("previews = %+v after %d listings", got, f.prov.listed)
	}
}

// A workflow that cannot be started is reported and tried again next time.
func TestReconcilerRetriesAWorkflowThatDidNotStart(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.starter.err = fmt.Errorf("temporal is down")
	if err := f.r.Tick(t.Context()); err == nil {
		t.Fatal("a workflow that did not start was not reported")
	}
	f.starter.err = nil
	f.tick()
	if started := f.starter.take(); len(started) != 1 || started[0].In.Op != activities.PreviewOpDeploy {
		t.Errorf("started = %+v", started)
	}
}

// A preview that failed is redeployed only for a new head, and one that is
// ready is not touched while its head stands.
func TestReconcilerRedeploysFailedPreviewOnNewHead(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	p := f.preview("ac-7")
	if _, err := f.st.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewFailed, store.PreviewUpdate{Deployed: p.Desired, Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	f.starter.take()
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewFailed || f.starter.take() != nil {
		t.Fatalf("a failed preview was deployed again for the same head: %s", got.Status)
	}
	f.prov.setOpen(webRepo, cr(webRepo, 7, 2))
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying || got.Error != "" {
		t.Errorf("preview = %s (%q)", got.Status, got.Error)
	}
}

// A hint that a change request or its CI changed wakes the reconciler before
// its interval.
func TestReconcilerRunWakesOnHints(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.r.Hints = hints.NewBus()
	f.r.Interval = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { f.r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	listed := func() int {
		f.prov.mu.Lock()
		defer f.prov.mu.Unlock()
		return f.prov.listed
	}
	waitFor := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for listed() < n {
			if time.Now().After(deadline) {
				t.Fatalf("listed %d times, want %d", listed(), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(1)
	f.r.Hints.Publish(domain.ProviderHint{Repo: webRepo, Kind: domain.HintCI, SHA: sha(1)})
	waitFor(2)
	f.r.Hints.Publish(domain.ProviderHint{Repo: webRepo, Kind: domain.HintChangeRequest, Number: 7})
	waitFor(3)
	f.r.Hints.Publish(domain.ProviderHint{Repo: webRepo, Kind: domain.HintIssue})
	time.Sleep(50 * time.Millisecond)
	if n := listed(); n != 3 {
		t.Errorf("an issue hint woke it: listed %d times", n)
	}
}

// failPublish does what the workflow does when the driver never took the heads:
// the preview fails with nothing deployed and no driver state.
func (f *fixture) failPublish(key string) domain.Preview {
	f.t.Helper()
	p := f.preview(key)
	out, err := f.st.TransitionPreview(f.t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewFailed, store.PreviewUpdate{Error: "publishing it failed"})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// M20.1 (D262): only a change request of the primary repository anchors a
// preview. One in another repository (even one the stage deploys) has none, says
// so once per head, and does not collide with the primary's change request of
// the same number.
func TestReconcilerAnchorsOnlyOnThePrimaryRepository(t *testing.T) {
	f := newFixture(t, multiConfig, webRepo, apiRepo)
	f.prov.setOpen(apiRepo, cr(apiRepo, 4, 4))
	f.tick()
	f.tick()
	if got := f.previews(); len(got) != 0 {
		t.Fatalf("previews = %+v for a change request of a secondary repository", got)
	}
	if len(f.prov.statuses) != 1 || !strings.Contains(f.prov.statuses[0], apiRepo) || !strings.Contains(f.prov.statuses[0], "success Not previewed") {
		t.Errorf("statuses = %v", f.prov.statuses)
	}

	// A web change request with the same number is the preview's anchor, in the
	// primary's key; the api's change request stays without one.
	f.prov.setOpen(webRepo, cr(webRepo, 4, 1))
	f.tick()
	p := f.preview("ac-4")
	if p.AnchorRepo != webRepo || head(p, webRepo).Number != 4 || head(p, apiRepo).SHA != sha(80) || !head(p, apiRepo).Base {
		t.Fatalf("preview = %+v", p)
	}
	if n := len(f.previews()); n != 1 {
		t.Errorf("%d previews", n)
	}
}

// A run whose primary change request is gone (merged first) has no anchor left:
// its preview ends and the member that remains gets none.
func TestReconcilerEndsAPreviewWhenItsPrimaryChangeRequestMerges(t *testing.T) {
	f := newFixture(t, multiConfig, webRepo, apiRepo)
	is, err := f.st.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.project.ID, Type: domain.IssueTask, Title: "both", Status: domain.IssueRunning, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.CreateRun(t.Context(), store.NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "wf-" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	f.runs[apiRepo] = map[int]uuid.UUID{4: run.ID}
	f.runs[webRepo] = map[int]uuid.UUID{9: run.ID}
	f.prov.setOpen(apiRepo, cr(apiRepo, 4, 4))
	f.prov.setOpen(webRepo, cr(webRepo, 9, 1))
	f.tick()
	if got := f.preview("ac-9"); got.RunID == nil {
		t.Fatalf("preview = %+v", got)
	}
	f.prov.setOpen(webRepo)
	f.prov.state[webRepo+"#9"] = domain.ChangeRequestMerged
	f.tick()
	if got := f.preview("ac-9"); got.Status != domain.PreviewRemoving || got.RemoveReason != domain.PreviewRemovedMerged {
		t.Errorf("preview = %s (%s)", got.Status, got.RemoveReason)
	}
	for _, k := range []string{"ac-4", "ac-api-4"} {
		if _, err := f.st.GetPreviewByKey(t.Context(), k); err == nil {
			t.Errorf("the remaining member got a preview %s", k)
		}
	}
}

// M20.1 (D262): a preview whose Publish failed (nothing deployed) is tried again
// with a growing wait, and at once for a new head.
func TestReconcilerRetriesAFailedPublishWithBackoff(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.starter.take()
	f.failPublish("ac-7")

	deployments := func() int { return len(f.starter.take()) }
	f.tick() // the first retry is at once
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying || deployments() != 1 {
		t.Fatalf("preview = %s", got.Status)
	}
	f.failPublish("ac-7")
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewFailed || deployments() != 0 {
		t.Fatalf("retried again without waiting: %s", got.Status)
	}
	f.now = f.now.Add(retryBackoff + time.Second)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying || deployments() != 1 {
		t.Fatalf("not retried after the wait: %s", got.Status)
	}
	// The wait doubles.
	f.failPublish("ac-7")
	f.now = f.now.Add(retryBackoff + time.Second)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewFailed {
		t.Fatalf("retried before the doubled wait: %s", got.Status)
	}
	f.now = f.now.Add(retryBackoff)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying {
		t.Fatalf("not retried after the doubled wait: %s", got.Status)
	}
	// A new head does not wait.
	f.failPublish("ac-7")
	f.prov.setOpen(webRepo, cr(webRepo, 7, 2))
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying || head(got, webRepo).SHA != sha(2) {
		t.Errorf("a new head waited: %s", got.Status)
	}
}

// A failed preview with no driver state holds nothing, so it takes no place
// from a preview that could run, and its retry waits for room.
func TestReconcilerFailedPreviewWithoutStateTakesNoPlace(t *testing.T) {
	f := newFixture(t, singleConfig) // maxPreviews: 1
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.failPublish("ac-7")
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1), cr(webRepo, 8, 2))
	f.starter.take()
	f.tick()
	// 8 took the only place; 7 waits for it rather than deploying beside it.
	if got := f.preview("ac-8"); got.Status != domain.PreviewDeploying {
		t.Fatalf("ac-8 = %s", got.Status)
	}
	if got := f.preview("ac-7"); got.Status != domain.PreviewFailed {
		t.Fatalf("ac-7 = %s: a failed preview with nothing deployed took a place", got.Status)
	}
	f.deployed("ac-8")
	f.now = f.now.Add(time.Hour)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewFailed {
		t.Errorf("ac-7 deployed beyond maxPreviews: %s", got.Status)
	}
}

// M20.1 (D262): a preview that came back queued for want of room waits before
// it is admitted again, and the wait grows.
func TestReconcilerBacksOffAPreviewWithoutRoom(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	noRoom := func() {
		p := f.preview("ac-7")
		if _, err := f.st.TransitionPreview(t.Context(), p.ID, domain.PreviewDeploying, domain.PreviewQueued, store.PreviewUpdate{Error: "no room for a preview on preview"}); err != nil {
			t.Fatal(err)
		}
	}
	noRoom()
	f.tick() // the reconciler sees it back in the queue
	if got := f.preview("ac-7"); got.Status != domain.PreviewQueued {
		t.Fatalf("admitted again at once: %s", got.Status)
	}
	f.now = f.now.Add(noRoomBackoff + time.Second)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying || got.Error == "" {
		t.Fatalf("not admitted after the wait: %s (error %q: the reason it waited is kept until a deployment ends)", got.Status, got.Error)
	}
	noRoom()
	f.tick()
	f.now = f.now.Add(noRoomBackoff + time.Second)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewQueued {
		t.Fatalf("the second wait is not longer: %s", got.Status)
	}
	f.now = f.now.Add(noRoomBackoff)
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewDeploying {
		t.Errorf("not admitted after the longer wait: %s", got.Status)
	}
}

// M20.1 (D262): taking a preview down does not depend on what the reconciler
// remembers of the project's stage (the workflow reads the stage stored with
// the preview), nor on the project still having a primary repository; and a
// deployment that still runs closes first.
func TestReconcilerRemovesWithoutAStageAndWaitsForTheDeployment(t *testing.T) {
	f := newFixture(t, singleConfig)
	f.prov.setOpen(webRepo, cr(webRepo, 7, 1))
	f.tick()
	f.deployed("ac-7")
	f.starter.take()

	// The control plane restarted (nothing remembered) and the project has no
	// primary repository any more.
	f.r.stages = nil
	f.repos[0].Primary = false
	deployID := "preview-env/" + f.preview("ac-7").ID.String()
	f.starter.running = map[string]bool{deployID: true}
	f.tick()
	if got := f.preview("ac-7"); got.Status != domain.PreviewRemoving || got.RemoveReason != domain.PreviewRemovedConfig {
		t.Fatalf("preview = %s (%s)", got.Status, got.RemoveReason)
	}
	if started := f.starter.take(); len(started) != 0 {
		t.Fatalf("a removal started while the deployment still runs: %+v", started)
	}
	if !slices.Contains(f.starter.canceled, deployID) {
		t.Errorf("the deployment was not canceled: %v", f.starter.canceled)
	}

	f.starter.running = nil
	f.tick()
	started := f.starter.take()
	if len(started) != 1 || started[0].In.Op != activities.PreviewOpRemove || started[0].In.Stage.Driver != "" {
		t.Errorf("started = %+v", started)
	}
}
