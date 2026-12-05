package activities

import (
	"reflect"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

// M7, D114, D130.
func TestVerifyStage(t *testing.T) {
	f := newReleaseFixture(t, stagesOK)
	req := f.stageRequest(t, 0)
	f.verdict = Verification{Summary: "1 of 12 tests failed", Failures: []TestFailure{{Test: "Books/search", IssueKeys: []string{"gc-65"}, Message: "expected 200"}}}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, req)
	var got Verification
	if err != nil || v.Get(&got) != nil {
		t.Fatal(err)
	}
	if got.Passed || len(got.Failures) != 1 || got.Failures[0].IssueKeys[0] != "gc-65" {
		t.Errorf("verification = %+v", got)
	}
	// D130: the deployment keeps how its verification ended.
	rec := f.deployment(t, req).Verification
	if rec == nil || rec.Passed || rec.Summary != "1 of 12 tests failed" || !reflect.DeepEqual(rec.Failures,
		[]domain.TestFailure{{Test: "Books/search", IssueKeys: []string{"gc-65"}, Message: "expected 200"}}) {
		t.Errorf("recorded verification = %+v, want the failed one", rec)
	}
	want := VerifyRequest{ReleaseID: req.ReleaseID, DeploymentID: req.DeploymentID, Repo: relRepo, SHA: relSHA, Stage: "staging", Kind: "e2e-suite", URL: "https://goodreads-stg.example.ts.net"}
	if len(f.asked) != 1 || !reflect.DeepEqual(f.asked[0], want) {
		t.Errorf("verifier asked %+v, want %+v", f.asked, want)
	}

	unverified := f.stageRequest(t, 1)
	v, err = activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, unverified)
	if err != nil || v.Get(&got) != nil || !got.Passed || len(f.asked) != 1 {
		t.Errorf("stage without verify = %+v, %v; want passed without asking", got, err)
	}
	if rec := f.deployment(t, unverified).Verification; rec == nil || !rec.Passed || rec.Summary != "not verified" {
		t.Errorf("recorded verification = %+v, want passed, not verified", rec)
	}

	f.a.Verifier = nil
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, req); err == nil {
		t.Error("verification without a verifier passed")
	}
}

// M20, D244: a stage that verifies with a named suite asks the verifier for it
// by name, and the release snapshots the suite in a field of its own.
func TestVerifyStageNamedSuite(t *testing.T) {
	const config = `
checks:
  api:e2e: {run: bru run, phases: []}
stages:
  - name: staging
    driver: flux
    config: {path: apps/goodreads/staging}
    url: https://goodreads-stg.example.ts.net
    verify: {suite: 'api:e2e'}
`
	f := newReleaseFixture(t, config)
	plan := f.prepare(t)
	if plan.Failed != "" || len(plan.Stages) != 1 || plan.Stages[0].Verify != "suite" || plan.Stages[0].VerifySuite != "api:e2e" {
		t.Fatalf("plan = %+v, want the stage to verify with the suite api:e2e", plan)
	}

	req := f.stageRequest(t, 0)
	req.Stage = plan.Stages[0]
	f.verdict = Verification{Passed: true, Summary: "3 tests passed"}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.VerifyStage, req); err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 1 || f.asked[0].Kind != "suite" || f.asked[0].Suite != "api:e2e" {
		t.Errorf("verifier asked %+v, want the named suite", f.asked)
	}
}
