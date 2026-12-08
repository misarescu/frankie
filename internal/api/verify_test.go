package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const verifyTestConfig = `
stages:
  - name: staging
    driver: flux
    url: https://stg.example.com
  - name: production
    driver: flux
    url: https://example.com
verify:
  targets:
    - name: staging
      schedule: "0 3 * * *"
      afterRelease: true
      budgetUSD: 5
    - name: prod-smoke
      stage: production
      onDemand: false
      schedule: "*/30 * * * *"
`

const verifyTestReport = `{"journeys":[{"feature":"search","journey":"find a book","status":"failed","notes":"no results"}],
"findings":[{"fingerprint":"search-empty","title":"Search finds nothing","feature":"search","journey":"find a book","steps":["open /","type dune"],
"expected":"Dune","actual":"nothing","evidence":[],"severity":"high"}],"uncovered":[],"summary":"search is broken"}`

// verifyEnv serves the API over a fake git host holding the project wdg's
// config and feature map.
func verifyEnv(t *testing.T, files map[string]string) (*store.Store, string, domain.Project) {
	t.Helper()
	repo := &editorRepo{files: files}
	st, srv, _, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) {
		s.Editor = &configedit.Editor{Repo: repo, Issues: s.Store, Models: func(context.Context) (configedit.Models, error) { return configedit.Models{}, nil }}
	})
	return st, srv.URL, queueProject(t, st)
}

func finishedVerifyRun(t *testing.T, st *store.Store, p domain.Project, target string, status domain.VerifyRunStatus, report string) store.VerifyRun {
	t.Helper()
	v, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: target, Trigger: domain.VerifyTriggerSchedule, BudgetUSD: 5,
		TemporalWorkflowID: "verify/" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartVerifyRun(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	fin := store.FinishVerifyRun{ID: v.ID, Status: status, Summary: "done"}
	if report != "" {
		fin.Report = json.RawMessage(report)
	}
	if v, err = st.FinishVerifyRun(t.Context(), fin); err != nil {
		t.Fatal(err)
	}
	return v
}

// M20, D252: the Verify page reads the targets from the base branch head, adds
// the latest run of each and the feature map's state; a viewer may read it.
func TestGetVerifyOverview(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{
		".factory/config.yaml":                 verifyTestConfig,
		".factory/verify/README.md":            "# map",
		".factory/verify/features/search.md":   "search",
		".factory/verify/features/shelves.md":  "shelves",
		".factory/verify/features/nested/x.md": "not a feature",
		"README.md":                            "x",
	})
	v := finishedVerifyRun(t, st, p, "staging", domain.VerifyFailed, verifyTestReport)
	_, viewer := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)

	code, body := flagsDo(t, http.MethodGet, url+"/api/projects/wdg/verify", viewer, "")
	if code != http.StatusOK {
		t.Fatalf("GET verify = %d %s", code, body)
	}
	var got verifyOverviewJSON
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Configured || got.Error != "" || got.MaintainSchedule != "0 6 * * 1" {
		t.Errorf("overview = %+v", got)
	}
	if want := (verifyMapJSON{Present: true, ReadmePath: ".factory/verify/README.md", Features: 2, BaseSHA: editorBaseSHA}); got.Map != want {
		t.Errorf("map = %+v, want %+v", got.Map, want)
	}
	if len(got.Targets) != 2 {
		t.Fatalf("targets = %+v", got.Targets)
	}
	stg := got.Targets[0]
	if stg.Name != "staging" || stg.Stage != "staging" || stg.URL != "https://stg.example.com" || stg.Schedule != "0 3 * * *" || !stg.AfterRelease || !stg.OnDemand || stg.BudgetUSD != 5 {
		t.Errorf("staging = %+v", stg)
	}
	if stg.NextRunAt == nil || !stg.NextRunAt.After(time.Now()) || stg.NextRunAt.Hour() != 3 {
		t.Errorf("next run = %v, want a future 03:00 UTC", stg.NextRunAt)
	}
	if stg.Latest == nil || stg.Latest.ID != v.ID || stg.Latest.Status != "failed" || stg.Latest.Findings != 1 || stg.Latest.Project != "wdg" {
		t.Errorf("latest = %+v", stg.Latest)
	}
	smoke := got.Targets[1]
	if smoke.Name != "prod-smoke" || smoke.Stage != "production" || smoke.OnDemand || smoke.Latest != nil || smoke.BudgetUSD != 3 || smoke.NextRunAt == nil {
		t.Errorf("prod-smoke = %+v", smoke)
	}

	if code, _ := flagsDo(t, http.MethodGet, url+"/api/projects/nope/verify", viewer, ""); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("unknown project = %d", code)
	}
}

