package previewcheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

const repoName = "acme/app"

// head makes a commit hash that differs from the others in its first characters.
func head(n int) string { return fmt.Sprintf("%d%039d", n, 0) }

// fakeProvider is the poller's Source and FileReader.
type fakeProvider struct {
	mu     sync.Mutex
	config string // .factory/config.yaml at the base branch
	open   []domain.OpenChangeRequest
	err    error
	listed int
	// configFrom is the repository each read of the configuration asked for.
	configFrom []string
}

func (p *fakeProvider) ResolveRef(context.Context, string, string) (string, error) {
	return head(1), nil
}

func (p *fakeProvider) FileAt(_ context.Context, repo, path, _ string) ([]byte, bool, error) {
	if path != config.ProjectConfigPath {
		return nil, false, nil
	}
	p.configFrom = append(p.configFrom, repo)
	return []byte(p.config), p.config != "", nil
}

func (p *fakeProvider) ListOpenChangeRequests(context.Context, string) ([]domain.OpenChangeRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.listed++
	return p.open, p.err
}

// fakeStarter records what the poller started and canceled.
type fakeStarter struct {
	started    []activities.PreviewCheckInput
	canceled   []string
	notRunning map[string]bool
	startErr   error
}

func (s *fakeStarter) StartPreviewCheck(_ context.Context, in activities.PreviewCheckInput) error {
	if s.startErr != nil {
		return s.startErr
	}
	s.started = append(s.started, in)
	return nil
}

func (s *fakeStarter) CancelPreviewCheck(_ context.Context, id string) error {
	s.canceled = append(s.canceled, id)
	if s.notRunning[id] {
		return ErrNotRunning
	}
	return nil
}

const previewConfig = `
e2e: {command: mise run e2e}
stages:
  - name: preview
    driver: flux-preview
    url: http://previews.example/pr-{changeRequest}
    verify: e2e-suite
`

type fixture struct {
	t       *testing.T
	p       *Poller
	prov    *fakeProvider
	starter *fakeStarter
	st      *store.Store
	logs    *bytes.Buffer
}

func newFixture(t *testing.T, cfg string, open ...domain.OpenChangeRequest) *fixture {
	t.Helper()
	reg, err := drivers.NewRegistry(&driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Rollback: true, Health: true, Preview: true}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, prov: &fakeProvider{config: cfg, open: open}, starter: &fakeStarter{notRunning: map[string]bool{}}, st: storetest.New(t), logs: &bytes.Buffer{}}
	f.p = &Poller{Store: f.st, Source: f.prov, Files: f.prov, Drivers: reg, Starter: f.starter, Interval: time.Hour,
		Log: slog.New(slog.NewTextHandler(f.logs, nil)),
		ListRepos: func(context.Context) ([]Repo, error) {
			return []Repo{{Name: repoName, BaseBranch: "main", Provider: domain.GitProviderGitHub}}, nil
		}}
	return f
}

func cr(number int, headSHA string) domain.OpenChangeRequest {
	return domain.OpenChangeRequest{Number: number, URL: fmt.Sprintf("https://github.com/acme/app/pull/%d", number), Title: fmt.Sprintf("change %d", number),
		Branch: fmt.Sprintf("feature/%d", number), BaseBranch: "main", HeadSHA: headSHA}
}

func (f *fixture) poll() {
	f.t.Helper()
	if err := f.p.Poll(f.t.Context()); err != nil {
		f.t.Fatalf("Poll: %v", err)
	}
}

func (f *fixture) started() []int {
	var out []int
	for _, in := range f.starter.started {
		out = append(out, in.Number)
	}
	return out
}

// recordCheck records a check of a head with a status, as the workflow would.
func (f *fixture) recordCheck(number int, headSHA string, status domain.PreviewCheckStatus) domain.PreviewCheck {
	f.t.Helper()
	c, err := f.st.UpsertPreviewCheck(f.t.Context(), store.NewPreviewCheck{Repo: repoName, Number: number, ChangeRequestURL: cr(number, headSHA).URL, Title: "t",
		Branch: "feature/x", BaseBranch: "main", HeadSHA: headSHA, TemporalWorkflowID: activities.PreviewCheckWorkflowID(repoName, number, headSHA)})
	if err != nil {
		f.t.Fatal(err)
	}
	if status.Active() {
		if c, err = f.st.SetPreviewCheckStatus(f.t.Context(), c.ID, status, "", ""); err != nil {
			f.t.Fatal(err)
		}
	} else if c, err = f.st.EndPreviewCheck(f.t.Context(), c.ID, status, "done", ""); err != nil {
		f.t.Fatal(err)
	}
	return c
}

