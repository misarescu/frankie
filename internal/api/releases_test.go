package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const releaseSHA = "0123456789abcdef0123456789abcdef01234567"

// releasedIssue records a merged issue of the test project and a succeeded
// release of its merge, deployed to staging and verified, with the release
// agent's notes and a version, and the agent's run with its notes session.
func releasedIssue(t *testing.T, st *store.Store) (domain.Issue, domain.Release) {
	t.Helper()
	ctx := t.Context()
	p, err := st.GetProjectByName(ctx, "misarescu/Goodreads-Clone")
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueBug, Title: "Fix search", Status: domain.IssueAwaitingHuman, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(ctx, store.NewRun{IssueID: is.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "issue-" + is.Key})
	if err != nil {
		t.Fatal(err)
	}
	cr, err := st.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: "misarescu/Goodreads-Clone", Number: 7,
		ProviderRef: "https://github.com/misarescu/Goodreads-Clone/pull/7", Branch: "agent/" + is.Key + "/x", HeadSHA: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordChangeRequestMerged(ctx, cr.ID, releaseSHA); err != nil {
		t.Fatal(err)
	}
	rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(ctx, store.NewDeployment{ReleaseID: rel.ID, Stage: "staging", Driver: "flux"})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]domain.ReleaseStatus{{domain.ReleasePending, domain.ReleaseInProgress}, {domain.ReleaseInProgress, domain.ReleaseSucceeded}} {
		if _, err := st.TransitionDeployment(ctx, dep.ID, step[0], step[1], ""); err != nil {
			t.Fatal(err)
		}
		if _, err := st.TransitionRelease(ctx, rel.ID, step[0], step[1], ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []domain.Verification{
		{Passed: true, Summary: "280 tests passed", FlagState: domain.FlagsOff},
		{Passed: true, Summary: "285 tests passed", FlagState: domain.FlagsOn},
	} {
		if _, err := st.AddDeploymentFlagVerification(ctx, dep.ID, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SetDeploymentVerification(ctx, dep.ID, domain.Verification{Passed: true, Summary: "280 tests passed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetReleaseNotes(ctx, rel.ID, "", domain.BumpPatch, "- Fix search ("+is.Key+")", domain.NotesByAgent); err != nil {
		t.Fatal(err)
	}
	if rel, err = st.SetReleaseVersion(ctx, rel.ID, "", domain.FirstVersion, "https://github.com/misarescu/Goodreads-Clone/releases/tag/v0.1.0", ""); err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreateRun(ctx, store.NewRun{ReleaseID: rel.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "release/misarescu/Goodreads-Clone"})
	if err != nil {
		t.Fatal(err)
	}
	notes, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: agent.ID, StepID: "notes", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddStepRunUsage(ctx, notes.ID, domain.Usage{CostUSD: 0.05}); err != nil {
		t.Fatal(err)
	}
	return is, rel
}

// M7, D130: the releases page lists a project's releases with their version,
// issues and stages.
func TestListReleases(t *testing.T) {
	st, srv, _, _ := testServer(t)
	is, rel := releasedIssue(t, st)

	var got []releaseSummaryJSON
	if code := getJSON(t, srv.URL+"/api/releases?project=misarescu/Goodreads-Clone", &got); code != http.StatusOK {
		t.Fatalf("GET /api/releases = %d", code)
	}
	if len(got) != 1 {
		t.Fatalf("releases = %+v, want one", got)
	}
	r := got[0]
	if r.ID != rel.ID || r.SHA != releaseSHA || r.Status != "succeeded" || r.Version != "v0.1.0" || r.Bump != "patch" {
		t.Errorf("release = %+v", r)
	}
	if len(r.Versions) != 1 || r.Versions[0] != (releaseVersionJSON{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA, Primary: true, Version: "v0.1.0", Bump: "patch"}) {
		t.Errorf("versions = %+v, want the primary's, without its notes in the list", r.Versions)
	}
	if len(r.Issues) != 1 || r.Issues[0] != is.Key {
		t.Errorf("issues = %v, want [%s]", r.Issues, is.Key)
	}
	if len(r.Stages) != 1 || r.Stages[0] != (stageStatusJSON{Stage: "staging", Repo: "misarescu/Goodreads-Clone", Status: "succeeded"}) {
		t.Errorf("stages = %+v", r.Stages)
	}

	for url, want := range map[string]int{
		"/api/releases":                                           http.StatusBadRequest,
		"/api/releases?project=misarescu/none":                    http.StatusNotFound,
		"/api/releases?project=misarescu/Goodreads-Clone&limit=0": http.StatusBadRequest,
	} {
		if code := getJSON(t, srv.URL+url, nil); code != want {
			t.Errorf("GET %s = %d, want %d", url, code, want)
		}
	}
}

// M7, D129, D130: a release's page shows its notes, version, deployments with
// their verification, issues and the release agent's runs.
func TestGetRelease(t *testing.T) {
	st, srv, _, _ := testServer(t)
	is, rel := releasedIssue(t, st)

	var got releaseDetailJSON
	if code := getJSON(t, srv.URL+"/api/releases/"+rel.ID.String(), &got); code != http.StatusOK {
		t.Fatalf("GET /api/releases/{id} = %d", code)
	}
	if got.Project != "misarescu/Goodreads-Clone" || got.Version != "v0.1.0" || got.NotesSource != "agent" ||
		got.Notes != "- Fix search ("+is.Key+")" || got.ProviderReleaseURL == "" {
		t.Errorf("release = %+v", got)
	}
	if len(got.IssueDetails) != 1 || got.IssueDetails[0] != (releaseIssueJSON{Key: is.Key, Type: "bug", Title: "Fix search", Status: "released"}) {
		t.Errorf("issues = %+v", got.IssueDetails)
	}
	// D286: an issue no Verify run proved has a null proof, and the release
	// counts it as unverified.
	if got.IssueDetails[0].Proof != nil {
		t.Errorf("proof = %+v, want null before any run proves the issue", got.IssueDetails[0].Proof)
	}
	if got.Proofs == nil || got.Proofs.Verified != 0 || got.Proofs.Total != 1 {
		t.Errorf("proofs = %+v, want 0 of 1 verified", got.Proofs)
	}
	if len(got.Deployments) != 1 {
		t.Fatalf("deployments = %+v", got.Deployments)
	}
	d := got.Deployments[0]
	if d.Stage != "staging" || d.Status != "succeeded" || d.Verification == nil || !d.Verification.Passed || d.Verification.Summary != "280 tests passed" {
		t.Errorf("deployment = %+v, verification %+v", d, d.Verification)
	}
	// M13, D162: both flag states' verifications are listed, in the order they ran.
	if fv := d.FlagVerifications; len(fv) != 2 || fv[0].FlagState != "off" || fv[0].Summary != "280 tests passed" || fv[1].FlagState != "on" || fv[1].Summary != "285 tests passed" {
		t.Errorf("flag verifications = %+v, want off then on", fv)
	}
	if len(got.Runs) != 1 || len(got.Runs[0].Steps) != 1 || got.Runs[0].Steps[0] != "notes" || got.Runs[0].CostUSD != 0.05 || got.CostUSD != 0.05 {
		t.Errorf("runs = %+v, cost %v", got.Runs, got.CostUSD)
	}

	for _, id := range []string{"nope", "00000000-0000-0000-0000-000000000000"} {
		if code := getJSON(t, srv.URL+"/api/releases/"+id, nil); code != http.StatusNotFound {
			t.Errorf("GET /api/releases/%s = %d, want 404", id, code)
		}
	}
}

// D286: a release's page carries each issue's proof: how a Verify run proved
// it on a stage, the run that made the proof and the evidence it cites.
func TestReleaseListsIssueProofs_D286(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	is, rel := releasedIssue(t, st)
	p, err := st.GetProjectByName(ctx, "misarescu/Goodreads-Clone")
	if err != nil {
		t.Fatal(err)
	}
	v, err := st.CreateVerifyRun(ctx, store.NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease,
		ReleaseID: rel.ID, BudgetUSD: 3, TemporalWorkflowID: "verify/proof"})
	if err != nil {
		t.Fatal(err)
	}
	shot, err := st.AddVerifyEvidence(ctx, store.NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "verify/proof/1.png",
		Kind: domain.EvidenceScreenshot, ContentType: "image/png", SizeBytes: 100, Caption: "search results"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordVerifyChanges(ctx, []store.NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: is.ID,
		Status: domain.ChangeVerified, Notes: "found the book", Steps: []string{"open /", "search dune"}, EvidenceIDs: []uuid.UUID{shot.ID}}}); err != nil {
		t.Fatal(err)
	}

	var got releaseDetailJSON
	if code := getJSON(t, srv.URL+"/api/releases/"+rel.ID.String(), &got); code != http.StatusOK {
		t.Fatalf("GET /api/releases/{id} = %d", code)
	}
	if len(got.IssueDetails) != 1 {
		t.Fatalf("issues = %+v", got.IssueDetails)
	}
	pf := got.IssueDetails[0].Proof
	if pf == nil || pf.Status != "verified" || pf.Notes != "found the book" || pf.VerifyRunID != v.ID || pf.ReleaseVersion != "" {
		t.Fatalf("proof = %+v", pf)
	}
	if want := []string{"open /", "search dune"}; !slices.Equal(pf.Steps, want) {
		t.Errorf("steps = %+v, want %+v", pf.Steps, want)
	}
	if want := []proofEvidenceJSON{{ID: shot.ID, Caption: "search results", Kind: "screenshot"}}; !slices.Equal(pf.Evidence, want) {
		t.Errorf("evidence = %+v, want %+v", pf.Evidence, want)
	}

	// D286: a release row summarizes how many of its issues are verified.
	var list []releaseSummaryJSON
	if code := getJSON(t, srv.URL+"/api/releases?project=misarescu/Goodreads-Clone", &list); code != http.StatusOK {
		t.Fatalf("GET /api/releases = %d", code)
	}
	found := false
	for _, r := range list {
		if r.ID != rel.ID {
			continue
		}
		found = true
		if r.Proofs == nil || r.Proofs.Verified != 1 || r.Proofs.Total != 1 {
			t.Errorf("list proofs = %+v, want 1 of 1 verified", r.Proofs)
		}
	}
	if !found {
		t.Fatalf("release %s missing from the list", rel.ID)
	}
}

// M15, D180: the releases page shows the commit of each repository a release
// records, and the repositories a stage did not deploy.
func TestReleaseListsEveryRepositorysCommit(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	_, single := releasedIssue(t, st)
	p, err := st.GetProjectByName(ctx, "misarescu/Goodreads-Clone")
	if err != nil {
		t.Fatal(err)
	}
	const mobile = "misarescu/GoodreadsCloneMobile"
	rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA,
		Commits: []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA}, {Repo: mobile, SHA: "feedface"}}})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(ctx, store.NewDeployment{ReleaseID: rel.ID, Stage: "staging", Driver: "flux"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetDeploymentNotDeployed(ctx, dep.ID, []string{mobile}); err != nil {
		t.Fatal(err)
	}

	var got releaseDetailJSON
	if code := getJSON(t, srv.URL+"/api/releases/"+rel.ID.String(), &got); code != http.StatusOK {
		t.Fatalf("GET /api/releases/{id} = %d", code)
	}
	want := []releaseCommitJSON{{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA, Primary: true}, {Repo: mobile, SHA: "feedface"}}
	if got.Repo != "misarescu/Goodreads-Clone" || got.SHA != releaseSHA || !slices.Equal(got.Commits, want) {
		t.Errorf("release = %s@%s with commits %+v, want the primary's commit and %+v", got.Repo, got.SHA, got.Commits, want)
	}
	if len(got.Deployments) != 1 || !slices.Equal(got.Deployments[0].NotDeployed, []string{mobile}) {
		t.Errorf("deployments = %+v, want %s not deployed", got.Deployments, mobile)
	}

	// A release of one repository lists its own commit alone.
	var list []releaseSummaryJSON
	if code := getJSON(t, srv.URL+"/api/releases?project=misarescu/Goodreads-Clone", &list); code != http.StatusOK {
		t.Fatalf("GET /api/releases = %d", code)
	}
	for _, r := range list {
		if r.ID == single.ID && !slices.Equal(r.Commits, []releaseCommitJSON{{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA, Primary: true}}) {
			t.Errorf("single-repo commits = %+v", r.Commits)
		}
	}
}

// M15.1, D185, D186: the releases page shows the stage's repository and the
// version, notes and provider release of each repository of the release.
func TestReleaseListsEveryRepositorysVersion(t *testing.T) {
	st, srv, _, _ := testServer(t)
	ctx := t.Context()
	p, err := st.GetProjectByName(ctx, "misarescu/Goodreads-Clone")
	if err != nil {
		t.Fatal(err)
	}
	const mobile = "misarescu/GoodreadsCloneMobile"
	rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA,
		Commits: []domain.ReleaseCommit{{Repo: "misarescu/Goodreads-Clone", SHA: releaseSHA}, {Repo: mobile, SHA: "feedface"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []store.NewDeployment{{ReleaseID: rel.ID, Stage: "staging", Driver: "flux"}, {ReleaseID: rel.ID, Stage: "store", Driver: "github-releases", Repo: mobile}} {
		if _, err := st.CreateDeployment(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range [][2]domain.ReleaseStatus{{domain.ReleasePending, domain.ReleaseInProgress}, {domain.ReleaseInProgress, domain.ReleaseSucceeded}} {
		if _, err := st.TransitionRelease(ctx, rel.ID, step[0], step[1], ""); err != nil {
			t.Fatal(err)
		}
	}
	// Only the mobile client changed: the primary has no version.
	if _, err := st.SetReleaseNotes(ctx, rel.ID, mobile, domain.BumpMinor, "- Launch faster", domain.NotesByAgent); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetReleaseVersion(ctx, rel.ID, mobile, domain.Version{Minor: 2}, "https://github.com/"+mobile+"/releases/tag/v0.2.0", ""); err != nil {
		t.Fatal(err)
	}

	var got releaseDetailJSON
	if code := getJSON(t, srv.URL+"/api/releases/"+rel.ID.String(), &got); code != http.StatusOK {
		t.Fatalf("GET /api/releases/{id} = %d", code)
	}
	want := []releaseVersionJSON{{Repo: mobile, SHA: "feedface", Version: "v0.2.0", Bump: "minor", Notes: "- Launch faster", NotesSource: "agent",
		ProviderReleaseURL: "https://github.com/" + mobile + "/releases/tag/v0.2.0"}}
	if !slices.Equal(got.Versions, want) || got.Version != "" {
		t.Errorf("versions = %+v and version %q, want %+v and none for the primary", got.Versions, got.Version, want)
	}
	wantStages := []stageStatusJSON{{Stage: "staging", Repo: "misarescu/Goodreads-Clone", Status: "pending"}, {Stage: "store", Repo: mobile, Status: "pending"}}
	if !slices.Equal(got.Stages, wantStages) {
		t.Errorf("stages = %+v, want %+v", got.Stages, wantStages)
	}
	if len(got.Deployments) != 2 || got.Deployments[0].Repo != "misarescu/Goodreads-Clone" || got.Deployments[1].Repo != mobile {
		t.Errorf("deployments = %+v, want each in the repository that declares its stage", got.Deployments)
	}
}
