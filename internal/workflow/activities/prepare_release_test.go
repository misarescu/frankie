package activities

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
	"github.com/misarescu/frankie/internal/store"
)

const (
	relSHA   = "cccccccccccccccccccccccccccccccccccccccc"
	relRepo  = "misarescu/Goodreads-Clone"
	stagesOK = `
e2e: {command: mise run e2e}
stages:
  - name: staging
    driver: flux
    config: {path: apps/goodreads/staging}
    url: https://goodreads-stg.example.ts.net
    verify: e2e-suite
  - name: production
    driver: plain
    readyTimeout: 20m
`
)

// releaseFixture is a project with one issue merged as relSHA, its
// configuration at relSHA, and fake release drivers: flux (rollback, health)
// and plain (no capabilities).
type releaseFixture struct {
	a       *Activities
	issue   domain.Issue
	flux    *driverstest.Fake
	plain   *driverstest.Fake
	flagd   *driverstest.Fake
	verdict Verification
	asked   []VerifyRequest
}

func (f *releaseFixture) Verify(_ context.Context, req VerifyRequest) (Verification, error) {
	f.asked = append(f.asked, req)
	return f.verdict, nil
}

func newReleaseFixture(t *testing.T, cfg string) *releaseFixture {
	t.Helper()
	st, in := readyIssue(t)
	f := &releaseFixture{
		flux:    &driverstest.Fake{DriverName: "flux", Caps: drivers.Capabilities{Rollback: true, Health: true}},
		plain:   &driverstest.Fake{DriverName: "plain"},
		flagd:   &driverstest.Fake{DriverName: "flagd", Caps: drivers.Capabilities{Rollback: true, Progressive: true, Health: true}},
		verdict: Verification{Passed: true, Summary: "12 tests passed"},
	}
	reg, err := drivers.NewRegistry(f.flux, f.plain, f.flagd)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	if cfg != "" {
		files[relSHA+":"+config.ProjectConfigPath] = cfg
	}
	f.a = &Activities{Store: st, GitHub: fakeRepo(t, files), Drivers: reg, Verifier: f, Log: quietLog(),
		Release: ReleaseConfig{StageTimeout: 200 * time.Millisecond, PollInterval: 10 * time.Millisecond}}
	f.issue = mergeIssue(t, st, uuid.MustParse(in.IssueID), relSHA)
	return f
}

// mergeIssue records the issue's change request merged as sha.
func mergeIssue(t *testing.T, st *store.Store, issueID uuid.UUID, sha string) domain.Issue {
	return mergeIssueNo(t, st, issueID, sha, 0)
}

// mergeIssueNo is mergeIssue with the change request number 7+n, for a release of several issues.
func mergeIssueNo(t *testing.T, st *store.Store, issueID uuid.UUID, sha string, n int) domain.Issue {
	t.Helper()
	return mergeIssueIn(t, st, issueID, relRepo, sha, n)
}