// D151: an open change request no run opened on a project with a preview
// stage is checked without a person asking, with what the project's
// configuration says.
func TestPollStartsACheckOfAnOutsideChangeRequest(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(7)))
	f.poll()
	if len(f.starter.started) != 1 {
		t.Fatalf("started %v", f.starter.started)
	}
	in := f.starter.started[0]
	if in.Repo != repoName || in.Number != 7 || in.HeadSHA != head(7) || in.Branch != "feature/7" || in.BaseBranch != "main" || in.Title != "change 7" ||
		in.ChangeRequestURL != "https://github.com/acme/app/pull/7" || in.Mode != config.PreviewChecksAuto ||
		in.Stage.Name != "preview" || in.Stage.URLFor(7) != "http://previews.example/pr-7" || in.Stage.Verify != config.VerifyE2ESuite {
		t.Errorf("started %+v", in)
	}
}

// D172: a repository the preview stage deploys but that is not the primary
// (a future driver) is checked with the project's configuration, which lives
// in the primary.
func TestPollReadsTheConfigurationOfAMemberFromThePrimary(t *testing.T) {
	f := newFixture(t, previewConfig, cr(3, head(3)))
	f.p.ListRepos = func(context.Context) ([]Repo, error) {
		return []Repo{{Name: "acme/mobile", BaseBranch: "develop", Provider: domain.GitProviderGitHub, ConfigRepo: repoName, ConfigBranch: "main"}}, nil
	}
	f.prov.open = []domain.OpenChangeRequest{{Number: 3, URL: "https://github.com/acme/mobile/pull/3", Title: "change 3", Branch: "feature/3", BaseBranch: "develop", HeadSHA: head(3)}}
	f.poll()
	if len(f.starter.started) != 1 || f.starter.started[0].Repo != "acme/mobile" || f.starter.started[0].BaseBranch != "develop" {
		t.Fatalf("started %+v, want the check of acme/mobile#3 on develop", f.starter.started)
	}
	if len(f.prov.configFrom) == 0 || f.prov.configFrom[0] != repoName {
		t.Errorf("the configuration was read from %v, want the primary %s", f.prov.configFrom, repoName)
	}
}

// A head that has a check, running or ended, is not checked again; the poll
// is idempotent.
func TestPollChecksAHeadOnce(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(7)), cr(8, head(8)))
	f.recordCheck(7, head(7), domain.PreviewCheckRunning)
	f.recordCheck(8, head(8), domain.PreviewCheckFailed)
	f.poll()
	if len(f.starter.started) != 0 || len(f.starter.canceled) != 0 {
		t.Errorf("started %v, canceled %v", f.started(), f.starter.canceled)
	}
}

// D151: a change request an issue's run opened is checked by the run's own
// preview gate, not twice; a fork, a draft and one for another branch than the
// base are left alone.
func TestPollLeavesOtherChangeRequestsAlone(t *testing.T) {
	fork, draft, stacked := cr(2, head(2)), cr(3, head(3)), cr(4, head(4))
	fork.Fork, draft.Draft, stacked.BaseBranch = true, true, "feature/6"
	f := newFixture(t, previewConfig, cr(1, head(1)), fork, draft, stacked, cr(5, ""), cr(6, head(6)))

	is, err := f.st.CreateProject(t.Context(), "acme/other", "oth")
	if err != nil {
		t.Fatal(err)
	}
	issue, err := f.st.CreateIssue(t.Context(), store.NewIssue{ProjectID: is.ID, Type: domain.IssueTask, Title: "x", Status: domain.IssueRunning, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.CreateRun(t.Context(), store.NewRun{IssueID: issue.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue-oth-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: issue.ID, RunID: run.ID, Repo: repoName, Number: 1,
		ProviderRef: cr(1, head(1)).URL, Branch: "agent/oth-1/x", HeadSHA: head(1)}); err != nil {
		t.Fatal(err)
	}
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{6}) {
		t.Errorf("started %v; want only #6", got)
	}
}

// D151: previewChecks: off checks nothing, and neither does a project with
// no preview stage; a bad configuration is the repo's to fix, logged once.
func TestPollRespectsTheProjectsSettings(t *testing.T) {
	for name, cfg := range map[string]string{
		"off":              "previewChecks: off\n" + previewConfig,
		"no stages":        "workflow: default-build\n",
		"no config":        "",
		"no preview stage": "stages: [{name: staging, driver: flux, url: http://stg}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, cfg, cr(7, head(7)))
			f.poll()
			if len(f.starter.started) != 0 || f.prov.listed != 0 {
				t.Errorf("started %v, listed %d times", f.started(), f.prov.listed)
			}
		})
	}
	t.Run("invalid", func(t *testing.T) {
		f := newFixture(t, "previewChecks: sometimes\n", cr(7, head(7)))
		f.poll()
		f.poll()
		if len(f.starter.started) != 0 || strings.Count(f.logs.String(), "preview checks skipped") != 1 {
			t.Errorf("started %v; log:\n%s", f.started(), f.logs)
		}
	})
}

