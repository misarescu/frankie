package activities

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// The proof run of a draft feature map (M20, D217, D251). verify-map and
// verify-maintain end their agent work with `verify.prove`: a Verify run on the
// issue's branch, with the map the branch holds, walks one journey; the step
// passes when that journey passed, and otherwise sends the map back to its
// writer with what the verifier saw. The workflow starts the run as a child
// (StartVerifyProof makes the run's row, VerifyRun runs it, JudgeVerifyProof
// reads its report), so the proof is replayable like any other step.

const (
	// proveMaxJourneys is how many journeys a proof run walks.
	proveMaxJourneys = 1
	// proveBudgetUSD caps a proof run's model spend, whatever the target's own
	// budget says.
	proveBudgetUSD = 1.0
)

// StartVerifyProof makes the Verify run that proves the map on branch: trigger
// prove, the project's first on-demand target, one journey and a small budget.
// It returns the input of the VerifyRun workflow the caller then runs. A target
// that is busy, a project without a target that allows runs on demand and a
// configuration that cannot start a run fail for good: the person fixes them,
// a retry does not.
func (a *Activities) StartVerifyProof(ctx context.Context, in IssueRunInput, branch string) (VerifyRunInput, error) {
	creator, ok := a.VerifyStarter.(VerifyCreator)
	if !ok {
		return VerifyRunInput{}, temporal.NewNonRetryableApplicationError("this deployment cannot start Verify runs", "config", nil)
	}
	issueID, err := uuid.Parse(in.IssueID)
	if err != nil {
		return VerifyRunInput{}, temporal.NewNonRetryableApplicationError("bad issue id", "input", err)
	}
	issue, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return VerifyRunInput{}, err
	}
	run, err := creator.Create(ctx, VerifyStart{ProjectID: issue.ProjectID, Trigger: domain.VerifyTriggerProve, Ref: branch,
		MaxJourneys: proveMaxJourneys, BudgetCapUSD: proveBudgetUSD, By: "verify.prove of " + in.IssueKey})
	switch {
	case errors.Is(err, ErrVerifyTargetUnknown):
		return VerifyRunInput{}, temporal.NewNonRetryableApplicationError("the project has no verify target that allows runs on demand: add one to verify.targets in .factory/config.yaml to prove a map", "config", err)
	case errors.Is(err, ErrVerifyTargetBusy), errors.Is(err, ErrVerifyConfig), errors.Is(err, ErrVerifyNotOnDemand):
		return VerifyRunInput{}, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	case err != nil:
		return VerifyRunInput{}, err
	}
	return run, nil
}

// VerifyProof is how a proof run ended, as JudgeVerifyProof reads it.
type VerifyProof struct {
	// Passed says the report has a journey that passed.
	Passed bool
	// Error says Frankie could not run the proof (the image, the pod, the
	// session): sending the map back would not help.
	Error   bool
	Summary string
	// Feedback tells the map's writer what the verifier saw, for the next try.
	Feedback string
}

// JudgeVerifyProof reads the proof run's report: the step passes when at least
// one journey passed. A run that ended in error is not a verdict on the map.
func (a *Activities) JudgeVerifyProof(ctx context.Context, verifyRunID string) (VerifyProof, error) {
	id, err := uuid.Parse(verifyRunID)
	if err != nil {
		return VerifyProof{}, temporal.NewNonRetryableApplicationError("bad verify run id", "input", err)
	}
	vr, err := a.Store.GetVerifyRun(ctx, id)
	if err != nil {
		return VerifyProof{}, err
	}
	if vr.Status == domain.VerifyError {
		return VerifyProof{Error: true, Summary: "the proof run ended in error: " + vr.Summary}, nil
	}
	if !vr.Status.Terminal() {
		return VerifyProof{}, fmt.Errorf("verify run %s is %s, not over", id, vr.Status)
	}
	report, err := domain.ParseVerifyReport(vr.Report)
	if err != nil {
		return VerifyProof{Summary: "the proof run's report is missing or not valid", Feedback: proofFeedback(vr.Summary, domain.VerifyReport{})}, nil
	}
	for _, j := range report.Journeys {
		if j.Status == domain.JourneyPassed {
			return VerifyProof{Passed: true, Summary: fmt.Sprintf("journey %q passed", j.Journey)}, nil
		}
	}
	return VerifyProof{Summary: "no journey of the map passed", Feedback: proofFeedback(vr.Summary, report)}, nil
}

// proofFeedback is what the verifier saw, as the notes the map's writer reads.
func proofFeedback(summary string, r domain.VerifyReport) string {
	var b strings.Builder
	b.WriteString("A verifier agent walked your draft map on this branch against the deployed application, and no journey passed.\n")
	if s := strings.TrimSpace(cmp.Or(r.Summary, summary)); s != "" {
		fmt.Fprintf(&b, "\nIts summary: %s\n", s)
	}
	for _, j := range r.Journeys {
		fmt.Fprintf(&b, "\n- %s / %s: %s", j.Feature, j.Journey, j.Status)
		if j.Notes != "" {
			fmt.Fprintf(&b, ": %s", j.Notes)
		}
	}
	for _, u := range r.Uncovered {
		fmt.Fprintf(&b, "\n- not covered: %s: %s", u.Feature, u.Reason)
	}
	b.WriteString("\n\nFix the map so that its simplest journey can be followed as written.")
	return b.String()
}