// M20, D252: with no verify configuration and no map the page still answers,
// saying so; a repository that cannot be read shows as an error, not a 5xx.
func TestGetVerifyOverviewWithoutConfig(t *testing.T) {
	_, url, _ := verifyEnv(t, map[string]string{"README.md": "x"})
	var got verifyOverviewJSON
	if code := getJSON(t, url+"/api/projects/wdg/verify", &got); code != http.StatusOK {
		t.Fatalf("GET verify = %d", code)
	}
	if got.Configured || got.Map.Present || got.Targets == nil || len(got.Targets) != 0 || got.Error != "" {
		t.Errorf("unconfigured = %+v", got)
	}

	_, srv, _, _ := testServer(t) // no git router
	var noGit verifyOverviewJSON
	if code := getJSON(t, srv.URL+"/api/projects/gc/verify", &noGit); code != http.StatusOK || noGit.Error == "" || noGit.Configured {
		t.Errorf("no git host = %d %+v; want 200 with an error shown", code, noGit)
	}

	bad := map[string]string{".factory/config.yaml": "verify:\n  tragets: []\n"}
	_, badURL, _ := verifyEnv(t, bad)
	var invalid verifyOverviewJSON
	if code := getJSON(t, badURL+"/api/projects/wdg/verify", &invalid); code != http.StatusOK || invalid.Error == "" {
		t.Errorf("invalid config = %d %+v; want 200 with an error shown", code, invalid)
	}
}

// M20, D252: the runs list is newest first, filtered by target and capped.
func TestListVerifyRuns(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{})
	first := finishedVerifyRun(t, st, p, "staging", domain.VerifyPassed, "")
	second := finishedVerifyRun(t, st, p, "prod-smoke", domain.VerifyFailed, verifyTestReport)
	third := finishedVerifyRun(t, st, p, "staging", domain.VerifyInconclusive, "")

	var all []verifyRunJSON
	if code := getJSON(t, url+"/api/projects/wdg/verify/runs", &all); code != http.StatusOK || len(all) != 3 {
		t.Fatalf("GET runs = %d, %d rows", code, len(all))
	}
	if all[0].ID != third.ID || all[1].ID != second.ID || all[2].ID != first.ID {
		t.Errorf("order = %v %v %v", all[0].ID, all[1].ID, all[2].ID)
	}
	if all[1].Findings != 1 || all[1].Trigger != "schedule" || all[1].BudgetUSD != 5 || all[1].FinishedAt == nil {
		t.Errorf("failed run = %+v", all[1])
	}
	var staging []verifyRunJSON
	if code := getJSON(t, url+"/api/projects/wdg/verify/runs?target=staging&limit=1", &staging); code != http.StatusOK || len(staging) != 1 || staging[0].ID != third.ID {
		t.Errorf("target staging, limit 1 = %d %+v", code, staging)
	}
	if code := getJSON(t, url+"/api/projects/wdg/verify/runs?limit=0", nil); code != http.StatusBadRequest {
		t.Errorf("limit 0 = %d, want 400", code)
	}
	if code := getJSON(t, url+"/api/projects/wdg/verify/runs?limit=201", nil); code != http.StatusBadRequest {
		t.Errorf("limit 201 = %d, want 400", code)
	}
}