// D151: with previewChecks: human the check is started too, and waits for a
// person in the workflow.
func TestPollStartsHumanChecks(t *testing.T) {
	f := newFixture(t, "previewChecks: human\n"+previewConfig, cr(1, head(1)), cr(2, head(2)), cr(3, head(3)))
	f.recordCheck(8, head(8), domain.PreviewCheckRunning)
	f.recordCheck(9, head(9), domain.PreviewCheckRunning)
	f.poll()
	if len(f.starter.started) != 3 || f.starter.started[0].Mode != config.PreviewChecksHuman {
		t.Errorf("started %v, mode %q", f.started(), f.starter.started[0].Mode)
	}
}

// A preview stage has room for a few previews: only so many automatic checks
// of a repository run at once, and the rest start as those end.
func TestPollLimitsRunningChecks(t *testing.T) {
	f := newFixture(t, previewConfig, cr(1, head(1)), cr(2, head(2)), cr(3, head(3)), cr(4, head(4)))
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("first poll started %v; want 2", got)
	}
	// The two checks run, and nothing more starts.
	f.recordCheck(1, head(1), domain.PreviewCheckRunning)
	f.recordCheck(2, head(2), domain.PreviewCheckWaiting) // waiting for a person holds no preview
	f.starter.started = nil
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{3}) {
		t.Errorf("second poll started %v; want one more, as one check does not run", got)
	}
	f.recordCheck(1, head(1), domain.PreviewCheckPassed)
	f.recordCheck(3, head(3), domain.PreviewCheckRunning)
	f.starter.started = nil
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{4}) {
		t.Errorf("third poll started %v; want #4 once #1 ended", got)
	}
}

// D151: a newer head supersedes the older check, which is canceled, and its
// preview removed by its workflow; the new head is checked.
func TestPollSupersedesAnOlderHead(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(70)))
	old := f.recordCheck(7, head(7), domain.PreviewCheckRunning)
	ended := f.recordCheck(7, head(6), domain.PreviewCheckFailed)
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{7}) || f.starter.started[0].HeadSHA != head(70) {
		t.Errorf("started %+v", f.starter.started)
	}
	if !slices.Equal(f.starter.canceled, []string{old.TemporalWorkflowID}) || slices.Contains(f.starter.canceled, ended.TemporalWorkflowID) {
		t.Errorf("canceled %v; want only the running check of the old head", f.starter.canceled)
	}
}

// A check of a change request that closed, merged or became another's has no
// use; one whose workflow is gone is ended, or it would count as running.
func TestPollCancelsChecksOfChangeRequestsNoLongerOpen(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(7)))
	closed := f.recordCheck(5, head(5), domain.PreviewCheckRunning)
	gone := f.recordCheck(6, head(6), domain.PreviewCheckWaiting)
	f.starter.notRunning[gone.TemporalWorkflowID] = true
	f.recordCheck(7, head(7), domain.PreviewCheckRunning)
	f.poll()
	if slices.Sort(f.starter.canceled); !slices.Equal(f.starter.canceled, []string{closed.TemporalWorkflowID, gone.TemporalWorkflowID}) {
		t.Errorf("canceled %v", f.starter.canceled)
	}
	if c, _ := f.st.GetPreviewCheck(t.Context(), gone.ID); c.Status != domain.PreviewCheckCanceled {
		t.Errorf("a check whose workflow is gone is %s", c.Status)
	}
	if c, _ := f.st.GetPreviewCheck(t.Context(), closed.ID); c.Status != domain.PreviewCheckRunning {
		t.Errorf("a canceled workflow records its own end; the check is %s", c.Status)
	}
}

// Turning the checks off cancels those still waiting in the inbox.
func TestPollCancelsChecksOnceTurnedOff(t *testing.T) {
	f := newFixture(t, "previewChecks: off\n"+previewConfig)
	waiting := f.recordCheck(5, head(5), domain.PreviewCheckWaiting)
	f.recordCheck(6, head(6), domain.PreviewCheckPassed)
	f.poll()
	if !slices.Equal(f.starter.canceled, []string{waiting.TemporalWorkflowID}) {
		t.Errorf("canceled %v", f.starter.canceled)
	}
}