// mergeIssueIn is mergeIssueNo for a change request in repo.
func mergeIssueIn(t *testing.T, st *store.Store, issueID uuid.UUID, repo, sha string, n int) domain.Issue {
	t.Helper()
	ctx := t.Context()
	for _, to := range []domain.IssueStatus{domain.IssueRunning, domain.IssueAwaitingHuman} {
		is, err := st.GetIssue(ctx, issueID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.TransitionIssue(ctx, issueID, is.Status, to); err != nil {
			t.Fatal(err)
		}
	}
	run, err := st.CreateRun(ctx, store.NewRun{IssueID: issueID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "wf-" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	cr, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: issueID, RunID: run.ID, Repo: repo, Number: 7 + n,
		ProviderRef: "https://github.com/" + repo + "/pull/" + strconv.Itoa(7+n), Branch: "agent/gc-1/x" + strings.Repeat("y", n), HeadSHA: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.RecordChangeRequestMerged(ctx, cr.ID, sha)
	if err != nil || is.Status != domain.IssueMerged {
		t.Fatalf("merge: %s, %v", is.Status, err)
	}
	return is
}

// deployCalls are a fake's calls other than the config checks preparing makes.
func deployCalls(fake *driverstest.Fake) []driverstest.Call {
	var out []driverstest.Call
	for _, c := range fake.Calls() {
		if c.Op != driverstest.OpValidate {
			out = append(out, c)
		}
	}
	return out
}

func (f *releaseFixture) prepare(t *testing.T) ReleasePlan {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.PrepareRelease, PrepareReleaseRequest{Repo: relRepo, SHA: relSHA})
	if err != nil {
		t.Fatalf("PrepareRelease: %v", err)
	}
	var plan ReleasePlan
	_ = v.Get(&plan)
	return plan
}

func (f *releaseFixture) release(t *testing.T, id string) domain.Release {
	t.Helper()
	rel, err := f.a.Store.GetRelease(t.Context(), uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// M7, D114: a release is prepared from the stages at its commit.
func TestPrepareRelease(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	plan := f.prepare(t)
	if plan.Skip != "" || plan.Failed != "" || plan.Status != domain.ReleaseInProgress {
		t.Fatalf("plan = %+v, want a started release", plan)
	}
	want := []ReleaseStage{
		{Name: "staging", Driver: "flux", Config: json.RawMessage(`{"path":"apps/goodreads/staging"}`), URL: "https://goodreads-stg.example.ts.net", Verify: "e2e-suite", Rollback: true},
		{Name: "production", Driver: "plain", Config: json.RawMessage(`{}`), ReadyTimeout: 20 * time.Minute},
	}
	if len(plan.Stages) != 2 {
		t.Fatalf("stages = %+v", plan.Stages)
	}
	for i, s := range plan.Stages {
		w := want[i]
		if s.Name != w.Name || s.Driver != w.Driver || string(s.Config) != string(w.Config) || s.URL != w.URL || s.Verify != w.Verify || s.Rollback != w.Rollback || s.ReadyTimeout != w.ReadyTimeout {
			t.Errorf("stage %d = %+v (config %s), want %+v", i, s, s.Config, w)
		}
	}
	if !slices.Equal(plan.Issues, []string{f.issue.Key}) {
		t.Errorf("issues = %v, want %s", plan.Issues, f.issue.Key)
	}
	rel := f.release(t, plan.ReleaseID)
	if rel.Status != domain.ReleaseInProgress || rel.SHA != relSHA || rel.Repo != relRepo {
		t.Errorf("release = %+v", rel)
	}
	// A retry resumes the same release.
	if again := f.prepare(t); again.ReleaseID != plan.ReleaseID || len(again.Stages) != 2 || again.Skip != "" {
		t.Errorf("retry = %+v, want the same release", again)
	}
	// Once it ended, the commit is not released again.
	if _, err := f.a.Store.TransitionRelease(t.Context(), rel.ID, domain.ReleaseInProgress, domain.ReleaseSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if again := f.prepare(t); !strings.Contains(again.Skip, "already succeeded") || len(again.Stages) != 0 {
		t.Errorf("after success = %+v, want skipped", again)
	}
}

func TestPrepareReleaseSkips(t *testing.T) {
	tests := []struct{ name, cfg, want string }{
		{"no configuration", "", "no .factory/config.yaml"},
		{"no stages", "workflow: default-build\n", "no release stages"},
		{"only a preview", "stages: [{name: pr, driver: flux-preview}]", "no release stages"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t, tt.cfg)
			if tt.name == "only a preview" {
				reg, _ := drivers.NewRegistry(&driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Preview: true, Health: true}})
				f.a.Drivers = reg
			}
			plan := f.prepare(t)
			if !strings.Contains(plan.Skip, tt.want) || plan.ReleaseID != "" {
				t.Errorf("plan = %+v, want skipped: %s", plan, tt.want)
			}
			if rels, _ := f.a.Store.ListReleases(t.Context(), mustProjectID(t, f.a.Store), 5); len(rels) != 0 {
				t.Errorf("releases = %+v, want none", rels)
			}
		})
	}
	f := newReleaseFixture(t, stagesOK)
	v, err := activityEnv(f.a).ExecuteActivity(f.a.PrepareRelease, PrepareReleaseRequest{Repo: "misarescu/unknown", SHA: relSHA})
	var plan ReleasePlan
	if err != nil || v.Get(&plan) != nil || !strings.Contains(plan.Skip, "not a project") {
		t.Errorf("unknown repo = %+v, %v", plan, err)
	}
}

// Stages that cannot be used fail the release, with the reason, before any stage.
func TestPrepareReleaseFailsInvalidStages(t *testing.T) {
	tests := []struct{ name, cfg, want string }{
		{"unknown driver", "stages: [{name: staging, driver: argocd}]", `unknown release driver "argocd"`},
		{"rollback impossible", "stages: [{name: staging, driver: plain, rollback: true}]", "cannot roll back"},
		{"does not parse", "stages: [{name: Staging, driver: flux}]", `name "Staging"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t, tt.cfg)
			plan := f.prepare(t)
			if !strings.Contains(plan.Failed, tt.want) || plan.Status != domain.ReleaseFailed || len(plan.Stages) != 0 {
				t.Fatalf("plan = %+v, want failed: %s", plan, tt.want)
			}
			rel := f.release(t, plan.ReleaseID)
			if rel.Status != domain.ReleaseFailed || !strings.Contains(rel.Reason, tt.want) {
				t.Errorf("release = %s %q", rel.Status, rel.Reason)
			}
			if is, _ := f.a.Store.GetIssue(t.Context(), f.issue.ID); is.Status != domain.IssueMerged {
				t.Errorf("issue = %s, want merged", is.Status)
			}
			if again := f.prepare(t); !strings.Contains(again.Skip, "already failed") {
				t.Errorf("retry = %+v, want skipped", again)
			}
		})
	}

	f := newReleaseFixture(t, stagesOK)
	f.a.Verifier = nil
	if plan := f.prepare(t); !strings.Contains(plan.Failed, "verify e2e-suite is not available") {
		t.Errorf("without a verifier = %+v", plan)
	}
}

// M8, D139: a stage's human gate goes into the plan; the release workflow asks
// a person before that stage.
func TestPrepareReleaseCarriesAHumanGate(t *testing.T) {
	f := newReleaseFixture(t, "stages: [{name: staging, driver: flux}, {name: production, driver: flux, gate: human}]")
	plan := f.prepare(t)
	if plan.Failed != "" || len(plan.Stages) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Stages[0].Gate != "" || plan.Stages[1].Gate != config.GateHuman {
		t.Errorf("gates = %q, %q; want none, human", plan.Stages[0].Gate, plan.Stages[1].Gate)
	}
}

// putFlag makes the release's issue ship behind the flag (D159).
func (f *releaseFixture) putFlag(t *testing.T, key string) {
	t.Helper()
	if _, err := f.a.Store.Pool().Exec(t.Context(), `UPDATE issues SET flag_name = $1 WHERE id = $2`, key, f.issue.ID); err != nil {
		t.Fatal(err)
	}
}

const rolloutStagesYAML = `
flags: {enabled: true}
stages:
  - name: staging
    driver: flux
  - name: rollout
    driver: flagd
    steps:
      - {name: internal}
      - {name: test-pool, gate: none}
      - {name: percentage, percentage: 25}
      - {name: full}
`

// M13, D161: a release lists the flags its issues ship behind, and a
// progressive stage carries its steps and says so in the plan.
func TestPrepareReleaseCarriesFlagsAndRolloutSteps(t *testing.T) {
	f := newReleaseFixture(t, rolloutStagesYAML)
	f.putFlag(t, "new-ui")
	plan := f.prepare(t)
	if plan.Failed != "" || len(plan.Stages) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if !slices.Equal(plan.Flags, []string{"new-ui"}) {
		t.Errorf("flags = %v, want [new-ui]", plan.Flags)
	}
	if plan.Stages[0].Progressive || len(plan.Stages[0].Steps) != 0 {
		t.Errorf("staging = %+v, want an ordinary stage", plan.Stages[0])
	}
	rollout := plan.Stages[1]
	wantSteps := []config.RolloutStep{{Name: "internal"}, {Name: "test-pool", Gate: "none"}, {Name: "percentage", Percentage: 25}, {Name: "full"}}
	if !rollout.Progressive || !slices.Equal(rollout.Steps, wantSteps) {
		t.Errorf("rollout = %+v, want a progressive stage with %+v", rollout, wantSteps)
	}
}

// A release of issues without flags lists none, and one flag named by two
// issues is listed once.
func TestPrepareReleaseFlagsOfIssues(t *testing.T) {
	f := newReleaseFixture(t, rolloutStagesYAML)
	if plan := f.prepare(t); len(plan.Flags) != 0 || len(plan.Stages) != 2 {
		t.Fatalf("a release without flags = %+v", plan)
	}

	f = newReleaseFixture(t, rolloutStagesYAML)
	f.putFlag(t, "new-ui")
	is2, err := f.a.Store.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.issue.ProjectID, Type: domain.IssueTask, Title: "Polish the new UI",
		Status: domain.IssueReady, CreatedBy: "test", FlagName: "new-ui"})
	if err != nil {
		t.Fatal(err)
	}
	mergeIssueNo(t, f.a.Store, is2.ID, relSHA, 1)
	if plan := f.prepare(t); !slices.Equal(plan.Flags, []string{"new-ui"}) || len(plan.Issues) != 2 {
		t.Errorf("two issues, one flag = %+v", plan)
	}
}

// M13, D161: a progressive stage rolls flags out, so the project needs them on.
func TestPrepareReleaseRolloutStageNeedsFlagsEnabled(t *testing.T) {
	f := newReleaseFixture(t, strings.Replace(rolloutStagesYAML, "flags: {enabled: true}\n", "", 1))
	plan := f.prepare(t)
	if !strings.Contains(plan.Failed, "flags.enabled: true") || plan.Status != domain.ReleaseFailed || len(plan.Stages) != 0 {
		t.Errorf("plan = %+v, want a failed release that says the project needs flags.enabled", plan)
	}
}

func mustProjectID(t *testing.T, st *store.Store) uuid.UUID {
	t.Helper()
	p, err := st.GetProjectByName(t.Context(), relRepo)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// newTwoRepoReleaseFixture is the release fixture's project with its repository
// as the primary and mobileRepo as a member, whose base branch is at mobileHead.
func newTwoRepoReleaseFixture(t *testing.T, cfg, mobileHead string) *releaseFixture {
	t.Helper()
	f := newReleaseFixture(t, cfg)
	f.flux.DeploysSubjectRepoOnly = true
	f.a.GitHub = fakeRepos(t, map[string]map[string]string{
		relRepo:    {relSHA + ":" + config.ProjectConfigPath: cfg},
		mobileRepo: {"branch:main": mobileHead},
	})
	st := f.a.Store
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{relRepo, mobileRepo} {
		if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: repo, ProjectName: relRepo, By: "ana"}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// M15, D180: a release of a project of several repositories records the
// commit of each: the request's, else the head of the repository's base branch.
func TestPrepareReleaseRecordsACommitPerRepository(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, stagesOK, mobileHead)
	prepare := func(commits ...domain.ReleaseCommit) ReleasePlan {
		v, err := activityEnv(f.a).ExecuteActivity(f.a.PrepareRelease, PrepareReleaseRequest{Repo: relRepo, SHA: relSHA, Commits: commits})
		if err != nil {
			t.Fatalf("PrepareRelease: %v", err)
		}
		var plan ReleasePlan
		_ = v.Get(&plan)
		return plan
	}
	plan := prepare()
	rel := f.release(t, plan.ReleaseID)
	want := []domain.ReleaseCommit{{Repo: relRepo, SHA: relSHA}, {Repo: mobileRepo, SHA: mobileHead}}
	if rel.SHA != relSHA || rel.Repo != relRepo || !slices.Equal(rel.Commits, want) {
		t.Errorf("release = %s@%s with commits %v, want the primary's commit and %v", rel.Repo, rel.SHA, rel.Commits, want)
	}
	if again := prepare(); again.ReleaseID != plan.ReleaseID {
		t.Errorf("retry = %+v, want the same release", again)
	}

	// The commits the request names are the ones recorded: a member that merged
	// after the request is not in this release.
	named := prepare(domain.ReleaseCommit{Repo: relRepo, SHA: relSHA}, domain.ReleaseCommit{Repo: mobileRepo, SHA: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"})
	if named.ReleaseID == plan.ReleaseID {
		t.Fatalf("a release of the member's other commit is the first release")
	}
	if got := f.release(t, named.ReleaseID).Commits[1].SHA; got != "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" {
		t.Errorf("member commit = %s, want the request's", got)
	}
}

// withMemberConfig serves the project's repositories for newTwoRepoReleaseFixture
// with the mobile client's own configuration at its head.
func (f *releaseFixture) withMemberConfig(t *testing.T, primaryCfg, memberCfg, mobileHead string) {
	t.Helper()
	files := map[string]string{"branch:main": mobileHead}
	if memberCfg != "" {
		files[mobileHead+":"+config.ProjectConfigPath] = memberCfg
	}
	f.a.GitHub = fakeRepos(t, map[string]map[string]string{
		relRepo:    {relSHA + ":" + config.ProjectConfigPath: primaryCfg},
		mobileRepo: files,
	})
}

// M15.1, D185: each repository declares its own stages; the release runs the
// primary's, then the member's, each deploying its own repository's commit.
func TestPrepareReleaseStagesOfEveryRepository(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, agentOn, mobileHead)
	f.withMemberConfig(t, agentOn, "workflow: default-build\nstages: [{name: store, driver: plain, gate: human}]\n", mobileHead)
	plan := f.prepare(t)
	if plan.Failed != "" || plan.Skip != "" {
		t.Fatalf("plan = %+v", plan)
	}
	var got []string
	for _, s := range plan.Stages {
		got = append(got, s.Repo+":"+s.Name)
	}
	if want := []string{relRepo + ":staging", relRepo + ":production", mobileRepo + ":store"}; !slices.Equal(got, want) {
		t.Errorf("stages = %v, want %v", got, want)
	}
	if plan.Stages[2].Gate != config.GateHuman {
		t.Errorf("the member's stage lost its gate: %+v", plan.Stages[2])
	}
	want := []ReleaseRepo{{Repo: relRepo, SHA: relSHA, BaseBranch: "main", Versioned: true}, {Repo: mobileRepo, SHA: mobileHead, BaseBranch: "main", Versioned: true}}
	if !slices.Equal(plan.Repos, want) {
		t.Errorf("repos = %+v, want %+v", plan.Repos, want)
	}
}

// A member that declares stages alone makes a release of a project whose
// primary declares none; without the release agent nothing is versioned.
func TestPrepareReleaseOfAMemberStageAlone(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, "workflow: default-build\n", mobileHead)
	f.withMemberConfig(t, "workflow: default-build\n", "stages: [{name: store, driver: plain}]\n", mobileHead)
	plan := f.prepare(t)
	if len(plan.Stages) != 1 || plan.Stages[0].Repo != mobileRepo || len(plan.Repos) != 2 || plan.Repos[0].Versioned || plan.Repos[1].Versioned {
		t.Errorf("plan = %+v, want the member's stage and no versions without the release agent", plan)
	}
}

func TestPrepareReleaseFailsInvalidStagesOfAMember(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	tests := []struct{ name, cfg, want string }{
		{"a stage name of the primary", "stages: [{name: staging, driver: plain}]", relRepo + " also declares it"},
		{"a driver that cannot", "stages: [{name: store, driver: plain, rollback: true}]", mobileRepo + ": .factory/config.yaml: stages.store: driver plain cannot roll back"},
		{"does not parse", "stages: [{name: Store, driver: plain}]", mobileRepo + ": "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTwoRepoReleaseFixture(t, stagesOK, mobileHead)
			f.withMemberConfig(t, stagesOK, tt.cfg, mobileHead)
			plan := f.prepare(t)
			if !strings.Contains(plan.Failed, tt.want) || plan.Status != domain.ReleaseFailed || len(plan.Stages) != 0 {
				t.Fatalf("plan = %+v, want failed: %s", plan, tt.want)
			}
			if rel := f.release(t, plan.ReleaseID); rel.Status != domain.ReleaseFailed || !strings.Contains(rel.Reason, tt.want) {
				t.Errorf("release = %s %q", rel.Status, rel.Reason)
			}
		})
	}
}

// M15.1, D186: a repository with no change since its last version is not
// versioned; the one that changed is, and a repository that never had one is.
func TestPrepareReleaseVersionsOnlyRepositoriesThatChanged(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, agentOn, mobileHead)
	ctx := t.Context()
	pid := mustProjectID(t, f.a.Store)
	// The release before this one: the primary's older commit and the member's
	// current head.
	oldWeb := strings.Repeat("1", 40)
	earlier, _, err := f.a.Store.CreateRelease(ctx, store.NewRelease{ProjectID: pid, Repo: relRepo, SHA: oldWeb,
		Commits: []domain.ReleaseCommit{{Repo: relRepo, SHA: oldWeb}, {Repo: mobileRepo, SHA: mobileHead}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]domain.ReleaseStatus{{domain.ReleasePending, domain.ReleaseInProgress}, {domain.ReleaseInProgress, domain.ReleaseSucceeded}} {
		if _, err := f.a.Store.TransitionRelease(ctx, earlier.ID, step[0], step[1], ""); err != nil {
			t.Fatal(err)
		}
	}

	// Neither has a version yet: both are versioned.
	if got := f.prepare(t).Repos; !got[0].Versioned || !got[1].Versioned {
		t.Fatalf("repos = %+v, want both versioned for the first time", got)
	}
	for _, repo := range []string{relRepo, mobileRepo} {
		if _, err := f.a.Store.SetReleaseVersion(ctx, earlier.ID, repo, domain.FirstVersion, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	// A retry of the release prepares the same plan.
	got := f.prepare(t).Repos
	if !got[0].Versioned || got[1].Versioned {
		t.Errorf("repos = %+v, want the primary (a new commit) versioned and the member (the same commit) not", got)
	}
}

// releaseNotNeeded is whether the issue is marked as needing no release (D199).
func releaseNotNeeded(t *testing.T, st *store.Store, id uuid.UUID) bool {
	t.Helper()
	issues, _, err := st.SchedulingState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if is.ID == id {
			return is.ReleaseNotNeeded
		}
	}
	t.Fatalf("issue %s not found", id)
	return false
}

// D199: where no release will carry a merged change, a project with no stage at
// all, an issue that waits for its release (D191) takes its merge as it. Where
// stages exist, it waits for the release to succeed.
func TestPrepareReleaseMarksIssuesThatNeedNoRelease(t *testing.T) {
	for _, tt := range []struct {
		name, cfg string
		want      bool
	}{
		{"no stages", "workflow: default-build\n", true},
		{"no configuration", "", true},
		{"stages", stagesOK, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newReleaseFixture(t, tt.cfg)
			f.prepare(t)
			if got := releaseNotNeeded(t, f.a.Store, f.issue.ID); got != tt.want {
				t.Errorf("release not needed = %v, want %v", got, tt.want)
			}
		})
	}
}

// D199: a repository that declares no stage of a release that has some has its
// merged changes released by merging them, since nothing deploys them; the
// repository that declares the stages does not.
func TestPrepareReleaseMarksTheIssuesOfARepositoryWithNoStage(t *testing.T) {
	const mobileHead = "dddddddddddddddddddddddddddddddddddddddd"
	f := newTwoRepoReleaseFixture(t, stagesOK, mobileHead)
	st := f.a.Store
	other, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: mustProjectID(t, st), Type: domain.IssueTask, Title: "client", Status: domain.IssueReady, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	client := mergeIssueIn(t, st, other.ID, mobileRepo, mobileHead, 1)

	f.prepare(t)
	if releaseNotNeeded(t, st, f.issue.ID) {
		t.Error("the API issue, whose repository declares the stages, needs no release")
	}
	if !releaseNotNeeded(t, st, client.ID) {
		t.Error("the client issue, whose repository declares no stage, still needs one")
	}
}

// M20, D250: a stage carries the Verify targets that start after a release
// passed it, from the project's config at the released commit.
func TestPrepareReleaseCarriesVerifyTargets(t *testing.T) {
	f := newReleaseFixture(t, `
stages: [{name: staging, driver: flux, url: "https://stg"}, {name: production, driver: flux, url: "https://prod"}]
verify:
  targets:
    - {name: nightly, stage: staging, afterRelease: true}
    - {name: smoke, stage: staging, afterRelease: true}
    - {name: weekly, stage: staging, schedule: "0 3 * * 1"}
    - {name: prodcheck, stage: production}
`)
	plan := f.prepare(t)
	if plan.Failed != "" || len(plan.Stages) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if got := plan.Stages[0].VerifyTargets; !slices.Equal(got, []string{"nightly", "smoke"}) {
		t.Errorf("staging verify targets = %v, want nightly, smoke", got)
	}
	if got := plan.Stages[1].VerifyTargets; len(got) != 0 {
		t.Errorf("production verify targets = %v, want none", got)
	}
}