// M20, D252: one run with its report, what it did with each finding, its
// evidence and its agent run; only the project's people may read it.
func TestGetVerifyRun(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{})
	rel := mustAPIRelease(t, st, p)
	v, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel.ID,
		BudgetUSD: 3, MapSHA: "abc", TemporalWorkflowID: "verify/x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartVerifyRun(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreateRun(t.Context(), store.NewRun{VerifyRunID: v.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "verify", TemporalWorkflowID: "verify/run"})
	if err != nil {
		t.Fatal(err)
	}
	shot, err := st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "verify/x/1.png", Kind: domain.EvidenceScreenshot,
		ContentType: "image/png", SizeBytes: 2048, Caption: "empty results"})
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueBug, Title: "Search finds nothing", Status: domain.IssueDraft, CreatedBy: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddVerifyFinding(t.Context(), store.NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "search-empty", Title: "Search finds nothing",
		Action: domain.FindingOpened, IssueID: is.ID, IssueRef: "https://github.com/acme/widgets/issues/9"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordVerifyChanges(t.Context(), []store.NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: is.ID,
		Status: domain.ChangeFailed, Notes: "still broken", Steps: []string{"open /", "search dune"}, EvidenceIDs: []uuid.UUID{shot.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishVerifyRun(t.Context(), store.FinishVerifyRun{ID: v.ID, Status: domain.VerifyFailed, Summary: "search is broken", Report: json.RawMessage(verifyTestReport)}); err != nil {
		t.Fatal(err)
	}

	var got verifyRunDetailJSON
	if code := getJSON(t, url+"/api/verify-runs/"+v.ID.String(), &got); code != http.StatusOK {
		t.Fatalf("GET verify run = %d", code)
	}
	if got.ID != v.ID || got.Project != "wdg" || got.Status != "failed" || got.Trigger != "release" || got.MapSHA != "abc" || got.Summary != "search is broken" {
		t.Errorf("run = %+v", got.verifyRunJSON)
	}
	if got.Release == nil || got.Release.ID != rel.ID || got.Release.SHA != rel.SHA {
		t.Errorf("release = %+v", got.Release)
	}
	if got.RunID == nil || *got.RunID != agent.ID {
		t.Errorf("agent run = %v, want %v", got.RunID, agent.ID)
	}
	if len(got.Findings) != 1 || got.Findings[0].Action != "opened" || got.Findings[0].IssueKey != is.Key || got.Findings[0].IssueRef != "https://github.com/acme/widgets/issues/9" {
		t.Errorf("findings = %+v", got.Findings)
	}
	if len(got.Files) != 1 || got.Files[0].ID != shot.ID || got.Files[0].URL != "/api/verify/evidence/"+shot.ID.String() || got.Files[0].Caption != "empty results" || got.Files[0].SizeBytes != 2048 {
		t.Errorf("evidence = %+v", got.Files)
	}
	// D286: the run carries each release issue it proved, with its status,
	// notes, steps and evidence.
	if len(got.Changes) != 1 || got.Changes[0].Issue != is.Key || got.Changes[0].Status != "failed" || got.Changes[0].Notes != "still broken" ||
		!slices.Equal(got.Changes[0].Steps, []string{"open /", "search dune"}) ||
		!slices.Equal(got.Changes[0].Evidence, []proofEvidenceJSON{{ID: shot.ID, Caption: "empty results", Kind: "screenshot"}}) {
		t.Errorf("changes = %+v", got.Changes)
	}
	var report domain.VerifyReport
	if err := json.Unmarshal(got.Report, &report); err != nil || len(report.Journeys) != 1 || report.Findings[0].Fingerprint != "search-empty" {
		t.Errorf("report = %s, %v", got.Report, err)
	}

	// The counts of the list are the lengths of the detail's rows.
	var list []verifyRunJSON
	if code := getJSON(t, url+"/api/projects/wdg/verify/runs", &list); code != http.StatusOK || len(list) != 1 || list[0].Findings != 1 || list[0].Evidence != 1 {
		t.Errorf("list = %d %+v", code, list)
	}

	if code := getJSON(t, url+"/api/verify-runs/"+uuid.NewString(), nil); code != http.StatusNotFound {
		t.Errorf("unknown run = %d, want 404", code)
	}
	if code := getJSON(t, url+"/api/verify-runs/not-an-id", nil); code != http.StatusBadRequest {
		t.Errorf("bad id = %d, want 400", code)
	}

	// A person outside the project does not see its runs.
	_, stranger := createUserWithToken(t, st, "stranger", "stranger password 1", "")
	if code, _ := flagsDo(t, http.MethodGet, url+"/api/verify-runs/"+v.ID.String(), stranger, ""); code != http.StatusForbidden {
		t.Errorf("a person outside the project = %d, want 403", code)
	}
}

func mustDeployment(t *testing.T, st *store.Store, rel domain.Release, stage string) domain.Deployment {
	t.Helper()
	deps, err := st.ListDeployments(t.Context(), rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range deps {
		if d.Stage == stage {
			return d
		}
	}
	t.Fatalf("release %s has no deployment to %s", rel.ID, stage)
	return domain.Deployment{}
}

func mustAPIRelease(t *testing.T, st *store.Store, p domain.Project) domain.Release {
	t.Helper()
	rel, _, err := st.CreateRelease(t.Context(), store.NewRelease{ProjectID: p.ID, Repo: "acme/widgets", SHA: "0123456789abcdef0123456789abcdef01234567"})
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// M20, D252, D281: a release gate carries its release, the release's stages
// before it with their verifications, the Verify target of the stage before
// it and the Verify run that release started there, or else the target's
// latest finished run, or no run when none finished yet.
func TestApprovalsCarryTheStagingVerify(t *testing.T) {
	st, url, p := verifyEnv(t, map[string]string{".factory/config.yaml": verifyTestConfig})
	rel := mustAPIRelease(t, st, p)
	run, err := st.CreateRun(t.Context(), store.NewRun{ReleaseID: rel.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "release/" + rel.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	openGate := func(stage string) {
		t.Helper()
		step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: stage, Attempt: 1, Kind: domain.StepGate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenApproval(t.Context(), store.NewApproval{StepRunID: step.ID, Reason: "Release before " + stage, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	openGate("production")
	approvals := func() []approvalJSON {
		t.Helper()
		var list []approvalJSON
		if code := getJSON(t, url+"/api/approvals", &list); code != http.StatusOK {
			t.Fatalf("GET approvals = %d", code)
		}
		return list
	}

	list := approvals()
	if len(list) != 1 || list[0].VerifyTarget != "staging" || list[0].Verify != nil {
		t.Fatalf("before any run: %+v; want the staging target and no run", list)
	}

	// A run still going is not a result; the latest finished one is.
	passed := finishedVerifyRun(t, st, p, "staging", domain.VerifyPassed, "")
	if _, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, BudgetUSD: 3, TemporalWorkflowID: "verify/q"}); err != nil {
		t.Fatal(err)
	}
	list = approvals()
	if len(list) != 1 || list[0].Verify == nil || list[0].Verify.ID != passed.ID || list[0].Verify.Status != "passed" || list[0].Verify.Project != "wdg" {
		t.Fatalf("with a passed run and a queued one: %+v", list)
	}
	// D281: the gate names its own release, and a run from before its release
	// reached staging did not test it.
	if r := list[0].Release; r == nil || r.ID != rel.ID || r.SHA != rel.SHA || list[0].Verify.Release != nil || list[0].VerifyOnRelease || len(list[0].ReleaseStages) != 0 {
		t.Fatalf("gate release = %+v, stages = %+v, run = %+v, on release = %v; want the gate's release, no stage yet and a run not on it",
			r, list[0].ReleaseStages, list[0].Verify, list[0].VerifyOnRelease)
	}

	// D281: a scheduled run after the release was deployed to staging tested
	// it, until another release starts deploying there.
	deployStaging := func(r domain.Release, finish bool) {
		t.Helper()
		d, err := st.CreateDeployment(t.Context(), store.NewDeployment{ReleaseID: r.ID, Stage: "staging", Driver: "flux", Repo: r.Repo})
		if err != nil {
			t.Fatal(err)
		}
		if d, err = st.TransitionDeployment(t.Context(), d.ID, domain.ReleasePending, domain.ReleaseInProgress, ""); err != nil {
			t.Fatal(err)
		}
		if finish {
			if _, err = st.TransitionDeployment(t.Context(), d.ID, domain.ReleaseInProgress, domain.ReleaseSucceeded, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	shown := func(want uuid.UUID, onRelease bool, why string) approvalJSON {
		t.Helper()
		list := approvals()
		if len(list) != 1 || list[0].Verify == nil || list[0].Verify.ID != want || list[0].VerifyOnRelease != onRelease {
			t.Fatalf("%s: %+v; want run %s, on release %v", why, list, want, onRelease)
		}
		return list[0]
	}
	deployStaging(rel, true)
	// D281: the gate lists the release's stages before it with how their
	// verification ended.
	if _, err := st.SetDeploymentVerification(t.Context(), mustDeployment(t, st, rel, "staging").ID, domain.Verification{Passed: true, Summary: "12 of 12 passed"}); err != nil {
		t.Fatal(err)
	}
	if a := shown(passed.ID, false, "a run from before the deployment"); len(a.ReleaseStages) != 1 || a.ReleaseStages[0].Stage != "staging" ||
		a.ReleaseStages[0].Status != "succeeded" || a.ReleaseStages[0].Verification == nil || !a.ReleaseStages[0].Verification.Passed {
		t.Fatalf("release stages = %+v; want staging, succeeded and passed", a.ReleaseStages)
	}
	after := finishedVerifyRun(t, st, p, "staging", domain.VerifyPassed, "")
	shown(after.ID, true, "a scheduled run after the deployment")
	next, _, err := st.CreateRelease(t.Context(), store.NewRelease{ProjectID: p.ID, Repo: "acme/widgets", SHA: "fedcba9876543210fedcba9876543210fedcba98"})
	if err != nil || next.ID == rel.ID {
		t.Fatalf("CreateRelease(next) = %+v, %v", next, err)
	}
	deployStaging(next, false)
	later := finishedVerifyRun(t, st, p, "staging", domain.VerifyFailed, "")
	shown(later.ID, false, "a run after the next release started on staging")

	// D281: once the gate's own release started a run on the target, that run
	// is shown while it is still going, and another release's newer run is
	// not.
	own, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel.ID,
		BudgetUSD: 3, TemporalWorkflowID: "verify/own"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: next.ID,
		BudgetUSD: 3, TemporalWorkflowID: "verify/next"}); err != nil {
		t.Fatal(err)
	}
	if a := shown(own.ID, true, "the release's own run, queued"); a.Verify.Status != "queued" || a.Verify.Release == nil || a.Verify.Release.ID != rel.ID {
		t.Fatalf("own run = %+v", a.Verify)
	}

	// The gate of the first stage has no stage before it, and the issue's
	// gates carry no Verify.
	other, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueRunning, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	issueRun, err := st.CreateRun(t.Context(), store.NewRun{IssueID: other.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue/x"})
	if err != nil {
		t.Fatal(err)
	}
	step := pendingGate(t, st, issueRun)
	for _, a := range approvals() {
		if a.StepRunID == step.ID && (a.Verify != nil || a.VerifyTarget != "" || a.Release != nil || a.ReleaseStages != nil) {
			t.Errorf("an issue's gate carries Verify: %+v", a)
		}
	}
}

// D281: a Verify run that the gate's release did not start tested it when the
// stage served the release's commit of the repository when the run was
// created. Found by an adversarial review of the first cut, which compared
// release IDs and times: in a project of several repositories, one
// repository's release deploys another's stage beside that repository's own
// release.
func TestGateVerifyFollowsTheServedCommit_D281(t *testing.T) {
	const widgets, other = "acme/widgets", "acme/other"
	newer := "2222222222222222222222222222222222222222"
	tests := map[string]struct {
		// act runs after rel's own staging deployment started: it ends that
		// deployment or not, and deploys other releases to staging.
		act  func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment)
		want bool
	}{
		"another release deploys a newer build while rel's verification runs": {
			act: func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment) {
				next := releaseWith(t, st, p, other, map[string]string{widgets: newer})
				startStaging(t, st, next, widgets)
				endStaging(t, st, mine, domain.ReleaseSucceeded)
			},
			want: false,
		},
		"another release redeploys rel's own commit": {
			act: func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment) {
				endStaging(t, st, mine, domain.ReleaseSucceeded)
				next := releaseWith(t, st, p, other, map[string]string{widgets: rel.SHA})
				endStaging(t, st, startStaging(t, st, next, widgets), domain.ReleaseSucceeded)
			},
			want: true,
		},
		"another release's deployment rolled back to rel's build": {
			act: func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment) {
				endStaging(t, st, mine, domain.ReleaseSucceeded)
				next := releaseWith(t, st, p, widgets, nil)
				endStaging(t, st, startStaging(t, st, next, widgets), domain.ReleaseRolledBack)
			},
			want: true,
		},
		"another release's deployment failed without a rollback": {
			act: func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment) {
				endStaging(t, st, mine, domain.ReleaseSucceeded)
				next := releaseWith(t, st, p, widgets, nil)
				endStaging(t, st, startStaging(t, st, next, widgets), domain.ReleaseFailed)
			},
			want: false,
		},
		"rel's own deployment is still verifying": {
			act:  func(t *testing.T, st *store.Store, p domain.Project, rel domain.Release, mine domain.Deployment) {},
			want: false,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			st, url, p := verifyEnv(t, map[string]string{".factory/config.yaml": verifyTestConfig})
			rel := mustAPIRelease(t, st, p)
			run, err := st.CreateRun(t.Context(), store.NewRun{ReleaseID: rel.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "release/" + rel.ID.String()})
			if err != nil {
				t.Fatal(err)
			}
			step, err := st.CreateStepRun(t.Context(), store.NewStepRun{RunID: run.ID, StepID: "production", Attempt: 1, Kind: domain.StepGate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.OpenApproval(t.Context(), store.NewApproval{StepRunID: step.ID, Reason: "Release before production", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			tc.act(t, st, p, rel, startStaging(t, st, rel, widgets))
			scheduled := finishedVerifyRun(t, st, p, "staging", domain.VerifyFailed, "")

			var list []approvalJSON
			if code := getJSON(t, url+"/api/approvals", &list); code != http.StatusOK || len(list) != 1 || list[0].Verify == nil || list[0].Verify.ID != scheduled.ID {
				t.Fatalf("GET approvals = %d %+v; want the scheduled run", code, list)
			}
			if list[0].VerifyOnRelease != tc.want {
				t.Errorf("verify_on_release = %v, want %v", list[0].VerifyOnRelease, tc.want)
			}
		})
	}
}

// releaseWith creates a release of the project whose primary is repo, with a
// fresh commit of it and the given commits of other repositories.
func releaseWith(t *testing.T, st *store.Store, p domain.Project, repo string, others map[string]string) domain.Release {
	t.Helper()
	sha := strings.ReplaceAll(uuid.NewString(), "-", "")[:32] + "00000000"
	commits := []domain.ReleaseCommit{{Repo: repo, SHA: sha}}
	for r, s := range others {
		commits = append(commits, domain.ReleaseCommit{Repo: r, SHA: s})
	}
	rel, _, err := st.CreateRelease(t.Context(), store.NewRelease{ProjectID: p.ID, Repo: repo, SHA: sha, Commits: commits})
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func startStaging(t *testing.T, st *store.Store, rel domain.Release, repo string) domain.Deployment {
	t.Helper()
	d, err := st.CreateDeployment(t.Context(), store.NewDeployment{ReleaseID: rel.ID, Stage: "staging", Driver: "flux", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if d, err = st.TransitionDeployment(t.Context(), d.ID, domain.ReleasePending, domain.ReleaseInProgress, ""); err != nil {
		t.Fatal(err)
	}
	return d
}

func endStaging(t *testing.T, st *store.Store, d domain.Deployment, to domain.ReleaseStatus) {
	t.Helper()
	if _, err := st.TransitionDeployment(t.Context(), d.ID, domain.ReleaseInProgress, to, ""); err != nil {
		t.Fatal(err)
	}
}

// D281: the commit a stage served at a time comes from its newest deployment
// that had ended by then, skipping rollbacks; anything still going or failed
// leaves it unknown.
func TestServedCommit_D281(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	ended := func(d time.Duration) *time.Time { v := at.Add(-d); return &v }
	dep := func(status domain.ReleaseStatus, finished *time.Time, sha string) store.StageDeployment {
		return store.StageDeployment{Status: status, FinishedAt: finished, SHA: sha}
	}
	tests := map[string]struct {
		history   []store.StageDeployment
		sha       string
		wantKnown bool
	}{
		"nothing deployed":           {nil, "", false},
		"the newest succeeded":       {[]store.StageDeployment{dep(domain.ReleaseSucceeded, ended(time.Minute), "b"), dep(domain.ReleaseSucceeded, ended(time.Hour), "a")}, "b", true},
		"a rollback leaves the last": {[]store.StageDeployment{dep(domain.ReleaseRolledBack, ended(time.Minute), "b"), dep(domain.ReleaseSucceeded, ended(time.Hour), "a")}, "a", true},
		"still deploying":            {[]store.StageDeployment{dep(domain.ReleaseInProgress, nil, "b"), dep(domain.ReleaseSucceeded, ended(time.Hour), "a")}, "", false},
		"ended after the time":       {[]store.StageDeployment{dep(domain.ReleaseSucceeded, ended(-time.Minute), "b")}, "", false},
		"failed without a rollback":  {[]store.StageDeployment{dep(domain.ReleaseFailed, ended(time.Minute), "b"), dep(domain.ReleaseSucceeded, ended(time.Hour), "a")}, "", false},
		"only rollbacks":             {[]store.StageDeployment{dep(domain.ReleaseRolledBack, ended(time.Minute), "b")}, "", false},
		"no commit recorded":         {[]store.StageDeployment{dep(domain.ReleaseSucceeded, ended(time.Minute), "")}, "", false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			sha, known := servedCommit(tc.history, at)
			if sha != tc.sha || known != tc.wantKnown {
				t.Errorf("servedCommit = %q, %v; want %q, %v", sha, known, tc.sha, tc.wantKnown)
			}
		})
	}
}
