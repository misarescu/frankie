package activities

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// Verifier checks a stage that runs a release, e.g. by running one of the
// project's suites against the stage's URL (verify: {suite: <name>}).
type Verifier interface {
	Verify(ctx context.Context, req VerifyRequest) (Verification, error)
}

// VerifyRequest is what a verifier checks.
type VerifyRequest struct {
	ReleaseID    string
	DeploymentID string
	Repo         string
	BaseBranch   string // the branch SHA is on; main when empty
	SHA          string
	Stage        string
	Kind         string // the stage's verify: config.VerifyE2ESuite or config.VerifyNamedSuite
	// Suite is the suite a stage that verifies with a named suite runs
	// (config.VerifyNamedSuite, D244); empty for e2e-suite, which runs the suite e2e.
	Suite string `json:",omitempty"`
	URL   string
	// For a change request's preview (D126, D158): Branch is the branch that
	// holds SHA, and RunID and IssueKey are the run's; ReleaseID is then empty.
	Branch   string `json:",omitempty"`
	RunID    string `json:",omitempty"`
	IssueKey string `json:",omitempty"`
	// For a release with feature flags (D162): Flags are their keys and
	// FlagState is domain.FlagsOff or domain.FlagsOn, what the stage serves
	// them as while the suite runs. Both are empty for a release without.
	Flags     []string `json:",omitempty"`
	FlagState string   `json:",omitempty"`
	// Env is extra environment for the suite's pod: for a preview environment's
	// seed and verification suites, PREVIEW_URL and the like (M20.1, D262).
	Env map[string]string `json:",omitempty"`
}

// Verification is a verifier's result. Failures name the failed tests and the
// issues they are tagged with (FR-TA-3), the release's suspects. Inconclusive:
// the verification could not judge the release (the suite did not run, or
// every failing test errored, e.g. could not reach the stage), so its failure
// is the stage's, not a bug in the release (D116).
type Verification struct {
	Passed       bool
	Inconclusive bool `json:",omitempty"`
	Summary      string
	Failures     []TestFailure `json:",omitempty"`
}

// TestFailure is one failed test.
type TestFailure struct {
	Test      string
	IssueKeys []string `json:",omitempty"`
	Message   string   `json:",omitempty"`
}

// VerifyStage checks the stage once it runs the release (D114), and records
// how the check ended on the deployment (D130). A stage without verify passes.
func (a *Activities) VerifyStage(ctx context.Context, req StageRequest) (Verification, error) {
	if req.Stage.Verify == "" {
		v := Verification{Passed: true, Summary: "not verified"}
		a.recordVerification(ctx, req.DeploymentID, v, "")
		return v, nil
	}
	if a.Verifier == nil {
		return Verification{}, temporal.NewNonRetryableApplicationError("no verifier for "+req.Stage.Verify, "config", nil)
	}
	subject := req.subject()
	vr := VerifyRequest{ReleaseID: req.ReleaseID, DeploymentID: req.DeploymentID, Repo: subject.Repo,
		BaseBranch: subject.BaseBranch, SHA: subject.SHA, Stage: req.Stage.Name, Kind: req.Stage.Verify, Suite: req.Stage.VerifySuite, URL: req.Stage.URL}
	if req.FlagState != "" && req.Stage.Flags != nil {
		vr.Flags, vr.FlagState = req.Stage.Flags.Keys, req.FlagState
	}
	v, err := a.Verifier.Verify(ctx, vr)
	if err != nil {
		return Verification{}, fmt.Errorf("verify %s: %w", req.Stage.Name, err)
	}
	a.recordVerification(ctx, req.DeploymentID, v, vr.FlagState)
	return v, nil
}

// recordVerification keeps the verification on its deployment for the
// releases page (D130). A failure to keep it is logged: the release goes on
// with the verification it has, rather than running the check again. A
// verification in a flag state (D162) is kept with the others of the
// deployment.
func (a *Activities) recordVerification(ctx context.Context, deploymentID string, v Verification, flagState string) {
	id, err := uuid.Parse(deploymentID)
	if err != nil || a.Store == nil {
		return
	}
	rec := domain.Verification{Passed: v.Passed, Inconclusive: v.Inconclusive, Summary: v.Summary}
	if len(v.Failures) > 0 {
		rec.Failures = PreviewFailures(v.Failures)
	}
	if flagState != "" {
		rec.FlagState = flagState
		_, err = a.Store.AddDeploymentFlagVerification(ctx, id, rec)
	} else {
		_, err = a.Store.SetDeploymentVerification(ctx, id, rec)
	}
	if err != nil {
		a.Log.Warn("record a deployment's verification", "deployment", id, "error", err)
	}
}