// A provider without commit statuses is not polled, and one that says it
// cannot list is left alone.
func TestPollSkipsProvidersWithoutPreviewChecks(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(7)))
	f.p.ListRepos = func(context.Context) ([]Repo, error) {
		return []Repo{{Name: repoName, BaseBranch: "main", Provider: domain.GitProviderBitbucket}}, nil
	}
	f.poll()
	if f.prov.listed != 0 || len(f.starter.started) != 0 {
		t.Errorf("listed %d, started %v", f.prov.listed, f.started())
	}
	f.p.ListRepos = func(context.Context) ([]Repo, error) {
		return []Repo{{Name: repoName, BaseBranch: "main", Provider: domain.GitProviderGitHub}}, nil
	}
	f.prov.err = fmt.Errorf("list: %w", domain.ErrProviderUnsupported)
	f.poll()
	if len(f.starter.started) != 0 {
		t.Errorf("started %v", f.started())
	}
}

// A failure to list or to start is reported and the next pass tries again.
func TestPollReportsFailuresAndRetries(t *testing.T) {
	f := newFixture(t, previewConfig, cr(7, head(7)))
	f.starter.startErr = errors.New("temporal is down")
	if err := f.p.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "temporal is down") {
		t.Fatalf("Poll = %v", err)
	}
	f.starter.startErr = nil
	f.poll()
	if got := f.started(); !slices.Equal(got, []int{7}) {
		t.Errorf("started %v after the retry", got)
	}
	f.prov.err = errors.New("github: 502")
	if err := f.p.Poll(t.Context()); err == nil {
		t.Error("a failed listing was not reported")
	}
}

// fakeStatuses records the commit statuses the poller sets.
type fakeStatuses struct {
	set []string
	err error
}

func (s *fakeStatuses) SetCommitStatus(_ context.Context, repo, sha, statusContext string, state domain.CheckState, description, _ string) error {
	if s.err != nil {
		return s.err
	}
	s.set = append(s.set, fmt.Sprintf("%s %s %s %s %s", repo, sha, statusContext, state, description))
	return nil
}

func memberFixture(t *testing.T) (*fixture, *fakeStatuses) {
	t.Helper()
	f := newFixture(t, previewConfig)
	st := &fakeStatuses{}
	f.p.Statuses = st
	f.p.ListRepos = func(context.Context) ([]Repo, error) {
		return []Repo{{Name: "acme/mobile", BaseBranch: "develop", Provider: domain.GitProviderGitHub, ConfigRepo: repoName, ConfigBranch: "main", NotDeployed: true}}, nil
	}
	f.prov.open = []domain.OpenChangeRequest{{Number: 2, URL: "https://github.com/acme/mobile/pull/2", Title: "t", Branch: "feature/2", BaseBranch: "develop", HeadSHA: head(2)}}
	return f, st
}

// D181: a change request in a repository the preview stage does not deploy
// starts no check, and its frankie/preview status is success saying so, once
// per head.
func TestPollDoesNotPreviewARepositoryTheStageDoesNotDeploy(t *testing.T) {
	f, st := memberFixture(t)
	f.poll()
	f.poll()
	if len(f.starter.started) != 0 {
		t.Fatalf("started %v, want no check", f.started())
	}
	want := "acme/mobile " + head(2) + " frankie/preview success Not previewed: acme/mobile is not deployed by the preview stage of acme/app"
	if len(st.set) != 1 || st.set[0] != want {
		t.Errorf("statuses %q, want exactly %q", st.set, want)
	}
	f.prov.open[0].HeadSHA = head(3)
	f.poll()
	if len(st.set) != 2 {
		t.Errorf("a new head was not given the status: %q", st.set)
	}
}

// D181: a check an earlier version started of such a repository ends.
func TestPollEndsChecksOfARepositoryTheStageDoesNotDeploy(t *testing.T) {
	f, _ := memberFixture(t)
	c, err := f.st.UpsertPreviewCheck(t.Context(), store.NewPreviewCheck{Repo: "acme/mobile", Number: 2, ChangeRequestURL: "u", Title: "t",
		Branch: "feature/2", BaseBranch: "develop", HeadSHA: head(2), TemporalWorkflowID: activities.PreviewCheckWorkflowID("acme/mobile", 2, head(2))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.SetPreviewCheckStatus(t.Context(), c.ID, domain.PreviewCheckRunning, "", ""); err != nil {
		t.Fatal(err)
	}
	f.poll()
	if len(f.starter.started) != 0 || !slices.Equal(f.starter.canceled, []string{c.TemporalWorkflowID}) {
		t.Errorf("started %v, canceled %v", f.started(), f.starter.canceled)
	}
}

// D181: a failing status call is reported and tried again at the next poll.
func TestPollRetriesAFailedNotPreviewedStatus(t *testing.T) {
	f, st := memberFixture(t)
	st.err = errors.New("boom")
	if err := f.p.Poll(t.Context()); err == nil {
		t.Fatal("want the failure reported")
	}
	st.err = nil
	f.poll()
	if len(st.set) != 1 {
		t.Errorf("statuses %q", st.set)
	}
}
